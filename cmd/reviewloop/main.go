package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/dashboard"
	"reviewloop/internal/evals"
	"reviewloop/internal/process"
	"reviewloop/internal/provider"
	"reviewloop/internal/source"
	"reviewloop/internal/store"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "__worker" {
		if err := process.Worker(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := root().Execute(); err != nil {
		var typed *contract.Error
		if !errors.As(err, &typed) {
			typed = &contract.Error{Code: "invalid_input", Message: err.Error()}
		}
		_ = json.NewEncoder(os.Stderr).Encode(typed)
		if typed.Code == "revision_conflict" {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

type cli struct {
	dir       string
	json      bool
	requestID string
	revision  int64
}

func defaultDir() string {
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "reviewloop")
	}
	if value := os.Getenv("XDG_DATA_HOME"); value != "" {
		return filepath.Join(value, "reviewloop")
	}
	return filepath.Join(home, ".local", "share", "reviewloop")
}
func defaultProfilePath() string {
	configDir := os.Getenv("XDG_CONFIG_HOME")
	if configDir == "" {
		home, _ := os.UserHomeDir()
		configDir = filepath.Join(home, ".config")
	}
	return filepath.Join(configDir, "reviewloop", "profiles", "default.json")
}

func root() *cobra.Command {
	c := &cli{revision: -1}
	root := &cobra.Command{Use: "reviewloop", Short: "Локальный цикл реализации и независимого ревью", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().StringVar(&c.dir, "data-dir", defaultDir(), "Каталог состояния")
	root.PersistentFlags().BoolVar(&c.json, "json", false, "JSON в stdout")
	root.PersistentFlags().StringVar(&c.requestID, "request-id", "", "UUID операции для повтора")
	root.PersistentFlags().Int64Var(&c.revision, "expected-revision", -1, "Ожидаемая версия состояния")
	root.PersistentPostRun = func(cmd *cobra.Command, args []string) {}
	serve := &cobra.Command{Use: "serve", Short: "Запустить контроллер"}
	listen := serve.Flags().String("listen", "127.0.0.1:8787", "Loopback адрес HTTP")
	maxRuns := serve.Flags().Int("max-runs", 2, "Лимит активных запусков")
	writes := serve.Flags().String("jira-writes", "", "Trusted Jira write routes JSON")
	scheduler := serve.Flags().String("scheduler", "", "Trusted JQL intake configuration file")
	serve.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
		return serveController(cmd.Context(), c.dir, *listen, *maxRuns, *scheduler, *writes)
	})
	root.AddCommand(serve)
	evaluation := &cobra.Command{Use: "eval", Args: cobra.NoArgs, Short: "Проверить ревью на фиксированных изменениях Go"}
	compare := evaluation.Flags().String("compare-profile", "", "Run a second profile on the same cases")
	evalProfile := evaluation.Flags().String("profile", "", "Профиль для запуска моделей")
	filter := evaluation.Flags().String("case", "", "Один случай из --list")
	repeat := evaluation.Flags().Int("repeat", 1, "Повторов")
	listCases := evaluation.Flags().Bool("list", false, "Показать случаи без вызова моделей")
	loop := evaluation.Flags().Bool("loop", false, "Полный цикл исправления и независимая проверка в Docker")
	self := evaluation.Flags().Bool("self-test", false, "Проверить эталоны локально без моделей")
	evaluation.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
		if *listCases {
			if *loop {
				return c.print(evals.LoopCases())
			}
			return c.print(evals.Cases())
		}
		if *self {
			if err := evals.SelfTest(cmd.Context()); err != nil {
				return err
			}
			return c.print(map[string]int{"verified_cases": len(evals.Cases())})
		}
		if *evalProfile == "" {
			return fmt.Errorf("для вызова моделей нужен --profile, офлайн доступны --list и --self-test")
		}
		p, err := readProfile(*evalProfile)
		if err != nil {
			return err
		}
		runner := evals.Run
		if *loop {
			runner = evals.RunLoop
		}
		score, err := runner(cmd.Context(), p, *filter, *repeat)
		if err != nil {
			if len(score.Trials) > 0 {
				if printErr := c.print(score); printErr != nil {
					return printErr
				}
			}
			return err
		}
		if *compare != "" {
			other, err := readProfile(*compare)
			if err != nil {
				return err
			}
			second, err := runner(cmd.Context(), other, *filter, *repeat)
			if err != nil {
				return err
			}
			return c.print(map[string]evals.Score{"baseline": score, "comparison": second})
		}
		return c.print(score)
	})
	root.AddCommand(evaluation)
	runs := &cobra.Command{Use: "run"}
	root.AddCommand(runs)
	start := &cobra.Command{Use: "start", Short: "Создать запуск"}
	repo := start.Flags().String("repo", "", "Путь к репозиторию")
	base := start.Flags().String("base", "HEAD", "Git base ref")
	key := start.Flags().String("key", "", "Ключ задачи")
	bugfix := start.Flags().Bool("bugfix", false, "Require a failing Go regression on base and a pass on candidate (needs regression_image)")
	issue := start.Flags().Int("github-issue", 0, "Import a GitHub issue number")
	jira := start.Flags().Bool("jira", false, "Import --key and configured Confluence pages")
	task := start.Flags().String("task", "", "Markdown задачи")
	profile := start.Flags().String("profile", defaultProfilePath(), "JSON профиля")
	branch := start.Flags().String("branch", "", "Source branch")
	reviewMode := start.Flags().String("review-mode", string(contract.ReviewStrict), "Режим ревью: strict или standard")
	publish := start.Flags().Bool("publish", false, "Разрешить публикацию в GitLab или GitHub")
	start.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
		p, err := readProfile(*profile)
		if err != nil {
			return err
		}
		absolute, err := filepath.Abs(*repo)
		if err != nil {
			return err
		}
		if *issue != 0 {
			if *task != "" || *jira {
				return fmt.Errorf("choose one task source")
			}
			return c.call(cmd.Context(), "POST", "/runs", contract.CreateRun{OperationID: c.operationID(), Key: *key, Repo: absolute, Base: *base, Issue: *issue, Profile: p, Bugfix: *bugfix, Branch: *branch, Publish: *publish, ReviewMode: contract.ReviewMode(*reviewMode)})
		}
		if *jira {
			if p.Sources == nil || *task != "" {
				return fmt.Errorf("--jira requires profile sources and excludes --task")
			}
			docs, err := source.Load(cmd.Context(), *p.Sources, *key)
			if err != nil {
				return err
			}
			input := contract.CreateRun{Key: *key, Repo: absolute, Base: *base, Task: docs[0].Body, TaskSource: docs[0].URL, Documents: docs, Profile: p, Bugfix: *bugfix, Branch: *branch, Publish: *publish, ReviewMode: contract.ReviewMode(*reviewMode)}
			input.OperationID = source.Operation(input)
			if c.requestID != "" {
				input.OperationID = c.requestID
			}
			return c.call(cmd.Context(), "POST", "/runs", input)
		}
		text, err := os.ReadFile(*task)
		if err != nil {
			return err
		}
		source, _ := filepath.Abs(*task)
		input := contract.CreateRun{OperationID: c.operationID(), Key: *key, Repo: absolute, Base: *base, Task: string(text), TaskSource: source, Profile: p, Bugfix: *bugfix, Branch: *branch, Publish: *publish, ReviewMode: contract.ReviewMode(*reviewMode)}
		return c.call(cmd.Context(), "POST", "/runs", input)
	})
	runs.AddCommand(start)
	metrics := &cobra.Command{Use: "metrics RUN_ID", Args: cobra.ExactArgs(1), Short: "Расход токенов и результаты ревью по ролям"}
	metrics.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
		return c.call(cmd.Context(), "GET", "/runs/"+args[0]+"/metrics", nil)
	})
	runs.AddCommand(metrics)
	outbox := &cobra.Command{Use: "jira-outbox RUN_ID", Args: cobra.ExactArgs(1), Short: "Состояние записи в Jira"}
	outbox.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
		return c.call(cmd.Context(), "GET", "/runs/"+args[0]+"/jira-outbox", nil)
	})
	runs.AddCommand(outbox)
	memory := &cobra.Command{Use: "memory RUN_ID", Args: cobra.ExactArgs(1), Short: "Память проекта для задачи"}
	memory.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
		return c.call(cmd.Context(), "GET", "/runs/"+args[0]+"/memory", nil)
	})
	runs.AddCommand(memory)
	for _, name := range []string{"status", "list"} {
		name := name
		command := &cobra.Command{Use: name + map[string]string{"status": " RUN_ID"}[name], Args: cobra.NoArgs}
		if name == "status" {
			command.Args = cobra.ExactArgs(1)
		}
		command.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
			path := "/runs"
			if len(args) > 0 {
				path += "/" + args[0]
			}
			return c.call(cmd.Context(), "GET", path, nil)
		})
		runs.AddCommand(command)
	}
	for _, name := range []string{"resume", "cancel", "answer", "approve-plan", "check-changes", "set-review-mode", "extend", "publish", "refresh", "revalidate", "re-review", "remember", "feedback", "accept"} {
		name := name
		command := &cobra.Command{Use: name + " RUN_ID", Args: cobra.ExactArgs(1)}
		reason := command.Flags().String("reason", "", "Причина действия")
		file := command.Flags().String("file", "", "Markdown уточнения")
		planVersion := command.Flags().String("plan-version", "", "Точная версия плана")
		budget := command.Flags().String("budget", "", "Вид бюджета")
		add := command.Flags().Int("add", 0, "Дополнительный лимит")
		jobID := command.Flags().String("job-id", "", "Идентификатор работы")
		remote := command.Flags().Bool("remote", false, "Обновить GitLab readback")
		var kind string
		var memoryPaths []string
		if name == "remember" {
			command.Flags().StringVar(&kind, "kind", "operator", "operator, architecture, invariant, test_strategy, review_pattern, failure, environment")
			command.Flags().StringArrayVar(&memoryPaths, "path", nil, "Зависимость записи от файла или каталога на проверенном SHA")
		}
		var criterion, candidate string
		if name == "accept" {
			command.Flags().StringVar(&criterion, "criterion", "", "Manual criterion ID")
			command.Flags().StringVar(&candidate, "sha", "", "Candidate SHA")
		}
		var mode string
		if name == "set-review-mode" {
			command.Flags().StringVar(&mode, "review-mode", "", "Режим ревью: strict или standard")
			_ = command.MarkFlagRequired("review-mode")
		}
		command.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
			id := args[0]
			revision := c.revision
			if revision < 0 {
				var r contract.Run
				if err := c.request(cmd.Context(), "GET", "/runs/"+id, nil, &r); err != nil {
					return err
				}
				revision = r.Revision
			}
			action := contract.Action{OperationID: c.operationID(), ExpectedRevision: revision, Action: strings.ReplaceAll(name, "-", "_")}
			action.Params.MemoryKind = kind
			action.Params.MemoryPaths = memoryPaths
			action.Params.Criterion = criterion
			action.Params.Candidate = candidate
			action.Params.Reason = *reason
			action.Params.PlanVersion = *planVersion
			action.Params.Budget = *budget
			action.Params.Add = *add
			action.Params.JobID = *jobID
			action.Params.ReviewMode = contract.ReviewMode(mode)
			if name == "answer" || name == "remember" {
				data, err := os.ReadFile(*file)
				if err != nil {
					return err
				}
				action.Params.Text = string(data)
				action.Params.SourceLabel = *file
			}
			if name == "refresh" {
				if !*remote {
					return fmt.Errorf("refresh требует --remote")
				}
				action.Action = "refresh_remote"
			}
			return c.call(cmd.Context(), "POST", "/runs/"+id+"/actions", action)
		})
		runs.AddCommand(command)
	}
	events := &cobra.Command{Use: "events RUN_ID", Args: cobra.ExactArgs(1)}
	after := events.Flags().Int64("after", 0, "Последний sequence")
	follow := events.Flags().Bool("follow", false, "Наблюдать до завершения или остановки")
	events.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
		path := fmt.Sprintf("/events?scope=%s&after=%d", args[0], *after)
		if !*follow {
			return c.call(cmd.Context(), "GET", path+"&once=1", nil)
		}
		client, err := c.client(cmd.Context())
		if err != nil {
			return err
		}
		client.Timeout = 0
		req, err := http.NewRequestWithContext(cmd.Context(), "GET", "http://unix/api/v1"+path, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(req)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		scanner := bufio.NewScanner(response.Body)
		scanner.Buffer(make([]byte, 4096), 8<<20)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var event contract.Event
			if err = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
				return err
			}
			if err = c.print(event); err != nil {
				return err
			}
			if event.Type == "run.changed" || event.Type == "control.applied" {
				var run contract.Run
				if json.Unmarshal(event.Data, &run) == nil && run.Status != "running" && run.Status != "queued" {
					return nil
				}
			}
		}
		return scanner.Err()
	})
	runs.AddCommand(events)
	group := &cobra.Command{Use: "workspace", Short: "Coordinate dependent repositories for one task"}
	root.AddCommand(group)
	create := &cobra.Command{Use: "start"}
	spec := create.Flags().String("manifest", "", "Workspace manifest JSON")
	_ = create.MarkFlagRequired("manifest")
	create.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
		input, err := readWorkspace(*spec)
		if err != nil {
			return err
		}
		input.OperationID = c.operationID()
		return c.call(cmd.Context(), "POST", "/workspaces", input)
	})
	group.AddCommand(create)
	group.AddCommand(&cobra.Command{Use: "status WORKSPACE_ID", Args: cobra.ExactArgs(1), RunE: c.wrap(func(cmd *cobra.Command, args []string) error {
		return c.call(cmd.Context(), "GET", "/workspaces/"+args[0], nil)
	})})
	batch := &cobra.Command{Use: "batch"}
	root.AddCommand(batch)
	batchStart := &cobra.Command{Use: "start"}
	manifest := batchStart.Flags().String("manifest", "", "JSON manifest")
	batchStart.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
		data, err := os.ReadFile(*manifest)
		if err != nil {
			return err
		}
		var input contract.BatchRequest
		if err = contract.Decode(data, &input); err != nil {
			return err
		}
		input.OperationID = c.operationID()
		dir, err := filepath.Abs(filepath.Dir(*manifest))
		if err != nil {
			return err
		}
		for i := range input.Tasks {
			t := &input.Tasks[i]
			if !filepath.IsAbs(t.Repo) {
				t.Repo = filepath.Join(dir, t.Repo)
			}
			if !filepath.IsAbs(t.Task) {
				t.Task = filepath.Join(dir, t.Task)
			}
			if !filepath.IsAbs(t.Profile) {
				t.Profile = filepath.Join(dir, t.Profile)
			}
		}
		return c.call(cmd.Context(), "POST", "/batches", input)
	})
	batch.AddCommand(batchStart)
	for _, name := range []string{"status", "pause", "resume"} {
		name := name
		command := &cobra.Command{Use: name + " BATCH_ID", Args: cobra.ExactArgs(1)}
		command.RunE = c.wrap(func(cmd *cobra.Command, args []string) error {
			path := "/batches/" + args[0]
			if name == "status" {
				return c.call(cmd.Context(), "GET", path, nil)
			}
			var b contract.Batch
			if err := c.request(cmd.Context(), "GET", path, nil, &b); err != nil {
				return err
			}
			revision := c.revision
			if revision < 0 {
				revision = b.Revision
			}
			return c.call(cmd.Context(), "POST", path+"/actions", contract.Action{OperationID: c.operationID(), ExpectedRevision: revision, Action: name})
		})
		batch.AddCommand(command)
	}
	dashboardCommand := &cobra.Command{Use: "dashboard", RunE: c.wrap(func(cmd *cobra.Command, args []string) error {
		var info map[string]string
		if err := c.request(cmd.Context(), "GET", "/bootstrap", nil, &info); err != nil {
			return err
		}
		opener := "xdg-open"
		if runtime.GOOS == "darwin" {
			opener = "open"
		}
		if err := exec.Command(opener, info["url"]).Start(); err != nil {
			return err
		}
		return c.print(map[string]string{"url": info["url"]})
	})}
	root.AddCommand(dashboardCommand)
	doctor := &cobra.Command{Use: "doctor"}
	doctorProfile := doctor.Flags().String("profile", defaultProfilePath(), "Профиль для probes")
	doctor.RunE = c.wrap(func(cmd *cobra.Command, args []string) error { return c.doctor(cmd.Context(), *doctorProfile) })
	root.AddCommand(doctor)
	return root
}
func (c *cli) operationID() string {
	if c.requestID != "" {
		return c.requestID
	}
	return contract.ID()
}
func (c *cli) wrap(fn func(*cobra.Command, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		err := fn(cmd, args)
		if err != nil {
			var typed *contract.Error
			if !errors.As(err, &typed) {
				typed = &contract.Error{Code: "invalid_input", Message: err.Error()}
			}
			return typed
		}
		return err
	}
}
func (c *cli) print(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	if !c.json {
		encoder.SetIndent("", "  ")
	}
	return encoder.Encode(value)
}
func readWorkspace(path string) (contract.WorkspaceRequest, error) {
	var input contract.WorkspaceRequest
	raw, err := os.ReadFile(path)
	if err != nil {
		return input, err
	}
	if err = contract.Decode(raw, &input); err != nil {
		return input, err
	}
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return input, err
	}
	for i := range input.Components {
		m := &input.Components[i]
		if m.Repo != "" && !filepath.IsAbs(m.Repo) {
			m.Repo = filepath.Join(dir, m.Repo)
		}
		if m.Profile != "" && !filepath.IsAbs(m.Profile) {
			m.Profile = filepath.Join(dir, m.Profile)
		}
	}
	return input, nil
}
func readProfile(path string) (contract.Profile, error) {
	var p contract.Profile
	data, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	if err = contract.Decode(data, &p); err != nil {
		return p, err
	}
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return p, err
	}
	for i, file := range p.ContextFiles {
		if !filepath.IsAbs(file) {
			p.ContextFiles[i] = filepath.Join(dir, file)
		}
	}
	return p, p.Validate(false)
}
func (c *cli) client(ctx context.Context) (*http.Client, error) {
	dir, err := filepath.Abs(c.dir)
	if err != nil {
		return nil, err
	}
	socket := filepath.Join(dir, "controller.sock")
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	if connection, err := net.DialTimeout("unix", socket, 100*time.Millisecond); err == nil {
		connection.Close()
		return client, nil
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	log, err := os.OpenFile(filepath.Join(dir, "controller.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	child := exec.Command(exe, "serve", "--data-dir", dir, "--listen", "127.0.0.1:0")
	child.Stdout = log
	child.Stderr = log
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = child.Start(); err != nil {
		return nil, err
	}
	_ = child.Process.Release()
	for i := 0; i < 100; i++ {
		connection, err := net.DialTimeout("unix", socket, 100*time.Millisecond)
		if err == nil {
			connection.Close()
			return client, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("контроллер не запустился. См. %s", filepath.Join(dir, "controller.log"))
}
func (c *cli) request(ctx context.Context, method, path string, input, output any) error {
	client, err := c.client(ctx)
	if err != nil {
		return err
	}
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix/api/v1"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return err
	}
	if response.StatusCode >= 400 {
		var typed contract.Error
		if json.Unmarshal(data, &typed) == nil && typed.Code != "" {
			return &typed
		}
		return fmt.Errorf("HTTP %d: %s", response.StatusCode, data)
	}
	return json.Unmarshal(data, output)
}
func (c *cli) call(ctx context.Context, method, path string, input any) error {
	var value any
	if err := c.request(ctx, method, path, input, &value); err != nil {
		return err
	}
	return c.print(value)
}
func (c *cli) doctor(ctx context.Context, path string) error {
	p, err := readProfile(path)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "reviewloop-doctor-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	marker := contract.ID()
	if err = process.Atomic(filepath.Join(dir, "marker.txt"), []byte(marker), 0600); err != nil {
		return err
	}
	client := provider.New()
	reports := []map[string]any{}
	seen := map[string]bool{}
	for _, role := range contract.Roles {
		m := p.Models[role]
		key := m.Connection + "/" + m.Model
		if seen[key] {
			continue
		}
		seen[key] = true
		probe := p
		probe.Models = map[string]contract.Model{"planner": m}
		j := contract.Job{ID: contract.ID(), AttemptID: contract.ID(), Role: "planner", Target: marker}
		result, _, callErr := client.Call(ctx, provider.Request{Job: j, Profile: probe, Root: dir, ExecutionDir: filepath.Join(dir, "execution"), Prompt: "Прочитай marker.txt. Верни JSON с plan_markdown равным содержимому файла и blockers=[]"})
		ok := callErr == nil && strings.Contains(string(result), marker)
		message := ""
		if callErr != nil {
			message = callErr.Error()
		}
		reports = append(reports, map[string]any{"connection": m.Connection, "model": m.Model, "read_and_schema": ok, "error": message})
	}
	return c.print(reports)
}
func readIntake(path string) (*control.Intake, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var i control.Intake
	if err = contract.Decode(data, &i); err != nil {
		return nil, err
	}
	for n, p := range i.Projects {
		name := p.File
		if !filepath.IsAbs(name) {
			name = filepath.Join(filepath.Dir(path), name)
		}
		i.Projects[n].Profile, err = readProfile(name)
		if err != nil {
			return nil, err
		}
	}
	return &i, i.Validate()
}
func serveController(parent context.Context, dir, listen string, maxRuns int, scheduler, writes string) error {
	if maxRuns < 1 {
		return fmt.Errorf("max-runs должен быть положительным")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "controller.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("контроллер уже работает")
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return fmt.Errorf("listen должен содержать loopback IP")
	}
	httpListener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer httpListener.Close()
	socketPath := filepath.Join(dir, "controller.sock")
	if err = os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	socket, err := net.Listen("unix", socketPath)
	if err != nil {
		return err
	}
	defer socket.Close()
	defer os.Remove(socketPath)
	if err = os.Chmod(socketPath, 0600); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	database, err := store.Open(dir)
	if err != nil {
		return err
	}
	defer database.Close()
	if err = database.Recover(ctx); err != nil {
		return err
	}
	service := control.New(ctx, database)
	service.MaxRuns = maxRuns
	if err := configureIntegrations(service, scheduler, writes); err != nil {
		return err
	}
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); service.Loop() }()
	server := &dashboard.Server{Service: service, Token: contract.ID() + contract.ID(), URL: "http://" + httpListener.Addr().String()}
	handler := server.Handler()
	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute, BaseContext: func(net.Listener) context.Context { return ctx }}
	rpcServer := &http.Server{Handler: server.RPCHandler(), ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	errorsChannel := make(chan error, 2)
	go func() { errorsChannel <- httpServer.Serve(httpListener) }()
	go func() { errorsChannel <- rpcServer.Serve(socket) }()
	slog.Info("ReviewLoop запущен", "url", server.URL, "data_dir", dir)
	select {
	case <-ctx.Done():
	case err = <-errorsChannel:
		cancel()
	}
	shutdown, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	dashboard.Shutdown(shutdown, httpServer, rpcServer)
	service.Shutdown()
	<-loopDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func configureIntegrations(service *control.Service, scheduler, writes string) error {
	var err error
	if writes != "" {
		data, err := os.ReadFile(writes)
		if err != nil {
			return err
		}
		if err = contract.Decode(data, &service.Writers); err != nil {
			return err
		}
		if len(service.Writers) == 0 {
			return fmt.Errorf("empty write route list")
		}
		for _, w := range service.Writers {
			if err = w.Validate(); err != nil {
				return err
			}
		}
	}
	if scheduler != "" {
		service.Intake, err = readIntake(scheduler)
		if err != nil {
			return err
		}
	}
	return nil
}
