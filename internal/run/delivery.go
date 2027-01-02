package run

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/publication"
)

func ciProblem(p *contract.Publication) (string, string) {
	if p == nil || (p.Status != "success" && p.Status != "manual") {
		return "", ""
	}
	var names []string
	for k := range p.Jobs {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		state := p.Jobs[k]
		if p.Status == "manual" && state != "manual" {
			continue
		}
		kind := map[string]string{"manual": "ci_manual_required", "missing": "ci_required_job_missing", "skipped": "ci_required_job_skipped"}[state]
		if kind != "" {
			return fmt.Sprintf("pipeline %d job %s is %s", p.PipelineID, k, state), kind
		}
	}
	return "", ""
}

// Reobserve state after a runner fault, never replay arbitrary pipeline jobs.
func (e *Engine) retryInfrastructure(ctx context.Context, r contract.Run) error {
	return e.update(ctx, r, func(cur *contract.Run) error {
		cur.InfraRetries++
		cur.NextPoll = time.Now().Add(time.Duration(1<<min(5, cur.InfraRetries)) * time.Second).UnixMilli()
		if cur.CIDeadline != 0 {
			cur.NextPoll = min(cur.CIDeadline, cur.NextPoll)
		}
		cur.Status = "queued"
		return nil
	})
}
func (e *Engine) ChecksCurrent(r contract.Run) bool {
	gate, ok := r.Gates["checks"]
	return ok && gate.SHA == r.CandidateSHA && gate.Target == contract.Digest([]string{r.CandidateSHA, e.environment(r)})
}

// Preserve the last delivered evidence. A readback never removes Draft,
// schedules repairs, or grants a fresh local gate.
func (e *Engine) refreshRemote(ctx context.Context, r contract.Run) error {
	if r.Publication == nil || r.Phase != "verify_delivery" {
		return contract.Fail("invalid_transition", "Отсутствует опубликованный MR")
	}
	p := r.Publication
	p.DeliveredAt = r.DeliveryTime()
	p.Ready = false
	ready, err := e.Publication.Observe(ctx, r, false)
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p.StaleReason = "Не удалось подтвердить готовность публикации. " + err.Error()
	case !ready:
		p.StaleReason = "Публикация пока не готова к слиянию."
	case !e.ChecksCurrent(r):
		p.StaleReason = "Окружение изменилось. Для подтверждения готовности повторите проверки и ревью."
	default:
		if err := e.readiness(ctx, r); err != nil {
			p.StaleReason = err.Error()
		}
	}
	p.Ready = ready && p.StaleReason == ""
	return e.update(ctx, r, func(cur *contract.Run) error {
		cur.RefreshOnly = false
		cur.Status = "delivered"
		cur.Publication = p
		return nil
	})
}

// A single persisted deadline covers both phases, including a controller
// restart and GitLab asynchronously recalculating mergeability after PUT.
func (e *Engine) waitCI(ctx context.Context, r contract.Run) error {
	if r.CIDeadline == 0 {
		r.CIDeadline = time.Now().Add(time.Duration(r.Profile.Timeouts.CI) * time.Second).UnixMilli()
		if err := e.update(ctx, r, func(cur *contract.Run) error { cur.CIDeadline = r.CIDeadline; return nil }); err != nil {
			return err
		}
	}
	poll, cancel := context.WithDeadline(ctx, time.UnixMilli(r.CIDeadline))
	defer cancel()
	timeout := contract.Fail("ci_timeout", "Истёк период ожидания CI. Resume продолжит наблюдение")
	verify := r.Phase == "verify_delivery" && r.Member == nil
	if verify {
		if changed, err := e.refreshInputs(poll, r); changed || err != nil {
			if ctx.Err() == nil && poll.Err() != nil {
				return timeout
			}
			return err
		}
		if err := e.localGates(ctx, r); err != nil {
			return err
		}
	}
	backoff := time.Duration(max(1, r.Backoff)) * time.Second
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if poll.Err() != nil {
		return timeout
	}
	ready, err := e.Publication.Observe(poll, r, verify)
	var late *publication.FeedbackChanged
	if errors.As(err, &late) {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if poll.Err() != nil {
		return timeout
	}
	delay := 5 * time.Second
	problem, reason := ciProblem(r.Publication)
	if !ready && err == nil && problem != "" && r.CIProblem == problem && r.CIObservations >= 2 {
		return contract.Fail(reason, problem)
	}
	if err != nil {
		var failure *contract.Error
		if errors.As(err, &failure) && failure.Code == "requirements_changed" {
			return e.handleChangedRequirements(poll, r, err)
		}
		if failure != nil && failure.Code == "ci_failed" {
			return e.update(ctx, r, func(cur *contract.Run) error {
				signature := contract.Digest([]string{r.CandidateSHA, failure.Message})
				if cur.LastCIFailure == signature {
					return contract.Fail("ci_repeated", "Same CI failure on unchanged SHA")
				}
				if max := limitValue(*cur, "ci_repairs", cur.Profile.Limits.CIRepairs); max > 0 && cur.CIRepairs >= max {
					return exhausted("ci_repairs", max, cur.CIRepairs)
				}
				cur.CIRepairs++
				cur.Backoff = 0
				cur.LastCIFailure = signature
				cur.CIDeadline = 0
				cur.CheckFailure = "CI " + failure.Message
				cur.FeedbackSource = "ci_failure"
				cur.Feedback = cur.CheckFailure
				cur.Phase = "checks"
				return nil
			})
		}
		if failure != nil && (failure.Code == "ci_infra_failure" || failure.Code == "ci_runner_unavailable") && r.InfraRetries < r.Profile.Limits.InfraRetries {
			return e.retryInfrastructure(ctx, r)
		}
		if failure == nil || failure.Code != "ci_transient" {
			return err
		}
		delay = backoff/2 + rand.N(backoff/2)
		backoff = min(30*time.Second, backoff*2)
	} else {
		backoff = time.Second
	}
	if ready {
		if r.Member != nil {
			return e.update(ctx, r, func(cur *contract.Run) error {
				cur.Phase = "verify_delivery"
				cur.Status = "workspace_ci"
				cur.CIDeadline = 0
				return nil
			})
		}
		if verify {
			err := e.finishDelivery(poll, r, "delivered")
			if errors.As(err, &late) {
				return err
			}
			if err != nil && ctx.Err() == nil && poll.Err() != nil {
				return timeout
			}
			return err
		}
		return e.phase(ctx, r, "verify_delivery")
	}
	return e.update(ctx, r, func(cur *contract.Run) error {
		if cur.CIProblem != problem {
			cur.CIProblem = problem
			cur.CIObservations = 0
		}
		if problem != "" && err == nil {
			cur.CIObservations++
		}
		cur.NextPoll = min(r.CIDeadline, time.Now().Add(delay).UnixMilli())
		cur.Backoff = int(backoff / time.Second)
		cur.Status = "queued"
		if verify && err == nil {
			cur.Phase = "await_ci"
		}
		return nil
	})
}

// An edited source can invalidate a delivery either before PUT or during
// final confirmation. Only the opted-in refresh path may replace inputs.
func (e *Engine) handleChangedRequirements(ctx context.Context, r contract.Run, cause error) error {
	var failure *contract.Error
	if !r.Profile.RefreshSources || !errors.As(cause, &failure) || failure.Code != "requirements_changed" {
		return cause
	}
	changed, err := e.refreshInputs(ctx, r)
	if err != nil || changed {
		return err
	}
	// The input reverted between reads. Restart this verification phase.
	return nil
}
