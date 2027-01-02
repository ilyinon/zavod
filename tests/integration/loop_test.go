package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/process"
	"reviewloop/internal/provider"
	"reviewloop/internal/review"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func TestMain(m *testing.M) {
	_ = os.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	if len(os.Args) == 2 && os.Args[1] == "__e2e" {
		if err := serveDashboardFixture(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == "__worker" {
		if err := process.Worker(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "exec" {
		fakeCodex()
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func fakeCodex() {
	var root, output string
	for i, arg := range os.Args {
		if i+1 < len(os.Args) {
			switch arg {
			case "--cd":
				root = os.Args[i+1]
			case "--output-last-message":
				output = os.Args[i+1]
			}
		}
	}
	prompt, err := os.ReadFile("/dev/stdin")
	if err != nil {
		panic(err)
	}
	if strings.Contains(string(prompt), "fixture_expect_sol_high") {
		modelIndex := slices.Index(os.Args, "--model")
		effortIndex := slices.Index(os.Args, `model_reasoning_effort="high"`)
		if modelIndex < 0 || modelIndex+1 >= len(os.Args) || os.Args[modelIndex+1] != "gpt-6.2-sol" || effortIndex < 1 || os.Args[effortIndex-1] != "-c" {
			panic(fmt.Sprintf("model/effort arguments missing: %q", os.Args))
		}
	}
	match := regexp.MustCompile(`Role (\w+)\. Target ([a-f0-9]+)\.`).FindStringSubmatch(string(prompt))
	if len(match) != 3 {
		panic("неверный prompt")
	}
	role, target := match[1], match[2]
	if strings.Contains(string(prompt), "fixture_fail_once") && role == "review_correctness" {
		marker, err := os.OpenFile(filepath.Join(filepath.Dir(output), "failed-once"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			marker.Close()
			fmt.Fprintln(os.Stderr, "temporary fixture failure")
			os.Exit(1)
		}
	}
	var result any
	ref := contract.Ref{Path: "artifacts/plan.md", Line: 1}
	if strings.Contains(string(prompt), "Review the code.") || role == "adjudicator" {
		ref.Path = "head/implemented.txt"
	}
	refs := []contract.Ref{ref}
	if _, err := os.Stat(filepath.Join(root, "head", "notes.txt")); err == nil && strings.Contains(string(prompt), "Review the code.") {
		refs = append(refs, contract.Ref{Path: "head/notes.txt", Line: 1})
	}
	if role == "adjudicator" && strings.Contains(string(prompt), "fixture_diff_proof") {
		refs = []contract.Ref{{Path: "artifacts/diff.patch", Line: 1}}
	}
	if strings.Contains(string(prompt), "fixture_noop") {
		refs = append(refs, contract.Ref{Path: "artifacts/plan.md", Line: 1})
	}
	if ref.Path == "head/implemented.txt" && strings.Contains(string(prompt), "fixture_slow_author") {
		refs = append(refs, contract.Ref{Path: "head/partial.txt", Line: 1})
	}
	probeCase := strings.Contains(string(prompt), "fixture_go_probe")
	sample, _ := os.ReadFile(filepath.Join(root, "head", "sample.go"))
	badReplay := strings.Contains(string(sample), "return active\n")
	if len(sample) > 0 && ref.Path == "head/implemented.txt" {
		if probeCase {
			refs = append(refs, contract.Ref{Path: "head/sample.go", Line: 2, Symbol: "Value"})
		} else {
			function := strings.Split(strings.Split(string(sample), "func ")[1], "(")[0]
			refs = []contract.Ref{{Path: "head/sample.go", Line: 3, Symbol: function}, {Path: "head/sample.go", Line: 4}}
		}
	}
	switch role {
	case "test_generator":
		result = map[string]any{"applicable": true, "reason": "function returns the wrong constant", "source": `package sample
import "testing"
func TestReviewLoopRegression(t *testing.T){if Value()!=1{t.Fatal("REVIEWLOOP_EXPECTED bad value")}}`}
	case "workspace_reviewer":
		raw, err := os.ReadFile(filepath.Join(root, "workspace.json"))
		if err != nil {
			panic(err)
		}
		var spec struct {
			Components map[string]struct{ Candidate string }
		}
		if err = json.Unmarshal(raw, &spec); err != nil {
			panic(err)
		}
		var citations []any
		for name, c := range spec.Components {
			citations = append(citations, map[string]any{"name": name, "candidate": c.Candidate, "path": "implemented.txt", "line": 1, "reason": "Both callers use the same format"})
		}
		blockers := []any{}
		third, _ := os.ReadFile(filepath.Join(root, "other", "implemented.txt"))
		if strings.Contains(string(prompt), "fixture_incompatible") && string(third) != "done\n\n" {
			blockers = append(blockers, map[string]any{"description": "incompatible API", "components": []string{"api", "web"}})
		}
		resolutions := []any{}
		text := string(prompt)
		if strings.Contains(text, "fixture_recurrence") {
			_, after, _ := strings.Cut(text, "Open blockers: ")
			line, _, _ := strings.Cut(after, "\n")
			var open map[string]any
			if err := json.Unmarshal([]byte(line), &open); err != nil {
				panic(err)
			}
			switch {
			case strings.Contains(text, "fixture_restore_original"):
			// Deliberately miss the regression. The ledger must still catch it.
			case strings.Contains(text, "fixture_postreview"):
				for id := range open {
					resolutions = append(resolutions, map[string]any{"id": id, "component": "api", "evidence": "second line restored"})
				}
			default:
				blockers = append(blockers, map[string]any{"description": "missing second line", "components": []string{"api"}})
			}
		}
		if strings.Contains(text, "fixture_dirty_joint") || strings.Contains(text, "fixture_invalid_joint") {
			marker, err := os.OpenFile(filepath.Join(filepath.Dir(output), "joint-fault"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err == nil {
				marker.Close()
				if strings.Contains(text, "fixture_dirty_joint") {
					if err := os.WriteFile(filepath.Join(root, "api", "implemented.txt"), []byte("mutated"), 0644); err != nil {
						panic(err)
					}
				} else {
					citations = []any{}
				}
			} else if !os.IsExist(err) {
				panic(err)
			}
		}
		result = map[string]any{"target_version": target, "assessment": "checked consumer and producer", "components": citations, "blockers": blockers, "resolutions": resolutions}
	case "planner":
		plan := "Добавить implemented.txt и проверить его содержимое."
		if strings.Contains(string(prompt), "fixture_plan_path") {
			plan += " Проверить internal/worker.go."
		}
		result = map[string]any{"plan_markdown": plan, "blockers": []string{}}
	case "author":
		if strings.Contains(string(prompt), "fixture_ignored") {
			if err = os.WriteFile(filepath.Join(root, "generated.go"), []byte("package demo\nfunc generated() int { return 1 }\n"), 0644); err != nil {
				panic(err)
			}
		}
		revert := strings.Contains(string(prompt), "fixture_revert") && !strings.Contains(string(prompt), "fixture finding")
		if probeCase {
			src := "package sample\nfunc Value()int{return 0}\n"
			if strings.Contains(string(prompt), "fixture finding") || strings.Contains(string(prompt), "Frozen failing regression") {
				src = strings.ReplaceAll(src, "return 0", "return 1")
			}
			if err = os.WriteFile(filepath.Join(root, "sample.go"), []byte(src), 0600); err != nil {
				panic(err)
			}
		}
		if strings.Contains(string(prompt), "fixture_slow_author") {
			marker, err := os.OpenFile(filepath.Join(filepath.Dir(output), "author-started"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err == nil {
				marker.Close()
				_ = os.WriteFile(filepath.Join(root, "partial.txt"), []byte("preserved"), 0644)
				time.Sleep(30 * time.Second)
			}
		}
		if strings.Contains(string(prompt), "Repair sample.go") {
			file := filepath.Join(root, "sample.go")
			data, err := os.ReadFile(file)
			if err != nil {
				panic(err)
			}
			if err = os.WriteFile(file, []byte(strings.Replace(string(data), "return active\n", "return active && !replay\n", 1)), 0600); err != nil {
				panic(err)
			}
		} else if err = os.WriteFile(filepath.Join(root, "implemented.txt"), []byte("done\n"), 0644); err != nil {
			panic(err)
		}
		if strings.Contains(string(prompt), "fixture_postreview") && !strings.Contains(string(prompt), "fixture_restore_original") {
			if err = os.WriteFile(filepath.Join(root, "implemented.txt"), []byte("done\n\n"), 0644); err != nil {
				panic(err)
			}
		}
		if strings.Contains(string(prompt), "fixture_reintroduce_bad") && strings.Contains(string(prompt), "fixture_diff_proof") {
			if err = os.WriteFile(filepath.Join(root, "notes.txt"), []byte("unrelated change"), 0644); err != nil {
				panic(err)
			}
		}
		if revert || strings.Contains(string(prompt), "fixture_reintroduce_bad") {
			if err = os.WriteFile(filepath.Join(root, "implemented.txt"), []byte("temporary\n"), 0644); err != nil {
				panic(err)
			}
		}
		result = map[string]any{"summary": "Реализовано", "blockers": []string{}, "commit_message": "test: implement task"}
		if strings.Contains(string(prompt), "fixture_author_cannot_run_checks") {
			result.(map[string]any)["blockers"] = []string{"Песочница запрещает запуск проверки"}
		}

	case "adjudicator":
		verdict := "confirmed"
		if strings.Contains(string(prompt), "fixture_minor_once") {
			verdict = "minor"
		}
		if strings.Contains(string(prompt), "fixture_hold_adjudication") {
			dir := filepath.Dir(output)
			if err := os.WriteFile(filepath.Join(dir, "adjudicator-started"), nil, 0600); err != nil {
				panic(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(dir, "adjudicator-released")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					panic("adjudicator fixture timed out")
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		recheck := strings.Contains(string(prompt), "Recheck prior blockers") && !strings.Contains(string(prompt), "fixture_persistent")
		if recheck {
			verdict = "disproved"
		}
		decisions := []any{}
		for _, match := range regexp.MustCompile(`"id":"((?:mr-note-[0-9]+-)?[a-f0-9]+)"`).FindAllStringSubmatch(string(prompt), -1) {
			verdict := verdict
			if strings.HasPrefix(match[1], "mr-note-2-") {
				if _, e := os.Stat(filepath.Join(root, "head", "missing.txt")); os.IsNotExist(e) {
					verdict = "unresolved"
				}
			}
			if strings.Contains(string(prompt), "fixture_mixed") && len(decisions) == 1 && !recheck {
				verdict = "unresolved"
			}
			if strings.Contains(string(prompt), "fixture_late_missing") && strings.HasPrefix(match[1], "mr-note-") {
				verdict = "unresolved"
			}
			severity := "major"
			if verdict == "minor" {
				severity = "minor"
			}
			decisions = append(decisions, map[string]any{"refs": refs, "severity": severity, "origin": "introduced", "counterargument": "checked existing safeguards", "evidence_level": map[bool]string{true: "reproduced", false: "static"}[probeCase && !recheck], "finding_id": match[1], "verdict": verdict, "evidence": map[bool]string{true: "current source disproves the original claim", false: "fixture scenario reproduced"}[recheck]})
		}
		result = map[string]any{"target_version": target, "decisions": decisions}
	case "diagnostician":
		if strings.Contains(string(prompt), "fixture_persistent") {
			result = map[string]any{"category": "implementation", "facts": []string{"same blocker"}, "evidence": []string{"unchanged SHA"}, "next_step": "try alternate guard", "confidence": "high"}
			break
		}
		fallthrough
	default:
		var checks []review.Check
		for _, name := range review.Categories[role] {
			checks = append(checks, review.Check{Name: name, Status: "passed", Reason: "fixture references a real line", Refs: refs})
		}
		result = map[string]any{"checks": checks, "target_version": target, "complete": true, "findings": []any{}, "incomplete_reasons": []string{}, "assessment": "Требования выполнены"}
		if role == "review_correctness" && strings.Contains(string(prompt), "Review the code.") {
			severity := ""
			if badReplay || strings.Contains(string(prompt), "fixture_major_once") {
				severity = "major"
			} else if strings.Contains(string(prompt), "fixture_minor_once") {
				severity = "minor"
			}
			if severity != "" {
				marker, err := os.OpenFile(filepath.Join(filepath.Dir(output), severity+"-observed"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err == nil {
					marker.Close()
					checks[0].Status = "failed"
					result.(map[string]any)["findings"] = []any{map[string]string{"check": checks[0].Name, "title": "fixture finding", "severity": severity, "location": fmt.Sprintf("%s:%d", refs[len(refs)-1].Path, refs[len(refs)-1].Line), "scenario": "fixture scenario", "impact": "fixture impact", "evidence": "fixture evidence", "suggested_fix": "fixture fix", "origin": "introduced", "scope_reason": "task acceptance"}}
					if strings.Contains(string(prompt), "fixture_mixed") {
						items := result.(map[string]any)["findings"].([]any)
						second := map[string]string{}
						for k, v := range items[0].(map[string]string) {
							second[k] = v
						}
						second["title"] = "missing requirement"
						second["scenario"] = "ask for missing input"
						result.(map[string]any)["findings"] = append(items, second)
					}
				}
			}
		}
	}
	data, _ := json.Marshal(result)
	if err = os.WriteFile(output, data, 0600); err != nil {
		panic(err)
	}
	if strings.Contains(string(prompt), "fixture_large_event") {
		event, _ := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{"id": "large-output", "type": "command_execution", "aggregated_output": strings.Repeat("x", (1<<20)+1024)}})
		fmt.Println(string(event))
	}
	fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":10}}`)
}
func profile(t *testing.T) contract.Profile {
	t.Helper()
	var p contract.Profile
	data, err := os.ReadFile("../../examples/profile.codex.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = contract.Decode(data, &p); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p.Connections["codex-main"] = contract.Connection{Provider: "codex", Binary: binary, MaxConcurrency: 2}
	p.Checks.Required = []contract.Command{{ID: "file", Argv: []string{"sh", "-c", "test \"$(cat implemented.txt)\" = done"}}}
	return p
}
func repo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	ctx := context.Background()
	if _, err := workspace.Git(ctx, root, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("source\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "initial"}} {
		if _, err := workspace.Git(ctx, root, args...); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
func TestAC01LocalCycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := control.New(ctx, db)
	source := repo(t)
	before, err := workspace.Git(ctx, source, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	input := contract.CreateRun{OperationID: contract.ID(), Key: "TEST-1", Repo: source, Base: "main", Task: "Добавить implemented.txt с текстом done.", Profile: profile(t)}
	dir := t.TempDir()
	input.Profile.SkillsDir = dir
	input.Profile.SkillTopics = map[string]contract.SkillTopic{"example": {Roles: []string{"author"}, Keywords: []string{"implemented"}}}
	if err := os.Mkdir(filepath.Join(dir, "example"), 0700); err != nil {
		t.Fatal(err)
	}
	const rule = "Check the exact example output."
	file := filepath.Join(dir, "example", "SKILL.md")
	if err := os.WriteFile(file, []byte(rule), 0600); err != nil {
		t.Fatal(err)
	}
	receipt, err := service.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	repeat, err := service.Create(ctx, input)
	if err != nil || repeat.RunID != receipt.RunID {
		t.Fatalf("idempotency: %+v %v", repeat, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	go service.Loop()
	defer service.Shutdown()
	var run contract.Run
	for {
		run, err = db.Get(ctx, receipt.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == "verified_local" {
			break
		}
		if run.Status == "attention_required" || run.Status == "failed" {
			jobs, _ := db.Jobs(ctx, run.ID)
			t.Fatalf("run stopped: %+v jobs %+v", run.Stop, jobs)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	for _, kind := range []string{"plan", "checks", "code"} {
		if _, ok := run.Gates[kind]; !ok {
			t.Fatalf("missing gate %s", kind)
		}
	}
	jobs, err := db.Jobs(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	reviews := 0
	for _, job := range jobs {
		if strings.HasPrefix(job.Role, "review_") {
			reviews++
			if !job.Reusable {
				t.Fatal("incomplete review accepted")
			}
		}
	}
	artifacts, err := db.Artifacts(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	prompts := map[string]string{}
	selections := map[string][]review.Selection{}
	for _, a := range artifacts {
		if a.Kind != "skill_selection" && a.Kind != "prompt" {
			continue
		}
		_, body, err := db.Artifact(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if a.Kind == "prompt" {
			prompts[a.JobID] = string(body)
			continue
		}
		var trace struct {
			Attempt string             `json:"attempt_id"`
			Skills  []review.Selection `json:"skills"`
		}
		if err = json.Unmarshal(body, &trace); err != nil || trace.Attempt == "" {
			t.Fatalf("invalid selection: %s", body)
		}
		selections[a.JobID] = trace.Skills
	}
	for _, job := range jobs {
		selected := selections[job.ID]
		prompt := prompts[job.ID]
		if len(selected) == 0 || selected[0].Name != job.Role || !strings.Contains(prompt, "# "+job.Role+"\n") || strings.Count(prompt, input.Task) != 1 {
			t.Fatalf("wrong prompt or trace for %s", job.Role)
		}
		if strings.Contains(prompt, rule) != (job.Role == "author") {
			t.Fatalf("wrong frozen instructions for %s", job.Role)
		}
		if strings.Contains(prompt, "complete=false") != strings.HasPrefix(job.Role, "review_") {
			t.Fatalf("wrong completion contract for %s", job.Role)
		}
	}
	metrics, err := db.Metrics(ctx, run.ID)
	if err != nil || metrics.Total.Attempts != 10 || metrics.Total.Input != 100 || metrics.Total.Output != 100 || metrics.Total.Cost != nil || metrics.Total.UnknownUsage != 0 {
		t.Fatalf("metrics: %+v, %v", metrics, err)
	}
	if reviews != 8 {
		t.Fatalf("got %d reviews", reviews)
	}
	after, err := workspace.Git(ctx, source, "rev-parse", "HEAD")
	if err != nil || after != before {
		t.Fatal("source HEAD modified")
	}
	if _, err = os.Stat(filepath.Join(source, "implemented.txt")); !os.IsNotExist(err) {
		t.Fatal("source files modified")
	}
	if run.CandidateSHA == before {
		t.Fatal("candidate not committed")
	}
}
func TestAC06ResponsesToolLoop(t *testing.T) {
	turn := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer scoped-secret" {
			t.Error("wrong credential scope")
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		turn++
		w.Header().Set("Content-Type", "application/json")
		if turn == 1 {
			fmt.Fprint(w, `{"status":"completed","usage":{"input_tokens":20,"output_tokens":2},"output":[{"type":"reasoning","id":"rs_1","summary":[]},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"marker.txt\"}"}]}`)
			return
		}
		var items []map[string]any
		if err := json.Unmarshal(body["input"], &items); err != nil {
			t.Error(err)
		}
		if len(items) != 4 || items[1]["type"] != "reasoning" || items[3]["call_id"] != "call_1" {
			t.Errorf("lost response ordering: %s", body["input"])
		}
		fmt.Fprint(w, `{"status":"completed","usage":{"input_tokens":20,"output_tokens":2},"output":[{"type":"message","content":[{"type":"output_text","text":"{\"plan_markdown\":\"marker read\",\"blockers\":[]}"}]}]}`)
	}))
	defer server.Close()
	t.Setenv("SCOPED_TOKEN", "scoped-secret")
	p := profile(t)
	p.Connections["http"] = contract.Connection{Provider: "openai", BaseURL: server.URL, API: "responses", AuthEnv: "SCOPED_TOKEN", MaxConcurrency: 1}
	p.Models["planner"] = contract.Model{Connection: "http", Model: "local-test"}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "marker.txt"), []byte("marker"), 0600); err != nil {
		t.Fatal(err)
	}
	var usage contract.Usage
	_, _, err := provider.New().Call(context.Background(), provider.Request{Usage: &usage, Job: contract.Job{ID: contract.ID(), AttemptID: contract.ID(), Role: "planner", Target: "target"}, Profile: p, Root: root, ExecutionDir: t.TempDir(), Prompt: "Read marker then return plan JSON"})
	if err != nil {
		t.Fatal(err)
	}
	if usage.Turns != 2 || usage.Input != 40 || usage.Output != 4 {
		t.Fatal(usage)
	}
	if turn != 2 {
		t.Fatalf("turns %d", turn)
	}
}
func TestReadOnlyAndTraversal(t *testing.T) {
	r := provider.Request{Job: contract.Job{Role: "planner", AttemptID: contract.ID()}, Profile: profile(t), Root: t.TempDir(), ExecutionDir: t.TempDir()}
	tools := provider.NewTools(r)
	for _, item := range []struct{ name, args string }{{"write_file", `{"path":"x","create":true,"content":"bad"}`}, {"read_file", `{"path":"../../etc/passwd"}`}, {"exec", `{"argv":["sh","-c","true"]}`}} {
		result, err := tools.Call(context.Background(), contract.ID(), item.name, []byte(item.args))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(result, "ERROR:") {
			t.Fatalf("unsafe tool succeeded: %s", result)
		}
	}
}

func waitRun(t *testing.T, ctx context.Context, s *store.Store, id, status string) contract.Run {
	t.Helper()
	for {
		r, err := s.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Status == status {
			return r
		}
		if r.Status == "attention_required" && status != "attention_required" {
			t.Fatalf("unexpected stop: %+v", r.Stop)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", status, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}
func TestAC02ResumeOnlyFailedReviewer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := control.New(ctx, s)
	p := profile(t)
	p.Limits.Attempts = 1
	receipt, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "RETRY-1", Repo: repo(t), Base: "main", Task: "fixture_fail_once добавить файл", Profile: p})
	if err != nil {
		t.Fatal(err)
	}
	go svc.Loop()
	defer svc.Shutdown()
	stopped := waitRun(t, ctx, s, receipt.RunID, "attention_required")
	if stopped.Stop.Category != "budget_exhausted" || stopped.Stop.JobID == "" {
		t.Fatalf("wrong stop %+v", stopped.Stop)
	}
	jobs, err := s.Jobs(ctx, receipt.RunID)
	if err != nil {
		t.Fatal(err)
	}
	saved := map[string]string{}
	for _, j := range jobs {
		if j.Reusable {
			saved[j.ID] = j.ArtifactID
		}
	}
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: stopped.Revision, Action: "extend"}
	a.Params.Budget = "provider_attempts"
	a.Params.JobID = stopped.Stop.JobID
	a.Params.Add = 1
	a.Params.Reason = "fixture restored"
	if _, err = svc.Action(ctx, stopped.ID, a); err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, ctx, s, stopped.ID, "verified_local")
	if finished.Budgets["plan_rounds"].Consumed != 1 {
		t.Fatal("review round charged twice")
	}
	jobs, err = s.Jobs(ctx, receipt.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if old, ok := saved[j.ID]; ok && (j.ArtifactID != old || j.Attempts != 1) {
			t.Fatal("successful reviewer repeated", j)
		}
	}
}
func TestAC03InterruptedAuthorPreservesWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	firstCtx, stopFirst := context.WithCancel(ctx)
	svc := control.New(firstCtx, s)
	receipt, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "RESUME-1", Repo: repo(t), Base: "main", Task: "fixture_slow_author добавить файл", Profile: profile(t)})
	if err != nil {
		t.Fatal(err)
	}
	go svc.Loop()
	marker := filepath.Join(s.RunDir(receipt.RunID), "execution", "author-started")
	for {
		if _, err = os.Stat(marker); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	stopFirst()
	svc.Shutdown()
	if err = s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(s.RunDir(receipt.RunID), "work", "partial.txt")
	data, err := os.ReadFile(partial)
	if err != nil || string(data) != "preserved" {
		t.Fatal("partial work lost", err)
	}
	second := control.New(ctx, s)
	interrupted, err := s.Get(ctx, receipt.RunID)
	if err != nil {
		t.Fatal(err)
	}
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: interrupted.Revision, Action: "resume"}
	a.Params.Reason = "controller restored"
	if _, err = second.Action(ctx, receipt.RunID, a); err != nil {
		t.Fatal(err)
	}
	go second.Loop()
	defer second.Shutdown()
	waitRun(t, ctx, s, receipt.RunID, "verified_local")
	data, err = os.ReadFile(partial)
	if err != nil || string(data) != "preserved" {
		t.Fatal("resume discarded work", err)
	}
}

func TestAC12ExtendRoundPreservesChecks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := control.New(ctx, s)
	p := profile(t)
	p.Limits.CodeRounds = 1
	receipt, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "BUDGET-1", Repo: repo(t), Base: "main", Task: "fixture_major_once добавить implemented.txt", Profile: p})
	if err != nil {
		t.Fatal(err)
	}
	go svc.Loop()
	defer svc.Shutdown()
	stopped := waitRun(t, ctx, s, receipt.RunID, "attention_required")
	if stopped.Stop.Budget != "code_rounds" {
		t.Fatalf("wrong stop %+v", stopped.Stop)
	}
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: stopped.Revision, Action: "extend"}
	a.Params.Budget = "code_rounds"
	a.Params.Add = 1
	if _, err = svc.Action(ctx, stopped.ID, a); err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, ctx, s, stopped.ID, "verified_local")
	if finished.Budgets["code_rounds"].Consumed != 2 || finished.Budgets["check_cycles"].Consumed != 1 {
		t.Fatalf("evidence/attempt counters conflated: %+v", finished.Budgets)
	}
}

func TestExtendBudgetsAtomically(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := control.New(ctx, s)
	defer svc.Shutdown()
	r := contract.Run{ID: contract.ID(), Status: "running", Budgets: map[string]contract.Budget{
		"plan_rounds": {Limit: 5, Consumed: 5}, "check_cycles": {Limit: 7, Consumed: 7},
	}}
	r.Profile.Limits.Attempts = 1
	if _, err = s.Create(ctx, r, contract.ID(), "fixture", nil); err != nil {
		t.Fatal(err)
	}
	job, err := s.Reserve(ctx, r.ID, "code_review", "review_correctness", "fixture", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Update(ctx, r.ID, func(current *contract.Run) error {
		current.Status = "attention_required"
		current.Stop = &contract.Stop{Category: "budget_exhausted", Budget: "provider_attempts", JobID: job.ID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stopped, err := s.Get(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	action := contract.Action{OperationID: contract.ID(), ExpectedRevision: stopped.Revision, Action: "extend"}
	extensions := []contract.BudgetExtension{
		{Budget: "provider_attempts", JobID: job.ID, Add: 2},
		{Budget: "plan_rounds", Add: 1},
		{Budget: "check_cycles", Add: 3},
	}
	for _, invalid := range [][]contract.BudgetExtension{
		{extensions[1], extensions[2]},
		append(slices.Clone(extensions), contract.BudgetExtension{Budget: "unknown", Add: 1}),
	} {
		action.Params.Extensions = invalid
		if _, err = svc.Action(ctx, r.ID, action); err == nil {
			t.Fatalf("accepted invalid extensions: %+v", invalid)
		}
	}
	unchanged, err := s.Get(ctx, r.ID)
	if err != nil || unchanged.Revision != stopped.Revision || unchanged.Status != "attention_required" {
		t.Fatalf("invalid action changed run: %+v (%v)", unchanged, err)
	}
	jobs, err := s.Jobs(ctx, r.ID)
	if err != nil || len(jobs) != 1 || jobs[0].AttemptLimit != 1 {
		t.Fatalf("invalid action changed job: %+v (%v)", jobs, err)
	}
	action.Params.Extensions = extensions
	for range 2 {
		receipt, err := svc.Action(ctx, r.ID, action)
		if err != nil {
			t.Fatal(err)
		}
		updated := receipt.Run
		if receipt.Revision != stopped.Revision+1 || updated.Status != "queued" || updated.Stop != nil ||
			updated.Budgets["plan_rounds"] != (contract.Budget{Limit: 6, Consumed: 5}) ||
			updated.Budgets["check_cycles"] != (contract.Budget{Limit: 10, Consumed: 7}) {
			t.Fatalf("unexpected updated run: %+v", updated)
		}
	}
	jobs, err = s.Jobs(ctx, r.ID)
	if err != nil || len(jobs) != 1 || jobs[0].AttemptLimit != 3 || jobs[0].Attempts != 1 {
		t.Fatalf("unexpected updated job: %+v (%v)", jobs, err)
	}
}

func TestCodexSolHighProfile(t *testing.T) {
	p := profile(t)
	for role, model := range p.Models {
		model.Model = "gpt-6.2-sol"
		model.ReasoningEffort = "high"
		p.Models[role] = model
	}
	if err := p.Validate(false); err != nil {
		t.Fatal(err)
	}
	for role, model := range p.Models {
		if model.Model != "gpt-6.2-sol" || model.ReasoningEffort != "high" {
			t.Fatalf("role %s: %+v", role, model)
		}
	}
	target := contract.Hash([]byte("sol-high"))
	_, log, err := provider.New().Call(context.Background(), provider.Request{
		Job:     contract.Job{ID: contract.ID(), AttemptID: contract.ID(), Role: "planner", Target: target},
		Profile: p, Root: t.TempDir(), ExecutionDir: t.TempDir(),
		Prompt: "Role planner. Target " + target + ". fixture_expect_sol_high",
	})
	if err != nil {
		t.Fatalf("Codex model/effort forwarding: %v %s", err, log)
	}
	model := p.Models["planner"]
	model.ReasoningEffort = "bogus"
	p.Models["planner"] = model
	if err := p.Validate(false); err == nil {
		t.Fatal("invalid reasoning effort accepted")
	}
}

func TestCodexLargeJSONEvent(t *testing.T) {
	target := contract.Hash([]byte("large-event"))
	_, log, err := provider.New().Call(context.Background(), provider.Request{
		Job:     contract.Job{ID: contract.ID(), AttemptID: contract.ID(), Role: "planner", Target: target},
		Profile: profile(t), Root: t.TempDir(), ExecutionDir: t.TempDir(),
		Prompt: "Role planner. Target " + target + ". fixture_large_event",
	})
	if err != nil {
		t.Fatalf("large complete event rejected: %v (log bytes %d)", err, len(log))
	}
}

func TestCheckRetainedAuthorChanges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	database, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := control.New(ctx, database)
	receipt, err := service.Create(ctx, contract.CreateRun{
		OperationID: contract.ID(), Key: "RETAINED-1", Repo: repo(t),
		Base: "main", Task: "fixture_author_cannot_run_checks", Profile: profile(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	go service.Loop()
	defer service.Shutdown()
	stopped := waitRun(t, ctx, database, receipt.RunID, "attention_required")
	if stopped.Phase != "implement" || stopped.Stop.Category != "clarification_required" {
		t.Fatalf("unexpected stop: %s %+v", stopped.Phase, stopped.Stop)
	}
	if stopped.Budgets["check_cycles"].Consumed != 0 || stopped.CandidateSHA != stopped.BaseSHA {
		t.Fatal("checks or commit occurred before user action")
	}
	action := contract.Action{OperationID: contract.ID(), ExpectedRevision: stopped.Revision, Action: "check_changes"}
	action.Params.Reason = "Запустить проверки на хосте"
	if _, err = service.Action(ctx, stopped.ID, action); err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, ctx, database, stopped.ID, "verified_local")
	if finished.PlanVersion != stopped.PlanVersion || finished.InputVersion != stopped.InputVersion {
		t.Fatal("plan or inputs changed")
	}
	if finished.CandidateSHA == stopped.CandidateSHA || finished.Gates["checks"].SHA != finished.CandidateSHA {
		t.Fatal("retained changes were not checked as a new candidate")
	}
	jobs, err := database.Jobs(ctx, stopped.ID)
	if err != nil {
		t.Fatal(err)
	}
	authors := 0
	for _, job := range jobs {
		if job.Role == "author" {
			authors++
			if job.Attempts != 1 {
				t.Fatal("author was called again")
			}
		}
	}
	if authors != 1 {
		t.Fatalf("expected one author job, got %d", authors)
	}
}

func TestReviewModes(t *testing.T) {
	for _, tc := range []struct {
		name               string
		mode               contract.ReviewMode
		switchDuringReview bool
		wantRounds         int
	}{
		{name: "strict by default", wantRounds: 2},
		{name: "standard accepts minor", mode: contract.ReviewStandard, wantRounds: 1},
		{name: "switch applies to in-flight arbitration", mode: contract.ReviewStandard, switchDuringReview: true, wantRounds: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			svc := control.New(ctx, db)
			task := "fixture_minor_once"
			if tc.switchDuringReview {
				task += " fixture_hold_adjudication"
			}
			receipt, err := svc.Create(ctx, contract.CreateRun{
				OperationID: contract.ID(), Key: "MODE-1", Repo: repo(t), Base: "main",
				Task: task, Profile: profile(t), ReviewMode: tc.mode,
			})
			if err != nil {
				t.Fatal(err)
			}
			go svc.Loop()
			defer svc.Shutdown()
			if tc.switchDuringReview {
				dir := filepath.Join(db.RunDir(receipt.RunID), "execution")
				for {
					if _, err := os.Stat(filepath.Join(dir, "adjudicator-started")); err == nil {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(20 * time.Millisecond):
					}
				}
				run, err := db.Get(ctx, receipt.RunID)
				if err != nil {
					t.Fatal(err)
				}
				if run.Status != "running" || run.Phase != "code_review" {
					t.Fatalf("expected active review, got %s/%s", run.Status, run.Phase)
				}
				action := contract.Action{OperationID: contract.ID(), ExpectedRevision: run.Revision, Action: "set_review_mode"}
				action.Params.ReviewMode = contract.ReviewStrict
				accepted, err := svc.Action(ctx, run.ID, action)
				if err != nil {
					t.Fatal(err)
				}
				if accepted.Run.Status != run.Status || accepted.Run.InputVersion != run.InputVersion {
					t.Fatal("switch restarted the run or changed frozen inputs")
				}
				if err := os.WriteFile(filepath.Join(dir, "adjudicator-released"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			finished := waitRun(t, ctx, db, receipt.RunID, "verified_local")
			metrics, err := db.Metrics(ctx, finished.ID)
			if err != nil || metrics.Total.Minor != 1 || metrics.Roles["review_correctness"].Minor != 1 {
				t.Fatalf("lost adjudication: %+v %v", metrics, err)
			}
			if count := finished.Budgets["code_rounds"].Consumed; count != tc.wantRounds {
				t.Fatalf("wanted %d code rounds, got %d", tc.wantRounds, count)
			}
			if tc.wantRounds == 2 && (finished.ReviewMode != contract.ReviewStrict || len(finished.Findings) != 0) {
				t.Fatal("strict run finished with open findings")
			}
		})
	}
}

func TestPlanRoutesAuthorBeforeFirstEdit(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	defer svc.Shutdown()
	project := repo(t)
	if err := os.Mkdir(filepath.Join(project, "internal"), 0700); err != nil {
		t.Fatal(err)
	}
	src := "package worker\nimport _ \"go.temporal.io/sdk/workflow\"\nfunc f(){go f()}\n"
	if err := os.WriteFile(filepath.Join(project, "internal/worker.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "internal/worker.go"}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "fixture"}} {
		if _, err := workspace.Git(ctx, project, args...); err != nil {
			t.Fatal(err)
		}
	}
	p := profile(t)
	p.GitLab = &contract.GitLab{BaseURL: "https://fixture.example.org", ProjectID: 42, TargetBranch: "main", PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}, AuthEnv: "ZAVOD_GITLAB_TOKEN"}
	res, err := svc.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "TEST-1", Repo: project, Base: "main", Task: "fixture_plan_path fix bug and add implemented.txt", Profile: p})
	if err != nil {
		t.Fatal(err)
	}
	svc.Engine.Execute(ctx, res.RunID)
	r, err := db.Get(ctx, res.RunID)
	if err != nil || r.Status != "verified_local" || r.Bugfix {
		t.Fatalf("%v %s %+v", err, r.Status, r.Stop)
	}
	m, err := db.Metrics(ctx, r.ID)
	if err != nil || m.CodeRounds != 1 || m.PlanRounds != 1 || m.Diff == nil || m.Diff.SHA != r.CandidateSHA || m.Diff.Files != 1 || m.Diff.Additions != 1 || m.Diff.Deletions != 0 {
		t.Fatalf("%v %+v %+v", err, m, m.Diff)
	}
	arts, err := db.Artifacts(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range arts {
		if a.Kind != "skill_selection" && a.Kind != "mr_description" {
			continue
		}
		_, data, err := db.Artifact(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if a.Kind == "mr_description" {
			for _, part := range []string{r.CandidateSHA, "Реализовано", "(file)", "результат не подтверждён"} {
				if !strings.Contains(string(data), part) {
					t.Fatal(string(data))
				}
			}
			seen[a.Kind] = true
			continue
		}
		var trace struct {
			Role   string
			Skills []review.Selection
		}
		if err := json.Unmarshal(data, &trace); err != nil {
			t.Fatal(err)
		}
		if trace.Role != "author" && trace.Role != "planner" {
			continue
		}
		seen[trace.Role] = true
		layers := map[string]string{}
		for _, skill := range trace.Skills {
			layers[skill.Name] = skill.Layer
		}
		if layers["ponytail"] != "core" || layers["impact_analysis"] != "core" || layers["regression_first"] != "event" {
			t.Fatal(layers)
		}
		if trace.Role == "planner" && layers["temporal_replay"] != "" {
			t.Fatal(layers)
		}
		if trace.Role == "author" {
			if layers["mr_description"] != "event" {
				t.Fatal(layers)
			}
			for _, name := range []string{"temporal", "go", "temporal_replay", "go_concurrency"} {
				if layers[name] != "domain" {
					t.Fatal(layers)
				}
			}
		}
	}
	if len(seen) != 3 {
		t.Fatal(seen)
	}
}
