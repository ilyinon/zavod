package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

type Connection struct {
	ChatGPTOnly    bool   `json:"chatgpt_only,omitempty"`
	Provider       string `json:"provider"`
	Binary         string `json:"binary,omitempty"`
	MaxConcurrency int    `json:"max_concurrency"`
	BaseURL        string `json:"base_url,omitempty"`
	API            string `json:"api,omitempty"`
	OutputFormat   string `json:"output_format,omitempty"`
	AuthEnv        string `json:"auth_env,omitempty"`
}
type Pricing struct {
	Input  *float64 `json:"input"`
	Cached *float64 `json:"cached_input,omitempty"`
	Output *float64 `json:"output"`
}
type Model struct {
	Pricing         *Pricing `json:"usd_per_million,omitempty"`
	Connection      string   `json:"connection"`
	Model           string   `json:"model"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
}
type TestName struct {
	Package string `json:"package"`
	Test    string `json:"test"`
}

func (c Command) GoTest() bool {
	return len(c.Argv) >= 2 && (c.Argv[0] == "go" || strings.HasSuffix(c.Argv[0], "/go")) && c.Argv[1] == "test"
}

type Command struct {
	When          string     `json:"when,omitempty"`
	RequiredTests []TestName `json:"required_tests,omitempty"`
	Kind          string     `json:"kind,omitempty"`
	ID            string     `json:"id"`
	Argv          []string   `json:"argv"`
	SkipPatterns  []string   `json:"skip_patterns,omitempty"`
}

// SkillTopic opts a named, operator-provided SKILL.md into selected roles.
type SkillTopic struct {
	Roles    []string `json:"roles"`
	Keywords []string `json:"keywords"`
}

type Profile struct {
	Fallbacks         map[string]Model      `json:"fallback_models,omitempty"`
	RegressionPackage string                `json:"regression_package,omitempty"`
	RefreshSources    bool                  `json:"refresh_sources,omitempty"`
	Adaptive          bool                  `json:"adaptive_go,omitempty"`
	Sources           *Sources              `json:"sources,omitempty"`
	Criteria          []Criterion           `json:"criteria,omitempty"`
	Route             string                `json:"review_route,omitempty"`
	LowRisk           bool                  `json:"low_risk,omitempty"`
	MatchMemory       bool                  `json:"matched_memory_only,omitempty"`
	SkillTopics       map[string]SkillTopic `json:"skill_topics,omitempty"`
	SkillsDir         string                `json:"skills_dir,omitempty"`
	RegressionImage   string                `json:"regression_image,omitempty"`
	DisableMemory     bool                  `json:"disable_memory,omitempty"`
	SchemaVersion     int                   `json:"schema_version"`
	Connections       map[string]Connection `json:"connections"`
	Models            map[string]Model      `json:"models"`
	Execution         struct {
		Image     string            `json:"image,omitempty"`
		Mode      string            `json:"mode"`
		Env       map[string]string `json:"env"`
		SecretEnv map[string]string `json:"secret_env"`
	} `json:"execution"`
	Checks struct {
		Setup    []Command `json:"setup"`
		Before   []Command `json:"before"`
		Required []Command `json:"required"`
		After    []Command `json:"after"`
	} `json:"checks"`
	Limits struct {
		ActiveSeconds int     `json:"active_seconds,omitempty"`
		InfraRetries  int     `json:"infra_retries,omitempty"`
		WallSeconds   int     `json:"wall_seconds,omitempty"`
		CostUSD       float64 `json:"estimated_usd,omitempty"`
		CIRepairs     int     `json:"ci_repairs,omitempty"`
		PlanRounds    int     `json:"plan_rounds"`
		CodeRounds    int     `json:"code_rounds"`
		CheckCycles   int     `json:"check_cycles"`
		Attempts      int     `json:"provider_attempts_per_job"`
		Turns         int     `json:"api_turns_per_attempt"`
		Tools         int     `json:"tool_calls_per_attempt"`
	} `json:"limits"`
	Timeouts struct {
		Model int `json:"model_seconds"`
		Check int `json:"check_seconds"`
		Tool  int `json:"tool_seconds"`
		CI    int `json:"ci_wait_seconds"`
	} `json:"timeouts"`
	HumanValidatePlan bool `json:"human_validate_plan"`
	CommitPolicy      struct {
		RequireKey        bool     `json:"require_key"`
		SubjectPattern    string   `json:"subject_pattern,omitempty"`
		ForbiddenPatterns []string `json:"forbidden_patterns,omitempty"`
	} `json:"commit_policy"`
	ContextFiles []string `json:"context_files"`
	GitHub       *GitHub  `json:"github,omitempty"`
	GitLab       *GitLab  `json:"gitlab,omitempty"`
}
type JobScope struct {
	ProjectID  int      `json:"project_id"`
	BridgePath []string `json:"bridge_path"`
	Name       string   `json:"name,omitempty"`
}
type FeedbackPolicy struct {
	Mode       string `json:"mode"`
	Debounce   int    `json:"debounce_seconds,omitempty"`
	MaxRepairs int    `json:"max_repair_rounds,omitempty"`
}
type GitHub struct {
	WorkflowIDs  map[string]int `json:"workflow_ids,omitempty"`
	Repository   string         `json:"repository"`
	AuthEnv      string         `json:"auth_env"`
	TargetBranch string         `json:"target_branch"`
	RequiredJobs []string       `json:"required_jobs,omitempty"`
	SkipCI       bool           `json:"skip_ci,omitempty"`
	ReviewerIDs  []int          `json:"reviewer_ids,omitempty"`
	Feedback     FeedbackPolicy `json:"feedback,omitempty"`
	WatchSeconds int            `json:"watch_seconds,omitempty"`
}

// Forge returns the shared publication policy without changing the persisted profile.
func (p Profile) Forge() *GitLab {
	if h := p.GitHub; h != nil {
		return &GitLab{GitHub: h, BaseURL: "https://github.com", AuthEnv: h.AuthEnv, TargetBranch: h.TargetBranch, RequiredJobs: h.RequiredJobs, SkipCI: h.SkipCI, ReviewerIDs: h.ReviewerIDs, Feedback: h.Feedback, WatchSeconds: h.WatchSeconds, PipelineKind: "branch", TargetPolicy: "require_same_target"}
	}
	return p.GitLab
}

type GitLab struct {
	GitHub       *GitHub             `json:"-"`
	SkipCI       bool                `json:"skip_ci,omitempty"`
	Feedback     FeedbackPolicy      `json:"feedback,omitempty"`
	WatchSeconds int                 `json:"watch_seconds,omitempty"`
	SyncTarget   bool                `json:"sync_target,omitempty"`
	ReviewerIDs  []int               `json:"reviewer_ids,omitempty"`
	JobScopes    map[string]JobScope `json:"job_scopes,omitempty"`
	BaseURL      string              `json:"base_url"`
	ProjectID    int                 `json:"project_id"`
	AuthEnv      string              `json:"auth_env"`
	TargetBranch string              `json:"target_branch"`
	RequiredJobs []string            `json:"required_jobs"`
	PipelineKind string              `json:"pipeline_kind"`
	TargetPolicy string              `json:"target_policy"`
}

func Decode(data []byte, target any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return Fail("invalid_input", err.Error())
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return Fail("invalid_input", "ожидался один JSON-объект")
	}
	return nil
}
func URL(value string) error {
	u, err := url.Parse(value)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("неверный HTTP(S) URL без credentials: %q", value)
	}
	return nil
}
func (p Profile) Validate(publish bool) error {
	if err := p.validateAutonomy(); err != nil {
		return err
	}
	if p.SchemaVersion != 1 || p.Execution.Mode != "host" && p.Execution.Mode != "docker" {
		return fmt.Errorf("требуются schema_version=1 и execution.mode=host или docker")
	}
	if p.RegressionImage != "" && !regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}$`).MatchString(p.RegressionImage) {
		return fmt.Errorf("regression_image требует Docker image@sha256:<digest>")
	}
	roles := Roles
	if _, ok := p.Models["test_generator"]; ok {
		roles = append(append([]string{}, Roles...), "test_generator")
	}
	for role, fallback := range p.Fallbacks {
		if _, ok := p.Models[role]; !ok {
			return fmt.Errorf("unknown fallback role %s", role)
		}
		q := p
		q.Models = maps.Clone(p.Models)
		q.Models[role] = fallback
		q.Fallbacks = nil
		if err := q.Validate(publish); err != nil {
			return fmt.Errorf("fallback %s: %w", role, err)
		}
	}
	for _, role := range roles {
		m, ok := p.Models[role]
		c, connected := p.Connections[m.Connection]
		if !ok || !connected || strings.TrimSpace(m.Model) == "" || strings.ContainsRune(m.Model, 0) || c.MaxConcurrency < 1 {
			return fmt.Errorf("неверная модель/connection роли %s", role)
		}
		if price := m.Pricing; price != nil && (price.Input == nil || price.Output == nil || *price.Input < 0 || *price.Output < 0 || price.Cached != nil && *price.Cached < 0) {
			return fmt.Errorf("неверные ставки usd_per_million для %s", role)
		}
		switch m.ReasoningEffort {
		case "", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		default:
			return fmt.Errorf("неверный reasoning_effort роли %s", role)
		}
	}
	for name, c := range p.Connections {
		if c.MaxConcurrency < 1 {
			return fmt.Errorf("connections.%s.max_concurrency должен быть положительным", name)
		}
		switch c.Provider {
		case "codex":
		case "openai":
			if err := URL(c.BaseURL); err != nil {
				return err
			}
			if c.API != "responses" && c.API != "chat_completions" {
				return fmt.Errorf("connections.%s.api должен быть responses или chat_completions", name)
			}
			if c.OutputFormat != "" && c.OutputFormat != "json_schema" && c.OutputFormat != "json_object" {
				return fmt.Errorf("неверный output_format подключения %s", name)
			}
		default:
			return fmt.Errorf("неподдерживаемый provider %q", c.Provider)
		}
	}
	if len(p.Checks.Required) == 0 {
		return fmt.Errorf("checks.required должен содержать команду")
	}
	for phase, list := range [][]Command{p.Checks.Setup, p.Checks.Before, p.Checks.Required, p.Checks.After} {
		seen := map[string]bool{}
		for _, command := range list {
			if command.ID == "" || seen[command.ID] || len(command.Argv) == 0 || command.Argv[0] == "" {
				return fmt.Errorf("неверный или повторный id/argv проверки %q", command.ID)
			}
			seen[command.ID] = true
			if command.When != "" {
				if !p.Adaptive || phase != 2 {
					return fmt.Errorf("when requires adaptive_go and checks.required")
				}
				switch command.When {
				case "format", "race", "lint", "dependencies", "workflow", "api", "migration", "fuzz":
				default:
					return fmt.Errorf("invalid check trigger: %s", command.When)
				}
				if command.When == "format" && (len(command.Argv) != 2 || command.Argv[0] != "gofmt" || command.Argv[1] != "-l") {
					return fmt.Errorf("format requires gofmt -l")
				}
			}
			if command.Kind != "" && command.Kind != "go_test_json" || (len(command.RequiredTests) > 0 || command.Kind != "") && (phase != 2 || !command.GoTest()) {
				return fmt.Errorf("go_test_json requires a direct required go test command")
			}
			for _, id := range command.RequiredTests {
				if id.Package == "" || id.Test == "" {
					return fmt.Errorf("missing required package/test")
				}
			}
			for _, arg := range command.Argv {
				if strings.ContainsRune(arg, 0) {
					return fmt.Errorf("NUL в argv")
				}
			}
			for _, pattern := range command.SkipPatterns {
				if _, err := regexp.Compile(pattern); err != nil {
					return err
				}
			}
		}
	}
	for _, n := range []int{p.Limits.PlanRounds, p.Limits.CodeRounds, p.Limits.CheckCycles, p.Limits.Attempts, p.Limits.Turns, p.Limits.Tools, p.Timeouts.Model, p.Timeouts.Check, p.Timeouts.Tool, p.Timeouts.CI} {
		if n < 1 {
			return fmt.Errorf("лимиты и таймауты должны быть положительными")
		}
	}
	if !slices.ContainsFunc(p.Checks.Required, func(c Command) bool { return c.When == "" }) {
		return fmt.Errorf("missing unconditional check")
	}
	for name, value := range p.Execution.Env {
		if strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return fmt.Errorf("неверная переменная %s", name)
		}
		upper := strings.ToUpper(name)
		if strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "PASSWORD") || strings.Contains(upper, "API_KEY") {
			return fmt.Errorf("%s должна задаваться через execution.secret_env", name)
		}
	}
	for name, ref := range p.Execution.SecretEnv {
		if name == "" || ref == "" || strings.ContainsAny(name+ref, "=\x00") {
			return fmt.Errorf("неверная ссылка secret_env")
		}
	}
	patterns := append([]string{p.CommitPolicy.SubjectPattern}, p.CommitPolicy.ForbiddenPatterns...)
	for _, pattern := range patterns {
		if _, err := regexp.Compile(pattern); err != nil {
			return err
		}
	}
	if p.GitHub != nil {
		if p.GitLab != nil || p.Sources != nil || !regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+$`).MatchString(p.GitHub.Repository) || strings.HasSuffix(p.GitHub.Repository, "/.") || strings.HasSuffix(p.GitHub.Repository, "/..") {
			return fmt.Errorf("github requires owner/repo and excludes gitlab and Jira")
		}
	}
	if g := p.Forge(); publish || g != nil {
		if g == nil || (g.GitHub == nil && g.ProjectID < 1) || g.AuthEnv == "" || strings.TrimSpace(g.TargetBranch) == "" || (len(g.RequiredJobs) == 0) != g.SkipCI || g.SkipCI && len(g.JobScopes) > 0 {
			return fmt.Errorf("publication requires a forge, target, credentials and either required_jobs or explicit skip_ci")
		}
		names := map[string]bool{}
		for _, name := range g.RequiredJobs {
			if strings.TrimSpace(name) == "" || names[name] {
				return fmt.Errorf("invalid required job")
			}
			names[name] = true
		}
		if g.GitHub != nil {
			for name, id := range g.GitHub.WorkflowIDs {
				if !names[name] || id < 1 {
					return fmt.Errorf("invalid workflow ID for job %q", name)
				}
			}
		}
		for name, scope := range g.JobScopes {
			if !names[name] || scope.ProjectID < 1 || scope.BridgePath == nil {
				return fmt.Errorf("invalid job scope %q", name)
			}
			for _, bridge := range scope.BridgePath {
				if strings.TrimSpace(bridge) == "" {
					return fmt.Errorf("empty bridge")
				}
			}
		}
		if err := URL(g.BaseURL); err != nil {
			return err
		}
		if !g.SkipCI && g.PipelineKind != "branch" && g.PipelineKind != "merged_result" {
			return fmt.Errorf("неверный pipeline_kind")
		}
		if g.TargetPolicy != "refresh_mergeability" && g.TargetPolicy != "require_same_target" {
			return fmt.Errorf("неверный target_policy")
		}
	}
	return nil
}
