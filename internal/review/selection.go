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
	MultipleSources, Criteria                     bool
	Recheck, Stalled                              bool
	Task, Plan, Feedback                          string
	Topics                                        map[string]contract.SkillTopic
	Paths, Imports                                []string
	GoModule, Concurrent, Fuzz                    bool
	Bugfix, CIFailure, MRFeedback, GitLab, GitHub bool
	ExtraContext, FailureHistory, Repair          bool
}

type Selection struct {
	Name   string `json:"name"`
	Layer  string `json:"layer"`
	Source string `json:"source"`
	Hash   string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

var defaults = map[string][]string{
	"planner":            {"requirements_analysis", "codebase_exploration", "architecture", "ponytail", "impact_analysis"},
	"author":             {"self_review", "testing", "ponytail", "impact_analysis"},
	"diagnostician":      {"root_cause_analysis"},
	"review_correctness": {"testing"},
	"review_consistency": {"architecture"},
	"review_minimalism":  {"architecture"},
	"test_generator":     {"testing"},
}

// Match whole terms or phrases. In particular, "helmets" is not a Helm chart.
var goMention = regexp.MustCompile(`(^|[^\pL\pN])(Go|[[:alnum:]_]+\.go)([^\pL\pN]|$)`)

var keywords = map[string][]string{
	"frontend":                 {"frontend", "фронтенд", "react", "vue", "typescript", "playwright"},
	"frontend_testing":         {"playwright", "vitest", "testing library", "e2e ui"},
	"go_dependencies":          {"go mod", "go sum", "go work", "go modules", "go dependencies", "go dependency", "go get", "go vendor", "зависимости go", "зависимостей go"},
	"flaky_tests":              {"flaky", "flakiness", "flaking", "intermittent test", "unstable test", "флаки", "плавающий тест", "нестабильные тесты", "нестабильный тест"},
	"temporal_replay":          {"workflow replay", "replay workflow", "temporal replay", "workflow history", "workflow histories", "nondeterminism", "реплей workflow", "история workflow"},
	"transactional_outbox":     {"outbox", "transactional outbox", "аутбокс", "транзакционный outbox"},
	"retry_policy":             {"retry", "retries", "backoff", "jitter", "retrypolicy", "ретрай", "ретраи", "повторные попытки", "повторных попыток"},
	"graceful_shutdown":        {"graceful shutdown", "shutdown", "sigterm", "drain workers", "завершение работы", "остановка воркера", "остановка сервиса"},
	"configuration_management": {"configuration", "config", "settings", "environment variables", "конфигурация", "конфигурации", "конфиг", "переменные окружения", "переменных окружения"},
	"go_fuzzing":               {"go fuzz", "fuzzing", "fuzz test", "fuzz target", "фаззинг", "фаззинга"},
	"architecture_audit":       {"architecture audit", "architectural audit", "architecture review", "technical debt", "аудит архитектуры", "ревью архитектуры", "архитектурный долг", "технический долг"},
	"go_error_handling":        {"errors is", "errors as", "error wrapping", "оборачивание ошибок"},
	"temporal_versioning":      {"worker versioning", "getversion", "workflow versioning"},
	"postgres_locking":         {"select for update", "advisory lock", "postgres locks", "skip locked"},
	"state_machine":            {"state machine", "переходы состояний"},
	"resource_lifecycle":       {"resource leak", "resource lifecycle", "утечка ресурсов"},
	"test_quality":             {"mutation testing", "test quality", "качество тестов"},
	"go":                       {"golang", "go mod", "go test", "go build", "go vet", "go version"},
	"temporal":                 {"temporal", "go temporal io", "temporalio"},
	"postgresql":               {"postgresql", "postgres", "pgx", "lib pq", "постгрес"},
	"grpc":                     {"grpc", "protobuf", "proto"},
	"kubernetes":               {"kubernetes", "k8s", "helm", "kubectl", "kustomize"},
	"gitlab_ci":                {"gitlab ci", "gitlab pipeline", "gitlab runner"},
	"go_concurrency":           {"goroutine", "goroutines", "mutex", "deadlock", "errgroup", "data race", "горутина", "горутины", "гонка данных"},
	"distributed_systems":      {"idempotency", "idempotent", "deduplication", "duplicate delivery", "at least once", "идемпотентность", "повторная доставка", "дедупликация"},
	"security":                 {"auth", "authn", "authz", "security", "authorization", "authentication", "rbac", "oauth", "permissions", "secrets", "авторизация", "авторизацию", "доступа", "секреты"},
	"database_migrations":      {"migration", "migrations", "migrate", "alter table", "backfill", "миграция", "миграции", "миграцию"},
	"observability":            {"observability", "telemetry", "metrics", "tracing", "opentelemetry", "prometheus", "метрики", "метрик", "логирование", "трассировка"},
	"api_design":               {"api", "openapi", "swagger", "rest", "endpoint", "pagination", "пагинация"},
	"performance":              {"performance", "latency", "benchmark", "pprof", "n 1 query", "производительность", "производительности", "оптимизация"},
	"refactoring":              {"refactor", "refactoring", "рефакторинг", "рефакторинга"},
	"integration_testing":      {"integration test", "integration tests", "testcontainers", "интеграционный тест", "интеграционные тесты"},
	"deployment_safety":        {"rollout", "rolling update", "canary", "deployment", "deploy", "деплой", "раскатка"},
}

var importTopics = map[string]string{
	"go.temporal.io/sdk/workflow": "temporal_replay",
	"os/signal":                   "graceful_shutdown",
	"github.com/spf13/viper":      "configuration_management",
	"github.com/cenkalti/backoff": "retry_policy",
	"go.temporal.io/sdk":          "temporal", "go.temporal.io/api": "temporal",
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

func containsAny(normalized string, phrases ...string) bool {
	for _, phrase := range phrases {
		if strings.Contains(normalized, " "+phrase+" ") {
			return true
		}
	}
	return false
}

func testPath(file string) bool {
	file = "/" + strings.ToLower(file)
	return strings.HasSuffix(file, "_test.go") || strings.Contains(file, "/tests/") || strings.Contains(file, "/testdata/") || strings.Contains(file, ".test.") || strings.Contains(file, ".spec.")
}

// Core and event procedures never compete with the five domain slots.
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
	task := terms(s.Task)
	ciTask := hits["gitlab_ci"].name != "" && containsAny(task, "failed", "failing", "broken", "repair", "fix", "упал", "упавший", "падает", "исправь", "почини")
	prose(s.Feedback, "feedback", 65)
	prose(s.Plan, "plan", 50)
	if s.GoModule && len(s.Paths) == 0 {
		add("go", "module", 10)
	}
	if s.Fuzz {
		add("go_fuzzing", "syntax", 95)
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
		switch base {
		case "go.mod", "go.sum", "go.work", "go.work.sum":
			add("go_dependencies", "path", 80)
		case ".env", ".env.example", "values.yaml", "values.yml":
			add("configuration_management", "path", 80)
		}
		switch {
		case strings.HasSuffix(base, ".go"), base == "go.mod", base == "go.work", base == "go.sum", base == "go.work.sum":
			add("go", "path", 80)
		case base == "package.json", strings.HasSuffix(base, ".tsx"), strings.HasSuffix(base, ".jsx"), strings.HasSuffix(base, ".vue"), strings.HasSuffix(base, ".css"), strings.HasSuffix(base, ".ts"):
			add("frontend", "path", 80)
			if role == "author" || role == "review_correctness" {
				add("frontend_testing", "path", 75)
			}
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
	if hits["temporal_replay"].name != "" {
		add("temporal", "temporal_replay", 65)
	}
	if hits["temporal"].name != "" && (role == "review_correctness" || role == "planner" || role == "author") {
		add("distributed_systems", "temporal", 45)
	}
	if hits["grpc"].name != "" && role == "review_compatibility" {
		add("api_design", "grpc", 65)
	}
	if role == "test_generator" {
		delete(hits, "integration_testing")
		delete(hits, "go_fuzzing")
	}
	var selected []Selection
	included := map[string]bool{}
	include := func(name, layer, source string) {
		if body := r[name]; body != "" && !included[name] {
			selected = append(selected, Selection{Name: name, Layer: layer, Source: source, Hash: contract.Hash([]byte(body)), Bytes: len(body)})
			included[name] = true
		}
	}
	include(role, "core", "role")
	for _, name := range defaults[role] {
		include(name, "core", "role")
	}
	event := func(name, source string) { include(name, "event", source) }
	if role == "planner" || role == "review_correctness" {
		if s.MultipleSources {
			event("requirements_synthesis", "sources")
			event("requirements_conflicts", "sources")
		}
		if s.Criteria {
			event("acceptance_mapping", "criteria")
		}
	}
	if s.Recheck && (role == "adjudicator" || role == "author" || role == "review_correctness") {
		event("fix_verification", "recheck")
	}
	if s.Stalled && (role == "author" || role == "diagnostician") {
		event("alternative_strategy", "stalled")
	}
	if s.ExtraContext {
		event("context_hygiene", "extra_context")
	}
	if role == "planner" || role == "author" {
		if s.Bugfix || s.Repair || containsAny(task, "bug", "bugfix", "regression", "баг", "багфикс", "исправь ошибку", "исправить ошибку", "регрессия", "исправление ошибки", "fix crash", "fix panic", "исправь падение", "исправить падение") {
			event("regression_first", "bugfix")
		}
	}
	if role == "author" {
		if s.MRFeedback {
			event("receiving_code_review", "mr_feedback")
			event("review_feedback_triage", "mr_feedback")
		}
		if s.GitLab {
			event("mr_description", "gitlab_project")
		}
	}
	if role == "author" || role == "diagnostician" {
		if s.CIFailure || ciTask {
			source := "task"
			if s.CIFailure {
				source = "ci_failure"
			}
			if s.GitHub {
				event("github_actions", source)
			} else {
				event("gitlab_ci", source)
				event("gitlab_ci_repair", source)
			}
		}
		if s.CIFailure || s.Repair || s.FailureHistory {
			event("failure_learning", "failure")
		}
	}
	if role == "review_correctness" && (slices.ContainsFunc(s.Paths, testPath) || containsAny(task, "test coverage", "review tests", "test integrity", "проверка тестов", "ревью тестов", "покрытие тестами")) {
		event("test_integrity", "test_review")
	}
	var ordered []match
	for _, m := range hits {
		if !included[m.name] {
			ordered = append(ordered, m)
		}
	}
	slices.SortFunc(ordered, func(a, b match) int {
		if a.rank != b.rank {
			return cmp.Compare(b.rank, a.rank)
		}
		return strings.Compare(a.name, b.name)
	})
	for _, m := range ordered[:min(5, len(ordered))] {
		include(m.name, "domain", m.source)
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
