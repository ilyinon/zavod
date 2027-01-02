package integration

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func resumeGroup(t *testing.T, ctx context.Context, db *store.Store, b contract.Batch) {
	t.Helper()
	if _, err := db.ApplyBatch(ctx, b.ID, contract.Action{OperationID: contract.ID(), ExpectedRevision: b.Revision, Action: "resume"}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceClosedPeerRecovery(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 65*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	s, id := startGroup(t, ctx, feedbackGroup(t, servers))
	_, p := awaitGroup(t, ctx, s.Store, id, "delivered")
	servers[1].closed.Store(true)
	servers[0].comment.Store(true)
	groupAction(t, ctx, s, p[1], "feedback")
	for i := 0; i < 2; i++ {
		b, q := awaitGroup(t, ctx, s.Store, id, "attention_required")
		if !b.Paused || !strings.Contains(b.Workspace.Message, "api") || !q[0].Publication.ReadyPending || !servers[0].draft.Load() || q[1].CandidateSHA != p[1].CandidateSHA {
			t.Fatal("unsafe recovery", b.Workspace)
		}
		if i == 1 {
			servers[1].closed.Store(false)
		}
		resumeGroup(t, ctx, s.Store, b)
	}
	_, after := awaitGroup(t, ctx, s.Store, id, "delivered")
	if after[1].CandidateSHA == p[1].CandidateSHA || after[0].CandidateSHA != p[0].CandidateSHA || servers[1].restores.Load() == 0 {
		t.Fatal("did not restore Draft and process feedback")
	}
}

func TestWorkspaceReviewRecovery(t *testing.T) {
	for _, tag := range []string{"dirty_joint", "invalid_joint"} {
		t.Run(tag, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 55*time.Second)
			defer stop()
			in := newWorkspace(t)
			in.Checks.Review = nil
			in.Checks.ReviewByModel = true
			in.Task += " fixture_" + tag
			if tag == "invalid_joint" {
				p := profile(t)
				p.Limits.Attempts = 1
				in.Components[1].Profile = profileFile(t, p)
			}
			s, id := startGroup(t, ctx, in)
			b, peers := awaitGroup(t, ctx, s.Store, id, "attention_required")
			lead := peers[0]
			job := func() contract.Job {
				jobs, err := s.Store.Jobs(ctx, lead.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, j := range jobs {
					if j.Role == "workspace_reviewer" {
						return j
					}
				}
				t.Fatal("missing review")
				return contract.Job{}
			}
			first := job()
			if first.Status != "failed" || first.Reusable {
				t.Fatal("cached invalid review", first)
			}
			if tag == "invalid_joint" {
				if lead.Stop == nil || lead.Stop.JobID != first.ID || lead.Stop.Budget != "provider_attempts" || !slices.Contains(lead.AllowedActions, "extend") {
					t.Fatal(lead.Stop, lead.AllowedActions)
				}
				a := contract.Action{Action: "extend", ExpectedRevision: lead.Revision, OperationID: contract.ID()}
				a.Params.Budget = "provider_attempts"
				a.Params.JobID = first.ID
				a.Params.Add = 1
				a.Params.Reason = "retry corrected reviewer"
				if _, err := s.Action(ctx, lead.ID, a); err != nil {
					t.Fatal(err)
				}
			} else if !strings.Contains(b.Workspace.Message, "review changed api") {
				t.Fatal(b.Workspace.Message)
			}
			resumeGroup(t, ctx, s.Store, b)
			_, after := awaitGroup(t, ctx, s.Store, id, "verified_local")
			next := job()
			if next.ID != first.ID || next.Attempts != 2 || next.Status != "succeeded" || next.ArtifactID == first.ArtifactID || after[0].CandidateSHA != lead.CandidateSHA {
				t.Fatal("expected fresh review of unchanged candidate", next)
			}
		})
	}
}

func TestWorkspaceRevertedResolution(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 75*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	in := feedbackGroup(t, servers)
	in.Checks.Review = nil
	in.Checks.ReviewByModel = true
	in.Task += " fixture_recurrence"
	// Stop after a valid resolution, then return the original file in a new commit.
	in.Checks.Integration = []string{"sh", "-c", `test "$(wc -l < api/implemented.txt)" -eq 1`}
	s, id := startGroup(t, ctx, in)
	b, p := awaitGroup(t, ctx, s.Store, id, "attention_required")
	if !strings.Contains(b.Workspace.Message, "review blocked") {
		t.Fatal(b.Workspace.Message)
	}
	lead := p[0]
	for i, text := range []string{"fixture_postreview", "fixture_restore_original"} {
		a := contract.Action{Action: "answer", ExpectedRevision: p[0].Revision, OperationID: contract.ID()}
		a.Params.Text = text
		if _, err := s.Action(ctx, lead.ID, a); err != nil {
			t.Fatal(err)
		}
		resumeGroup(t, ctx, s.Store, b)
		b, p = awaitGroup(t, ctx, s.Store, id, "attention_required")
		want := []string{"integration failed", "review blocked"}[i]
		if !strings.Contains(b.Workspace.Message, want) {
			t.Fatal(b.Workspace.Message)
		}
	}
	diff, err := workspace.Git(ctx, s.Store.RunDir(lead.ID)+"/work", "diff", "--name-only", lead.CandidateSHA, p[0].CandidateSHA)
	if err != nil || diff != "" || lead.CandidateSHA == p[0].CandidateSHA || servers[0].pushes.Load()+servers[1].pushes.Load() != 0 {
		t.Fatal("expected identical trees and no push", diff, err)
	}
}
