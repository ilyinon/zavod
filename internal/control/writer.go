package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/source"
	"reviewloop/internal/store"
)

func (s *Service) jiraWorker() {
	for s.ctx.Err() == nil {
		e, err := s.Store.NextJira(s.ctx)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) && s.ctx.Err() == nil {
				log.Printf("Jira outbox unavailable (%T)", err)
			}
			select {
			case <-s.ctx.Done():
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}
		ctx, cancel := context.WithTimeout(s.ctx, 75*time.Second)
		err = s.writeJira(ctx, e)
		cancel()
		if err != nil && s.ctx.Err() == nil {
			log.Printf("Jira outbox %d persistence error (%T)", e.ID, err)
		}
	}
}

func currentEffect(r contract.Run, e store.JiraEvent) bool {
	if r.Status == "cancelled" || !r.Publish {
		return false
	}
	switch e.Kind {
	case "progress":
		return r.Status != "already_fixed"
	case "clarify":
		return r.InputVersion == e.Ref && r.Status == "attention_required" && r.Stop != nil && r.Stop.Category == "clarification_required"
	case "link":
		return r.Publication != nil && strconv.Itoa(r.Publication.MRIID) == e.Ref
	case "review", "done":
		return r.Status == "delivered" && r.Publication != nil && r.CandidateSHA == e.Ref && r.Publication.CandidateSHA == e.Ref && r.Gates["publication"].SHA == e.Ref
	}
	return false
}

func (s *Service) writeJira(ctx context.Context, e store.JiraEvent) error {
	r, err := s.Store.Get(ctx, e.RunID)
	if err != nil {
		return err
	}
	finish := func(state, detail string, wait time.Duration) error {
		return s.Store.FinishJira(ctx, e, state, detail, wait)
	}
	transition := e.Kind == "review" || e.Kind == "done"
	inactive := func(run contract.Run) error {
		if run.Status == "cancelled" {
			return s.Store.CancelJiraLease(ctx, e)
		}
		// Refresh and revalidation temporarily withdraw the delivery gate.
		if transition && run.Publish && run.CandidateSHA == e.Ref &&
			run.Status != "cancelled" && run.Status != "failed" && run.Status != "already_fixed" {
			return finish("pending", "awaiting delivery verification", 30*time.Second)
		}
		return finish("skipped", "superseded", 0)
	}
	if newer, err := s.Store.JiraSuperseded(ctx, e); err != nil {
		return err
	} else if newer {
		return finish("skipped", store.ErrJiraSuperseded.Error(), 0)
	}
	if !currentEffect(r, e) {
		return inactive(r)
	}
	var w source.WriteRoute
	for _, v := range s.Writers {
		if contract.Digest(v) == r.JiraRoute && v.Matches(r) {
			w = v
			break
		}
	}
	if w.Project == "" {
		return finish("pending", "awaiting original route", time.Minute)
	}
	if !map[string]bool{"progress": w.Progress != nil, "review": w.Review != nil, "done": w.Done != nil, "link": w.Link, "clarify": w.Clarify}[e.Kind] {
		return finish("skipped", "disabled", 0)
	}
	retry := func(cause error) error {
		e.Attempts++
		var status source.HTTPError
		if errors.As(cause, &status) && status >= 400 && status < 500 && status != 408 {
			return finish("attention", fmt.Sprintf("Jira HTTP %d", status), 0)
		}
		if e.Attempts >= 8 {
			return finish("attention", "verify remote state before manual recovery", 0)
		}
		delay := time.Second << min(e.Attempts, 8)
		var throttle *source.Throttled
		if errors.As(cause, &throttle) {
			delay = max(delay, throttle.Wait)
		}
		return finish("pending", fmt.Sprintf("retry after %T", cause), delay)
	}
	merged := false
	if transition {
		mr, err := s.Engine.Publication.CheckMerge(ctx, r)
		if err != nil {
			return retry(err)
		}
		state := mr.State
		if state == "closed" {
			// A closed MR can reopen and merge between two controller reads.
			// Keep its verified SHA under observation without posting to Jira.
			return finish("pending", "closed without merge", 30*time.Minute)
		}
		if state != "merged" && state != "opened" {
			return retry(errors.New("unknown MR state"))
		}
		// A merged MR cannot pass an open-MR refresh. CheckMerge has
		// independently verified the delivery's MR identity and exact SHA.
		merged = state == "merged"
		if !merged && (!r.Publication.Ready || !mr.Reviewable()) {
			return inactive(r)
		}
		if e.Kind == "done" && !merged {
			return finish("pending", "awaiting merge", time.Minute)
		}
	}
	c := source.Client{Endpoint: w.Jira}
	m, err := c.Pending(ctx, r, w, e.Kind)
	if err != nil {
		return retry(err)
	}
	if m.Path == "" {
		return finish("confirmed", "read back", 0)
	}
	// POST may have succeeded just before a crash. Never replay comments or
	// workflow transitions blindly. Remote links have a stable globalId.
	if e.Posted && e.Kind != "link" {
		return retry(errors.New("awaiting write confirmation"))
	}
	// Jira transition discovery can take several requests. Recheck the
	// current MR immediately before committing a Review POST intent.
	if e.Kind == "review" && !merged {
		mr, readErr := s.Engine.Publication.CheckMerge(ctx, r)
		if readErr != nil {
			return retry(readErr)
		}
		if mr.State == "closed" {
			return finish("pending", "closed without merge", 30*time.Minute)
		}
		if mr.State != "merged" && !mr.Reviewable() {
			return inactive(r)
		}
	}
	if transition && r.Member != nil {
		b, peers, readErr := s.Store.Workspace(ctx, r.BatchID)
		if readErr != nil {
			return retry(readErr)
		}
		if b.Workspace.Status != "delivered" {
			return inactive(r)
		}
		for _, peer := range peers {
			if peer.Status != "delivered" || peer.Publication == nil || !peer.Publication.Ready || peer.Gates["publication"].SHA != peer.CandidateSHA {
				return inactive(r)
			}
			mr, err := s.Engine.Publication.CheckMerge(ctx, peer)
			if err != nil {
				return retry(err)
			}
			if mr.State != "merged" && (e.Kind == "done" || mr.State != "opened" || !mr.Reviewable()) {
				return finish("pending", "awaiting all workspace MRs", time.Minute)
			}
		}
	}
	fresh, err := s.Store.Get(ctx, e.RunID)
	if err != nil {
		return err
	}
	if !currentEffect(fresh, e) || (transition && !merged && !fresh.Publication.Ready) {
		return inactive(fresh)
	}
	if err = s.Store.PostingJira(ctx, e, true); err != nil {
		if errors.Is(err, store.ErrJiraSuperseded) {
			return finish("skipped", err.Error(), 0)
		}
		return err
	}
	if err = s.Store.Fault.Do("jira."+e.Kind, func() error { return c.Apply(ctx, m) }); err != nil {
		var throttle *source.Throttled
		if errors.As(err, &throttle) {
			if resetErr := s.Store.PostingJira(ctx, e, false); resetErr != nil {
				return resetErr
			}
		}
		return retry(err)
	}
	m, err = c.Pending(ctx, r, w, e.Kind)
	if err != nil {
		return retry(err)
	}
	if m.Path != "" {
		return retry(errors.New("awaiting readback"))
	}
	return finish("confirmed", "read back", 0)
}
