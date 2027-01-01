package run

import (
	"context"
	"fmt"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/review"
)

var highRisk = regexp.MustCompile(`(?i)(temporal|workflow|migration|migrat|postgres|auth|privilege|permission|security|secret|oauth|rbac|access|concurr|goroutine|deadlock|mutex|atomic|race|sync/|\bsync\b|\bapi\b|grpc|openapi|proto|public|deploy|payment|идемпотент|миграц|конкурент|параллел|горутин|гонк|доступ|прав[ао]|публичн|авторизац|безопасност|секрет|платеж)`)

func route(r contract.Run, info review.Context, plan bool) string {
	if !r.Profile.LowRisk || r.Profile.Route == "" || r.Profile.Route == "deep" || r.Route == "deep" || info.Partial || info.Signals.Concurrent || len(r.Notes) > 0 || r.CIRepairs > 0 {
		return "deep"
	}
	text := strings.Join([]string{r.Task, r.Plan, r.Feedback, strings.Join(info.Signals.Paths, " "), strings.Join(info.Signals.Imports, " ")}, " ")
	if highRisk.MatchString(text) || len(r.Documents) > 1 || len(r.Profile.ContextFiles) > 0 {
		return "deep"
	}
	if !plan {
		if len(info.Signals.Paths) == 0 || len(info.Signals.Paths) > 5 || len(info.Required) != len(info.Signals.Paths) {
			return "deep"
		}
		for _, file := range info.Signals.Paths {
			if strings.HasSuffix(file, ".md") || strings.HasSuffix(file, ".txt") || strings.HasSuffix(file, "_test.go") {
				continue
			}
			if r.Profile.Route != "standard" || !strings.HasSuffix(file, ".go") {
				return "deep"
			}
		}
		for _, decl := range info.Declarations {
			path, symbol, ok := strings.Cut(decl, " ")
			if !ok || !strings.Contains(path, "_test.go:") && len(symbol) > 0 && symbol[0] >= 'A' && symbol[0] <= 'Z' {
				return "deep"
			}
		}
	}
	return r.Profile.Route
}

func reviewers(route string, plan bool) []string {
	switch route {
	case "fast":
		if plan {
			return nil
		}
		return contract.Reviewers[:1]
	case "standard":
		if plan {
			return contract.Reviewers[:2]
		}
		return contract.Reviewers[:3]
	}
	return contract.Reviewers
}

func (e *Engine) limits(ctx context.Context, r contract.Run) error {
	if r.RefreshOnly {
		return nil
	}
	limits := r.Profile.Limits
	if limit := limitValue(r, "active_seconds", limits.ActiveSeconds); limit > 0 {
		active := int(r.Clock.At(time.Now().UnixMilli()).Active / 1000)
		if active >= limit {
			return exhausted("active_seconds", limit, active)
		}
	}
	if limits.WallSeconds > 0 {
		started, err := time.Parse(time.RFC3339Nano, r.CreatedAt)
		if err != nil {
			return err
		}
		if limit := limitValue(r, "wall_seconds", limits.WallSeconds); int(time.Since(started).Seconds()) >= limit {
			return exhausted("wall_seconds", limit, int(time.Since(started).Seconds()))
		}
	}
	if limits.CostUSD > 0 {
		m, err := e.Store.Metrics(ctx, r.ID)
		if err != nil {
			return err
		}
		if m.Total.Attempts > 0 && m.Total.Cost == nil {
			return contract.Fail("cost_unknown", "Cannot enforce budget without pricing and token usage")
		}
		initial := int(math.Ceil(limits.CostUSD * 100))
		extra := limitValue(r, "cost_cents", initial) - initial
		if m.Total.Cost != nil && *m.Total.Cost >= limits.CostUSD+float64(extra)/100 {
			return exhausted("cost_cents", limitValue(r, "cost_cents", int(math.Ceil(limits.CostUSD*100))), int(math.Ceil(*m.Total.Cost*100)))
		}
	}
	return nil
}

type limitStop struct {
	Key   string
	Value contract.Budget
}

func limitValue(r contract.Run, key string, initial int) int {
	return max(initial, r.Budgets[key].Limit)
}
func exhausted(key string, limit, used int) error {
	return &contract.Error{Code: "budget_exhausted", Message: "Limit reached: " + key, Details: limitStop{key, contract.Budget{Limit: limit, Consumed: used}}}
}
func eligibleFallback(err error) bool {
	msg := err.Error()
	for _, prefix := range []string{"model_unavailable:", "rate_limit:", "network:", "provider: HTTP 5"} {
		if strings.HasPrefix(msg, prefix) {
			return true
		}
	}
	return false
}

func dockerArgs(p contract.Profile, work, id string, argv []string) ([]string, error) {
	if strings.ContainsAny(work, ",\r\n") || len(p.Execution.SecretEnv) != 0 || p.Execution.Image == "" {
		return nil, fmt.Errorf("invalid Docker mount or profile")
	}
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 65534, 65534
	}
	args := []string{"docker", "run", "--rm", "--name", "zavod-" + id, "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=256", "--memory=2g", "--cpus=2", "--user", fmt.Sprintf("%d:%d", uid, gid), "--tmpfs", "/tmp:rw,exec,nosuid,nodev,size=1g", "--mount", "type=bind,src=" + work + ",dst=/work,readonly", "--workdir", "/work", "--env", "HOME=/tmp", "--env", "GOCACHE=/tmp/go-cache", "--env", "GOPROXY=off"}
	for _, k := range slices.Sorted(maps.Keys(p.Execution.Env)) {
		args = append(args, "--env", k+"="+p.Execution.Env[k])
	}
	args = append(args, "--entrypoint", argv[0], p.Execution.Image)
	return append(args, argv[1:]...), nil
}
