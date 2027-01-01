package run

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"reviewloop/internal/contract"
)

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
	p.Ready = false
	ready, err := e.Publication.Observe(ctx, r, false)
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p.StaleReason = "Не удалось подтвердить готовность GitLab. " + err.Error()
	case !ready:
		p.StaleReason = "GitLab пока не подтверждает готовность MR."
	case !e.ChecksCurrent(r):
		p.StaleReason = "Окружение изменилось. Для подтверждения готовности повторите проверки и ревью."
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
	verify := r.Phase == "verify_delivery"
	if verify {
		if err := checkSources(poll, r); err != nil {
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
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if poll.Err() != nil {
		return timeout
	}
	delay := 5 * time.Second
	if err != nil {
		var failure *contract.Error
		if errors.As(err, &failure) && failure.Code == "ci_failed" {
			return e.update(ctx, r, func(cur *contract.Run) error {
				signature := contract.Digest([]string{r.CandidateSHA, failure.Message})
				if cur.LastCIFailure == signature {
					return contract.Fail("ci_repeated", "Same CI failure on unchanged SHA")
				}
				if max := cur.Profile.Limits.CIRepairs; max > 0 && cur.CIRepairs >= max {
					return contract.Fail("ci_repair_limit", "CI repair budget reached")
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
		if failure == nil || failure.Code != "ci_transient" {
			return err
		}
		delay = backoff/2 + rand.N(backoff/2)
		backoff = min(30*time.Second, backoff*2)
	} else {
		backoff = time.Second
	}
	if ready {
		if verify {
			return e.finishDelivery(ctx, r, "delivered")
		}
		return e.phase(ctx, r, "verify_delivery")
	}
	return e.update(ctx, r, func(cur *contract.Run) error {
		cur.NextPoll = min(r.CIDeadline, time.Now().Add(delay).UnixMilli())
		cur.Backoff = int(backoff / time.Second)
		cur.Status = "queued"
		if verify && err == nil {
			cur.Phase = "await_ci"
		}
		return nil
	})
}
