package review

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"reviewloop/internal/contract"
)

// Signals keeps direct evidence separate from task prose and project hints.
type Signals struct {
	Task, Plan                      string
	Topics                          map[string]contract.SkillTopic
	Paths, Imports                  []string
	GoModule, Concurrent, CIFailure bool
}

type Selection struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Hash   string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

var defaults = map[string][]string{
	"planner":            {"requirements_analysis", "codebase_exploration", "architecture"},
	"author":             {"self_review", "testing"},
	"diagnostician":      {"root_cause_analysis"},
	"review_correctness": {"testing"},
	"review_consistency": {"architecture"},
	"review_minimalism":  {"architecture"},
	"test_generator":     {"testing"},
}

// Match whole terms or phrases. In particular, "helmets" is not a Helm chart.
var goMention = regexp.MustCompile(`(^|[^\pL\pN])(Go|[[:alnum:]_]+\.go)([^\pL\pN]|$)`)

var keywords = map[string][]string{
	"go":                  {"golang", "go mod", "go test", "go build", "go vet", "go version"},
	"temporal":            {"temporal", "go temporal io", "temporalio"},
	"postgresql":          {"postgresql", "postgres", "pgx", "lib pq", "постгрес"},
	"grpc":                {"grpc", "protobuf", "proto"},
	"kubernetes":          {"kubernetes", "k8s", "helm", "kubectl", "kustomize"},
	"gitlab_ci":           {"gitlab ci", "gitlab pipeline", "gitlab runner"},
	"go_concurrency":      {"goroutine", "goroutines", "mutex", "deadlock", "errgroup", "data race", "горутина", "горутины", "гонка данных"},
	"distributed_systems": {"idempotency", "idempotent", "deduplication", "duplicate delivery", "at least once", "идемпотентность", "повторная доставка", "дедупликация"},
	"security":            {"auth", "authn", "authz", "security", "authorization", "authentication", "rbac", "oauth", "permissions", "secrets", "авторизация", "авторизацию", "доступа", "секреты"},
	"database_migrations": {"migration", "migrations", "migrate", "alter table", "backfill", "миграция", "миграции", "миграцию"},
	"observability":       {"observability", "telemetry", "metrics", "tracing", "opentelemetry", "prometheus", "метрики", "метрик", "логирование", "трассировка"},
	"api_design":          {"api", "openapi", "swagger", "rest", "endpoint", "pagination", "пагинация"},
	"performance":         {"performance", "latency", "benchmark", "pprof", "n 1 query", "производительность", "производительности", "оптимизация"},
	"refactoring":         {"refactor", "refactoring", "рефакторинг", "рефакторинга"},
	"integration_testing": {"integration test", "integration tests", "testcontainers", "интеграционный тест", "интеграционные тесты"},
	"deployment_safety":   {"rollout", "rolling update", "canary", "deployment", "deploy", "деплой", "раскатка"},
}

var importTopics = map[string]string{
	"go.temporal.io/sdk": "temporal", "go.temporal.io/api": "temporal",
	"github.com/jackc/pgx": "postgresql", "github.com/lib/pq": "postgresql",
	"google.golang.org/grpc": "grpc", "google.golang.org/protobuf": "grpc",
	"k8s.io": "kubernetes", "helm.sh": "kubernetes",
	"sync": "go_concurrency", "golang.org/x/sync": "go_concurrency",
	"go.opentelemetry.io": "observability", "github.com/prometheus": "observability",
	"github.com/testcontainers": "integration_testing",
}

func terms(s string) string {
	return " " + strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ") + " "
}

// Select returns the role, its core procedures and at most five relevant topics.
// Ties use the skill name so map iteration cannot change the prompt.
func (r Registry) Select(role string, s Signals) []Selection {
	type match struct {
		name, source string
		rank         int
	}
	hits := map[string]match{}
	add := func(name, source string, rank int) {
		if r[name] != "" && rank > hits[name].rank {
			hits[name] = match{name, source, rank}
		}
	}
	prose := func(text, source string, rank int) {
		normalized := terms(text)
		for name, phrases := range keywords {
			for _, phrase := range phrases {
				if strings.Contains(normalized, " "+phrase+" ") {
					add(name, source, rank)
					break
				}
			}
		}
		for name, topic := range s.Topics {
			if !slices.Contains(topic.Roles, role) {
				continue
			}
			for _, phrase := range topic.Keywords {
				if strings.Contains(normalized, terms(phrase)) {
					add(name, source, rank)
					break
				}
			}
		}
		if source != "path" && goMention.MatchString(text) {
			add("go", source, rank)
		}
	}
	prose(s.Task, "task", 70)
	if (role == "author" || role == "diagnostician") && hits["gitlab_ci"].name != "" {
		task := terms(s.Task)
		for _, word := range []string{"failed", "failing", "broken", "repair", "fix", "упал", "упавший", "падает", "исправь", "почини"} {
			if strings.Contains(task, " "+word+" ") {
				add("gitlab_ci_repair", "task", 70)
				break
			}
		}
	}
	prose(s.Plan, "plan", 50)
	if s.GoModule && len(s.Paths) == 0 {
		add("go", "module", 10)
	}
	if s.Concurrent {
		add("go_concurrency", "syntax", 95)
	}
	for _, imp := range s.Imports {
		for prefix, name := range importTopics {
			if imp == prefix || strings.HasPrefix(imp, prefix+"/") {
				add(name, "import", 90)
			}
		}
	}
	for _, file := range s.Paths {
		file = strings.ToLower(file)
		base := path.Base(file)
		switch {
		case strings.HasSuffix(base, ".go"), base == "go.mod", base == "go.work", base == "go.sum":
			add("go", "path", 80)
		case strings.HasSuffix(base, ".proto"):
			add("grpc", "path", 80)
		case strings.HasSuffix(base, ".yaml"), strings.HasSuffix(base, ".yml"):
			p := "/" + file
			if strings.Contains(p, "/.gitlab/ci/") || strings.HasPrefix(base, ".gitlab-ci.") {
				add("gitlab_ci", "path", 80)
			}
			if strings.Contains(p, "/charts/") || strings.Contains(p, "/chart/") || base == "chart.yaml" || base == "chart.yml" || strings.HasPrefix(base, "deployment.") || strings.HasPrefix(base, "kustomization.") {
				add("kubernetes", "path", 80)
			}
		}
		if !strings.HasSuffix(base, ".md") {
			prose(file, "path", 60)
		}
	}
	if s.CIFailure && (role == "diagnostician" || role == "author") {
		add("gitlab_ci", "ci_failure", 100)
		add("gitlab_ci_repair", "ci_failure", 100)
	}
	if hits["temporal"].name != "" && (role == "review_correctness" || role == "planner" || role == "author") {
		add("distributed_systems", "temporal", 45)
	}
	if hits["grpc"].name != "" && role == "review_compatibility" {
		add("api_design", "grpc", 65)
	}
	if role == "test_generator" {
		delete(hits, "integration_testing")
	}
	var ordered []match
	for _, m := range hits {
		ordered = append(ordered, m)
	}
	slices.SortFunc(ordered, func(a, b match) int {
		if a.rank != b.rank {
			return cmp.Compare(b.rank, a.rank)
		}
		return strings.Compare(a.name, b.name)
	})
	var selected []Selection
	include := func(name, source string) {
		if body := r[name]; body != "" {
			selected = append(selected, Selection{name, source, contract.Hash([]byte(body)), len(body)})
		}
	}
	include(role, "role")
	for _, name := range defaults[role] {
		include(name, "role")
	}
	for _, m := range ordered[:min(5, len(ordered))] {
		include(m.name, m.source)
	}
	return selected
}

func (r Registry) Prompt(selected []Selection) string {
	var b strings.Builder
	for _, skill := range selected {
		b.WriteString(r[skill.Name])
		b.WriteString("\n")
	}
	return b.String()
}
