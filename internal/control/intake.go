package control

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/source"
	"reviewloop/internal/store"
)

type Intake struct {
	Poll        int             `json:"poll_seconds"`
	MaxActive   int             `json:"max_active_runs"`
	MaxQueued   int             `json:"max_queued_runs"`
	Daily       int             `json:"max_daily_runs"`
	AutoPublish bool            `json:"auto_publish"`
	Projects    []IntakeProject `json:"projects"`
}
type IntakeProject struct {
	JQL     string           `json:"jql"`
	Repo    string           `json:"repo"`
	Base    string           `json:"base"`
	File    string           `json:"profile"`
	Requeue map[string]int   `json:"requeue,omitempty"`
	Profile contract.Profile `json:"-"`
}

func (i *Intake) Validate() error {
	if i.Poll < 15 || i.Poll > 86400 || i.MaxActive < 1 || i.MaxActive > 100 || i.MaxQueued < 1 || i.MaxQueued > 1000 || i.Daily < 1 || i.Daily > 10000 || len(i.Projects) < 1 || len(i.Projects) > 64 {
		return fmt.Errorf("invalid scheduler limits")
	}
	for _, p := range i.Projects {
		if strings.TrimSpace(p.JQL) == "" || len(p.JQL) > 8192 || !filepath.IsAbs(p.Repo) || p.Base == "" || p.Profile.Sources == nil {
			return fmt.Errorf("scheduler requires JQL, absolute repo, base and Jira profile")
		}
		if err := p.Profile.Validate(i.AutoPublish); err != nil {
			return err
		}
		for _, v := range p.Requeue {
			if v < 1 {
				return fmt.Errorf("requeue generation must be positive")
			}
		}
	}
	return nil
}
func (s *Service) paused() bool {
	_, err := os.Stat(filepath.Join(s.Store.Dir, "intake.pause"))
	return !os.IsNotExist(err)
}
func (s *Service) pollIntake() {
	delay := time.Duration(s.Intake.Poll) * time.Second
	wait := delay
	for s.ctx.Err() == nil {
		var pollErr error
		if !s.paused() {
			for _, p := range s.Intake.Projects {
				ctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
				err := s.scan(ctx, p)
				cancel()
				if errors.Is(err, store.ErrCapacity) {
					break
				}
				if err != nil {
					log.Printf("JQL scan failed (%T)", err)
					pollErr = err
					var throttled *source.Throttled
					if errors.As(err, &throttled) {
						break
					}
				}
			}
		}
		if pollErr == nil {
			wait = delay
		} else {
			wait = min(max(delay, 30*time.Minute), wait*2)
			var limit *source.Throttled
			if errors.As(pollErr, &limit) {
				wait = max(wait, limit.Wait)
			}
		}
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
func (s *Service) scan(ctx context.Context, p IntakeProject) error {
	ep := p.Profile.Sources.Jira
	route := contract.Digest([]any{p.JQL, p.Repo, p.Base, p.Profile, s.Writers, s.Intake.AutoPublish})
	return (source.Client{Endpoint: ep}).Search(ctx, p.JQL, func(hit source.IssueHit) error {
		if s.paused() {
			return store.ErrCapacity
		}
		claim := store.Claim{Source: strings.TrimRight(ep.URL, "/"), Issue: hit.ID, Generation: p.Requeue[hit.Key], Queued: s.Intake.MaxQueued, Daily: s.Intake.Daily}
		if err := s.Store.CheckClaim(ctx, claim); err != nil {
			if errors.Is(err, store.ErrClaimed) {
				return nil
			}
			return err
		}
		deferred, err := s.Store.IntakeDeferred(ctx, route, hit.ID)
		if err != nil || deferred {
			return err
		}
		skip := func(reason string) error {
			log.Printf("Jira %s deferred for %ds (%s)", hit.Key, s.Intake.Poll, reason)
			return s.Store.DeferIntake(ctx, route, hit.ID, reason, s.Intake.Poll)
		}
		docs, err := source.Load(ctx, *p.Profile.Sources, hit.Key)
		if err != nil {
			var throttle *source.Throttled
			if errors.As(err, &throttle) || ctx.Err() != nil {
				return err
			}
			var failure *contract.Error
			if errors.As(err, &failure) {
				return skip(failure.Code)
			}
			return skip("context_import")
		}
		if len(docs) == 0 || docs[0].ID != hit.ID {
			return skip("identity_changed")
		}
		in := contract.CreateRun{OperationID: contract.ID(), Key: hit.Key, Repo: p.Repo, Base: p.Base, Task: docs[0].Body, TaskSource: docs[0].URL, Documents: docs, Profile: p.Profile, Publish: s.Intake.AutoPublish}
		r, artifacts, err := s.Prepare(ctx, in)
		if err != nil {
			if r.ID != "" {
				_ = os.RemoveAll(s.Store.RunDir(r.ID))
			}
			var invalid *contract.Error
			if ctx.Err() == nil && r.ID != "" && errors.As(err, &invalid) && invalid.Code == "invalid_input" {
				return skip(invalid.Code)
			}
			return err
		}
		var receipt contract.Receipt
		if s.paused() {
			err = store.ErrCapacity
		} else {
			receipt, err = s.Store.CreateWithClaim(ctx, r, in.OperationID, contract.Digest(in), artifacts, &claim)
		}
		if err != nil || receipt.RunID != r.ID {
			_ = os.RemoveAll(s.Store.RunDir(r.ID))
		}
		if err == nil || errors.Is(err, store.ErrClaimed) {
			return s.Store.ClearIntakeFailure(ctx, route, hit.ID)
		}
		return err
	})
}
