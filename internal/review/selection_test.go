package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"reviewloop/internal/contract"
)

func registry(t *testing.T) Registry {
	t.Helper()
	r, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBuiltinSkillStyle(t *testing.T) {
	r := registry(t)
	seen := map[string]string{}
	for name, skill := range r {
		body, ok := strings.CutPrefix(skill, "# "+name+"\n\n")
		count := len(strings.Fields(body))
		if !ok || count == 0 || count > 80 {
			t.Errorf("%s: expected matching H1 and 1..80 words, got %d", name, count)
		}
		for _, ch := range body {
			if unicode.IsLetter(ch) && !unicode.Is(unicode.Latin, ch) {
				t.Errorf("%s: write skill instructions in English (%q)", name, ch)
				break
			}
		}
		if prior := seen[body]; prior != "" {
			t.Errorf("%s duplicates %s", name, prior)
		}
		seen[body] = name
	}
}

func names(ss []Selection) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Name)
	}
	return out
}

func TestSkillRouting(t *testing.T) {
	r := registry(t)
	cases := []struct {
		role    string
		signals Signals
		want    string
	}{
		{"planner", Signals{}, "planner requirements_analysis codebase_exploration architecture"},
		{"author", Signals{}, "author self_review testing"},
		{"diagnostician", Signals{}, "diagnostician root_cause_analysis"},
		{"review_minimalism", Signals{}, "review_minimalism architecture"},
		{"review_consistency", Signals{}, "review_consistency architecture"},
		{"review_correctness", Signals{}, "review_correctness testing"},
		{"review_compatibility", Signals{}, "review_compatibility"},
		{"adjudicator", Signals{}, "adjudicator"},
		{"test_generator", Signals{Task: "integration tests"}, "test_generator testing"},
		{"adjudicator", Signals{Task: "Изменить обработку ошибок в Go"}, "adjudicator go"},
		{"adjudicator", Signals{Task: "helmets prototype gopher temporalities", Paths: []string{"docs/temporal.md", "README.md"}, GoModule: true}, "adjudicator"},
		{"adjudicator", Signals{Paths: []string{".gitlab/ci/test.yml", "chart/templates/service.yaml"}}, "adjudicator gitlab_ci kubernetes"},
		{"author", Signals{Task: "Почини GitLab CI"}, "author self_review testing gitlab_ci gitlab_ci_repair"},
		{"diagnostician", Signals{CIFailure: true}, "diagnostician root_cause_analysis gitlab_ci gitlab_ci_repair"},
		{"review_correctness", Signals{Paths: []string{"internal/activity.go"}, Imports: []string{"go.temporal.io/sdk/activity"}}, "review_correctness testing temporal go distributed_systems"},
		{"review_compatibility", Signals{Paths: []string{"service.proto"}}, "review_compatibility grpc api_design"},
		{"review_correctness", Signals{Paths: []string{"db/migrations/002.sql"}, Task: "PostgreSQL"}, "review_correctness testing postgresql database_migrations"},
		{"adjudicator", Signals{Task: "RBAC access", Plan: "проверить метрики"}, "adjudicator security observability"},
		{"adjudicator", Signals{Task: "benchmark refactoring integration tests rollout"}, "adjudicator deployment_safety integration_testing performance refactoring"},
		{"adjudicator", Signals{Imports: []string{"sync/atomic", "github.com/jackc/pgx/v5", "google.golang.org/grpcx"}}, "adjudicator go_concurrency postgresql"},
	}
	reached := map[string]bool{}
	for _, tc := range cases {
		got := r.Select(tc.role, tc.signals)
		if s := strings.Join(names(got), " "); s != tc.want {
			t.Errorf("%+v: got %q, want %q", tc.signals, s, tc.want)
		}
		for _, m := range got {
			reached[m.Name] = true
			if m.Source == "" || m.Hash != contract.Hash([]byte(r[m.Name])) || m.Bytes != len(r[m.Name]) {
				t.Fatal(m)
			}
		}
	}
	for name := range r {
		if !reached[name] {
			t.Errorf("missing selection case for %s", name)
		}
	}
}

func TestSkillSelectionIsBoundedAndDeterministic(t *testing.T) {
	r := registry(t)
	s := Signals{Task: "security grpc postgres API temporal Kubernetes gitlab ci", Paths: []string{"a.go", "b.go"}, Imports: []string{"sync", "sync", "github.com/jackc/pgx/v5"}}
	want := r.Select("author", s)
	if len(want) != 8 || want[3].Source != "import" || want[4].Name != "postgresql" || want[5].Name != "go" {
		t.Fatal(want)
	}
	for range 100 {
		slices.Reverse(s.Paths)
		slices.Reverse(s.Imports)
		if !slices.Equal(want, r.Select("author", s)) {
			t.Fatal("unstable routing")
		}
	}
}

func TestSkillsFollowChangedCode(t *testing.T) {
	r := registry(t)
	dir := t.TempDir()
	put(t, dir, "head/go.mod", "module app\nrequire go.temporal.io/sdk v1.0.0\nrequire google.golang.org/grpc v1.0.0 // indirect")
	put(t, dir, "head/README.md", "docs")
	put(t, dir, "head/background.go", "package p\nfunc f(){go work()}")
	for file, want := range map[string]string{"README.md": "adjudicator", "background.go": "adjudicator go_concurrency go"} {
		c, err := Build(dir, []string{file}, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(names(r.Select("adjudicator", c.Signals)), " "); got != want {
			t.Fatal(got)
		}
		if strings.Contains(c.Prompt("adjudicator"), "checks[].refs") {
			t.Fatal("review rubric leaked to judge")
		}
	}
}

func TestExternalTopics(t *testing.T) {
	dir := t.TempDir()
	topic := contract.SkillTopic{Roles: []string{"author"}, Keywords: []string{"cloud quota"}}
	topics := map[string]contract.SkillTopic{"quota": topic}
	put(t, dir, "quota/SKILL.md", "Check tenant limits.")
	put(t, dir, "ignored/SKILL.md", "Unconfigured guidance.")
	r, err := LoadTopics(dir, topics)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "quota/SKILL.md", "Replaced.")
	var frozen Registry
	if err = json.Unmarshal(data, &frozen); err != nil {
		t.Fatal(err)
	}
	s := Signals{Task: "Cloud-quota", Topics: topics}
	if frozen["ignored"] != "" || !strings.Contains(frozen.Prompt(frozen.Select("author", s)), "Check tenant limits.") || slices.Contains(names(frozen.Select("planner", s)), "quota") {
		t.Fatal("invalid frozen selection")
	}
	s.Task = "cloud quotas"
	if slices.Contains(names(frozen.Select("author", s)), "quota") {
		t.Fatal("partial phrase matched")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]contract.SkillTopic{
		"../escape": topic, "escape": topic, "go": topic, "missing": topic,
		"invalid": {Roles: []string{"new_role"}, Keywords: []string{"test"}},
		"empty":   {Roles: []string{"author"}, Keywords: []string{"!"}},
	} {
		if _, err = LoadTopics(dir, map[string]contract.SkillTopic{name: bad}); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
