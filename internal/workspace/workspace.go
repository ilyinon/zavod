package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
)

func Git(ctx context.Context, dir string, args ...string) (string, error) {
	argv := append([]string{"git", "-c", "core.hooksPath=/dev/null"}, args...)
	r, err := process.Run(ctx, process.Request{Argv: argv, Dir: dir, Env: process.Env(map[string]string{"GIT_TERMINAL_PROMPT": "0"}), Timeout: 2 * time.Minute})
	if err != nil || r.Category != "success" || r.Truncated {
		return "", fmt.Errorf("git %s: %s (%v)", strings.Join(args, " "), r.Output, err)
	}
	return strings.TrimSpace(r.Output), nil
}
func Resolve(ctx context.Context, repo, base string) (string, string, error) {
	repo, err := filepath.Abs(repo)
	if err != nil {
		return "", "", err
	}
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		return "", "", err
	}
	root, err := Git(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", err
	}
	sha, err := Git(ctx, root, "rev-parse", "--verify", base+"^{commit}")
	if err != nil {
		return "", "", err
	}
	if err = ValidateTree(ctx, root, sha); err != nil {
		return "", "", err
	}
	return root, sha, nil
}
func ValidateTree(ctx context.Context, repo, sha string) error {
	listing, err := Git(ctx, repo, "ls-tree", "-rz", sha)
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(listing, "\x00") {
		if entry == "" {
			continue
		}
		parts := strings.SplitN(entry, "\t", 2)
		if len(parts) != 2 {
			return fmt.Errorf("неверный ls-tree")
		}
		file := parts[1]
		if strings.HasPrefix(parts[0], "160000") {
			return fmt.Errorf("submodule требует отдельного запуска: %s", file)
		}
		if strings.HasPrefix(parts[0], "120000") {
			link, err := Git(ctx, repo, "show", sha+":"+file)
			if err != nil {
				return err
			}
			dest := path.Clean(path.Join(path.Dir(file), link))
			if path.IsAbs(link) || dest == ".." || strings.HasPrefix(dest, "../") {
				return fmt.Errorf("symlink выходит за корень: %s -> %s", file, link)
			}
		}
	}
	return nil
}
func Prepare(ctx context.Context, runDir string, r contract.Run) error {
	work := filepath.Join(runDir, "work")
	if _, err := os.Stat(work); err == nil {
		marker, err := os.ReadFile(filepath.Join(runDir, "owner"))
		if err != nil || string(marker) != r.ID {
			return fmt.Errorf("рабочая копия имеет неизвестного владельца")
		}
		return nil
	}
	if _, err := Git(ctx, runDir, "clone", "--no-hardlinks", "--no-local", "--no-checkout", r.Repo, work); err != nil {
		return err
	}
	if _, err := Git(ctx, work, "checkout", "-b", r.Branch, r.BaseSHA); err != nil {
		return err
	}
	remotes, err := Git(ctx, work, "remote")
	if err != nil {
		return err
	}
	for _, remote := range strings.Fields(remotes) {
		if _, err = Git(ctx, work, "remote", "remove", remote); err != nil {
			return err
		}
	}
	return process.Atomic(filepath.Join(runDir, "owner"), []byte(r.ID), 0600)
}

// CheckCheckout copies committed objects only. Keep the verification index,
// config and writable files independent of the author's checkout.
func CheckCheckout(ctx context.Context, runDir string, r contract.Run) (string, error) {
	dir, err := os.MkdirTemp(runDir, "verify-")
	if err != nil {
		return "", err
	}
	if _, err = Git(ctx, runDir, "clone", "--no-hardlinks", "--single-branch", "--branch", r.Branch, "--", filepath.Join(runDir, "work"), dir); err == nil {
		_, err = Git(ctx, dir, "remote", "remove", "origin")
	}
	if err == nil {
		err = Clean(ctx, dir, r.CandidateSHA, r.Branch)
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func SameTree(ctx context.Context, work, base, candidate string) (bool, error) {
	a, err := Git(ctx, work, "rev-parse", "--verify", base+"^{tree}")
	if err != nil {
		return false, err
	}
	b, err := Git(ctx, work, "rev-parse", "--verify", candidate+"^{tree}")
	if err != nil {
		return false, err
	}
	return a == b, nil
}

func Clean(ctx context.Context, work, sha, branch string) error {
	head, err := Git(ctx, work, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head != sha {
		return fmt.Errorf("HEAD %s отличается от candidate %s", head, sha)
	}
	actual, err := Git(ctx, work, "branch", "--show-current")
	if err != nil {
		return err
	}
	if actual != branch {
		return fmt.Errorf("изменена ветка рабочей копии")
	}
	flags, err := Git(ctx, work, "ls-files", "-v")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(flags, "\n") {
		if line != "" && (line[0] == 'S' || line[0] >= 'a' && line[0] <= 'z') {
			return fmt.Errorf("скрытые изменения index flags: %s", line)
		}
	}
	status, err := Git(ctx, work, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status != "" {
		return fmt.Errorf("рабочее дерево изменено: %s", status)
	}
	return ValidateTree(ctx, work, sha)
}

type commitIntent struct {
	Version   int    `json:"version"`
	Parent    string `json:"parent"`
	Tree      string `json:"tree"`
	Candidate string `json:"candidate"`
}

func Commit(ctx context.Context, runDir string, r contract.Run, message string) (string, error) {
	work := filepath.Join(runDir, "work")
	expected := r.CandidateSHA
	if expected == "" {
		expected = r.BaseSHA
	}
	if err := ValidateMessage(r, message); err != nil {
		return "", err
	}
	branch, err := Git(ctx, work, "branch", "--show-current")
	if err != nil || branch != r.Branch {
		return "", fmt.Errorf("автор изменил ветку")
	}
	head, err := Git(ctx, work, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	key := contract.Digest([]string{r.ID, r.InputVersion, r.PlanVersion, expected, message})
	intentPath := filepath.Join(runDir, "commits", key+".json")
	var intent commitIntent
	data, readErr := os.ReadFile(intentPath)
	if readErr == nil {
		if err = json.Unmarshal(data, &intent); err != nil {
			return "", err
		}
		if intent.Version != 1 || intent.Parent != expected || intent.Candidate == "" || intent.Tree == "" {
			return "", fmt.Errorf("неверное намерение коммита")
		}
		tree, err := Git(ctx, work, "rev-parse", "--verify", intent.Candidate+"^{tree}")
		if err != nil {
			return "", err
		}
		parents, err := Git(ctx, work, "show", "-s", "--format=%P", intent.Candidate)
		if err != nil {
			return "", err
		}
		body, err := Git(ctx, work, "show", "-s", "--format=%B", intent.Candidate)
		if err != nil {
			return "", err
		}
		if tree != intent.Tree || parents != expected || body != strings.TrimSpace(message) {
			return "", fmt.Errorf("намерение не соответствует коммиту")
		}
		if head == intent.Candidate {
			return head, Clean(ctx, work, head, r.Branch)
		}
	} else if !os.IsNotExist(readErr) {
		return "", readErr
	}
	if head != expected {
		return "", fmt.Errorf("автор изменил HEAD, требуется сверка")
	}
	if _, err = Git(ctx, work, "add", "--all"); err != nil {
		return "", err
	}
	tree, err := Git(ctx, work, "write-tree")
	if err != nil {
		return "", err
	}
	parentTree, err := Git(ctx, work, "rev-parse", expected+"^{tree}")
	if err != nil {
		return "", err
	}
	if tree == parentTree {
		return head, Clean(ctx, work, head, r.Branch)
	}
	if readErr == nil {
		if tree != intent.Tree {
			return "", fmt.Errorf("дерево изменено после намерения коммита")
		}
	} else {
		candidate, err := Git(ctx, work, "-c", "user.name=ReviewLoop", "-c", "user.email=reviewloop@localhost", "-c", "commit.gpgsign=false", "commit-tree", tree, "-p", expected, "-m", message)
		if err != nil {
			return "", err
		}
		intent = commitIntent{Version: 1, Parent: expected, Tree: tree, Candidate: candidate}
		data, err = json.Marshal(intent)
		if err != nil {
			return "", err
		}
		if err = process.Atomic(intentPath, data, 0600); err != nil {
			return "", err
		}
	}
	if _, err = Git(ctx, work, "update-ref", "refs/heads/"+r.Branch, intent.Candidate, expected); err != nil {
		return "", err
	}
	return intent.Candidate, Clean(ctx, work, intent.Candidate, r.Branch)
}
func ValidateMessage(r contract.Run, message string) error {
	subject := strings.Split(message, "\n")[0]
	if strings.TrimSpace(subject) == "" {
		return fmt.Errorf("пустое commit message")
	}
	policy := r.Profile.CommitPolicy
	if policy.RequireKey && !strings.Contains(subject, r.Key) {
		return fmt.Errorf("commit message должен содержать %s", r.Key)
	}
	if policy.SubjectPattern != "" && !regexp.MustCompile(policy.SubjectPattern).MatchString(subject) {
		return fmt.Errorf("commit message не соответствует subject_pattern")
	}
	for _, pattern := range policy.ForbiddenPatterns {
		if regexp.MustCompile(pattern).MatchString(message) {
			return fmt.Errorf("запрещённый шаблон commit message")
		}
	}
	return nil
}
func Snapshot(ctx context.Context, runDir string, r contract.Run, id string) (string, error) {
	dir := filepath.Join(runDir, "snapshots", id)
	if !filepath.IsLocal(id) || filepath.Base(id) != id || id == "." {
		return "", fmt.Errorf("invalid snapshot id")
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return "", err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	complete := false
	defer func() {
		if !complete {
			os.RemoveAll(dir)
		}
	}()
	work := filepath.Join(runDir, "work")
	sha := r.CandidateSHA
	if sha == "" {
		sha = r.BaseSHA
	}
	for _, item := range []struct{ name, sha string }{{"head", sha}, {"base", r.BaseSHA}} {
		if err := exportTree(ctx, work, item.sha, filepath.Join(dir, item.name)); err != nil {
			return "", err
		}
	}
	diff, err := Git(ctx, work, "diff", r.BaseSHA, sha, "--")
	if err != nil {
		return "", err
	}
	for file, text := range map[string]string{"task.md": r.Task, "plan.md": r.Plan, "feedback.md": r.Feedback, "diff.patch": diff} {
		if err = process.Atomic(filepath.Join(dir, "artifacts", file), []byte(text), 0600); err != nil {
			return "", err
		}
	}
	complete = true
	return dir, nil
}

// Read raw objects. Archive attributes and checkout filters must not change evidence.
func exportTree(ctx context.Context, work, sha, dest string) error {
	listing, err := Git(ctx, work, "--no-replace-objects", "ls-tree", "-rz", sha)
	if err != nil {
		return err
	}
	type entry struct{ mode, oid, name string }
	var files []entry
	var input strings.Builder
	for _, raw := range strings.Split(listing, "\x00") {
		if raw == "" {
			continue
		}
		meta, name, ok := strings.Cut(raw, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || f[1] != "blob" || !filepath.IsLocal(name) || path.Clean(name) != name || (f[0] != "100644" && f[0] != "100755" && f[0] != "120000") {
			return fmt.Errorf("invalid tree entry %q", raw)
		}
		files = append(files, entry{f[0], f[2], name})
		input.WriteString(f[2] + "\n")
	}
	if err = os.Mkdir(dest, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "cat-file", "--batch")
	cmd.Dir = work
	cmd.Env = process.Env(map[string]string{"GIT_TERMINAL_PROMPT": "0"})
	cmd.Stdin = strings.NewReader(input.String())
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	waited := false
	defer func() {
		if !waited {
			cancel()
			pipe.Close()
			cmd.Wait()
		}
	}()
	reader := bufio.NewReader(pipe)
	var total int64
	for _, file := range files {
		header, err := reader.ReadString('\n')
		if err != nil {
			return err
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[0] != file.oid || fields[1] != "blob" {
			return fmt.Errorf("invalid blob for %q", file.name)
		}
		n, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || n < 0 || n > (2<<30)-total {
			return fmt.Errorf("invalid size or tree exceeds 2 GiB at %q", file.name)
		}
		total += n
		if err = root.MkdirAll(path.Dir(file.name), 0700); err != nil {
			return err
		}
		if file.mode == "120000" {
			if n > 4096 {
				return fmt.Errorf("invalid symlink length")
			}
			data := make([]byte, n)
			if _, err = io.ReadFull(reader, data); err != nil {
				return err
			}
			link := string(data)
			if path.IsAbs(link) || !filepath.IsLocal(path.Join(path.Dir(file.name), link)) {
				return fmt.Errorf("unsafe symlink %q", file.name)
			}
			if err = root.Symlink(link, file.name); err != nil {
				return err
			}
		} else {
			mode := os.FileMode(0644)
			if file.mode == "100755" {
				mode = 0755
			}
			out, err := root.OpenFile(file.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			_, err = io.CopyN(out, reader, n)
			if err == nil {
				err = out.Chmod(mode)
			}
			closeErr := out.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
		}
		if b, err := reader.ReadByte(); err != nil || b != '\n' {
			return fmt.Errorf("truncated blob %q", file.name)
		}
	}
	if _, err = reader.ReadByte(); err != io.EOF {
		return fmt.Errorf("unexpected git batch output: %v", err)
	}
	waited = true
	return cmd.Wait()
}
func Environment(p contract.Profile) ([]string, []string, error) {
	extra := map[string]string{}
	secrets := []string{}
	for k, v := range p.Execution.Env {
		extra[k] = v
	}
	for k, ref := range p.Execution.SecretEnv {
		value, ok := os.LookupEnv(ref)
		if !ok {
			return nil, nil, fmt.Errorf("отсутствует переменная %s", ref)
		}
		extra[k] = value
		secrets = append(secrets, value)
	}
	return process.Env(extra), secrets, nil
}
func Secrets(p contract.Profile) []string {
	values := map[string]bool{}
	if p.Sources != nil {
		values[os.Getenv(p.Sources.Jira.TokenEnv)] = true
		if p.Sources.Confluence != nil {
			values[os.Getenv(p.Sources.Confluence.TokenEnv)] = true
		}
	}
	for _, connection := range p.Connections {
		values[os.Getenv(connection.AuthEnv)] = true
	}
	if p.Forge() != nil {
		values[os.Getenv(p.Forge().AuthEnv)] = true
	}
	for _, ref := range p.Execution.SecretEnv {
		values[os.Getenv(ref)] = true
	}
	delete(values, "")
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Slice(result, func(i, j int) bool {
		if len(result[i]) != len(result[j]) {
			return len(result[i]) > len(result[j])
		}
		return result[i] < result[j]
	})
	return result
}

func Rules(repo string) (string, error) {
	var dirs []string
	for dir := repo; ; dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
		if dir == filepath.Dir(dir) {
			break
		}
	}
	var result strings.Builder
	for i := len(dirs) - 1; i >= 0; i-- {
		file := filepath.Join(dirs[i], "AGENTS.md")
		data, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&result, "\n# %s\n%s\n", file, data)
	}
	return result.String(), nil
}
