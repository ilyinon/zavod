package integration

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func singleDelivery(t *testing.T, ctx context.Context, server *workspaceRemote, task string, publish bool) (*control.Service, string) {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := control.New(ctx, db)
	t.Cleanup(func() { s.Shutdown(); db.Close() })
	checkout := repo(t)
	t.Setenv("WS_TOKEN", "workspace-test-secret")
	p := profile(t)
	p.GitLab = &contract.GitLab{BaseURL: fixtureProject(t, checkout, server), ProjectID: 42, AuthEnv: "WS_TOKEN", TargetBranch: "main", PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}, ReviewerIDs: []int{17}}
	p.Checks.Required = []contract.Command{{ID: "exists", Argv: []string{"test", "-s", "implemented.txt"}}}
	rec, err := s.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: "REG", Base: "main", Repo: checkout, Task: task + " добавить implemented.txt со словом done", Profile: p, Publish: publish})
	if err != nil {
		t.Fatal(err)
	}
	return s, rec.RunID
}

func TestRevertedCodeBlocker(t *testing.T) {
	for _, tc := range []struct {
		name    string
		publish bool
	}{{"local_answer", false}, {"published_feedback", true}} {
		t.Run(tc.name, func(t *testing.T) {
			publish := tc.publish
			ctx, stop := context.WithTimeout(t.Context(), 60*time.Second)
			defer stop()
			var server workspaceRemote
			s, id := singleDelivery(t, ctx, &server, "fixture_major_once fixture_revert", publish)
			s.Engine.Execute(ctx, id)
			first, err := s.Store.Get(ctx, id)
			wantStatus, wantPushes := "verified_local", int32(0)
			if publish {
				wantStatus, wantPushes = "delivered", 1
			}
			if err != nil || first.Status != wantStatus {
				t.Fatal(first.Status, first.Stop, err)
			}
			var key, old string
			for k, v := range first.Ledger {
				if v.Status == "verified_fixed" {
					key, old = k, v.FirstTarget
				}
			}
			if old == "" {
				t.Fatal("no confirmed finding")
			}
			if publish {
				server.regress.Store(true)
				server.comment.Store(true)
				groupAction(t, ctx, s, first, "feedback")
			} else {
				a := contract.Action{OperationID: contract.ID(), Action: "answer", ExpectedRevision: first.Revision}
				a.Params.Text = "fixture_reintroduce_bad уточнение задачи, требование done остаётся"
				if _, err := s.Action(ctx, id, a); err != nil {
					t.Fatal(err)
				}
			}
			s.Engine.Execute(ctx, id)
			final, err := s.Store.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			same, err := workspace.SameTree(ctx, s.Store.RunDir(id)+"/work", old, final.CandidateSHA)
			if err != nil || !same || old == final.CandidateSHA || final.Status != "attention_required" || !final.Ledger[key].Pending() || final.Reopened != 1 || server.pushes.Load() != wantPushes || final.Publication != nil && final.Publication.Ready {
				t.Fatal("reverted defect accepted", err, final.Status, final.Stop, final.Reopened, server.pushes.Load())
			}
		})
	}
}

func TestDeliveryFeedbackBarrier(t *testing.T) {
	for _, after := range []bool{false, true} {
		name := "during_ci"
		if after {
			name = "after_ready"
		}
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 50*time.Second)
			defer stop()
			var server workspaceRemote
			server.duringCI.Store(!after)
			server.afterReady.Store(after)
			s, id := singleDelivery(t, ctx, &server, "", true)
			s.Engine.Execute(ctx, id)
			r, err := s.Store.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Notes) != 1 || server.pushes.Load() != 1 || !server.draft.Load() || !r.Notes[0].Pending || r.Publication.Ready {
				t.Fatal("missed feedback", r.Status, r.Stop, r.Notes)
			}
			if !after && server.readyWrites.Load() != 0 {
				t.Fatal("premature Ready")
			}
			s.Engine.Execute(ctx, id)
			r, err = s.Store.Get(ctx, id)
			if err != nil || r.Status != "delivered" || r.Notes[0].Pending || server.pushes.Load() != 2 {
				t.Fatal("missing repair", r.Status, r.Stop, err)
			}
		})
	}
}

func TestWorkspaceFeedbackDuringPeerCI(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 80*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	s, id := startGroup(t, ctx, feedbackGroup(t, servers))
	_, p := awaitGroup(t, ctx, s.Store, id, "delivered")
	servers[1].duringCI.Store(true)
	servers[0].comment.Store(true)
	groupAction(t, ctx, s, p[1], "feedback")
	_, q := awaitGroup(t, ctx, s.Store, id, "delivered")
	if len(q[0].Notes) != 1 || q[0].Notes[0].Pending || q[0].CandidateSHA == p[0].CandidateSHA || len(q[1].Notes) != 1 {
		t.Fatal("delivered with unprocessed peer feedback")
	}
}

func TestGitLabShortPage(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	var server workspaceRemote
	server.shortPage.Store(true)
	s, id := singleDelivery(t, ctx, &server, "", true)
	s.Engine.Execute(ctx, id)
	r, err := s.Store.Get(ctx, id)
	if err != nil || r.Stop == nil || r.Stop.Category != "ci_ambiguous" || server.secondPage.Load() == 0 || !server.draft.Load() {
		t.Fatal("missed duplicate on short page", r.Status, r.Stop, err)
	}
}

func TestWorkspaceManifestIntegrity(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	in := feedbackGroup(t, servers)
	marker := t.TempDir() + "/ran"
	in.Checks.Contracts = []string{"sh", "-c", `echo '{"components":{}}' > workspace.json`}
	in.Checks.Integration = []string{"touch", marker}
	s, id := startGroup(t, ctx, in)
	waitWorkspaceCondition(t, ctx, func() bool {
		b, _, _ := s.Store.Workspace(ctx, id)
		return b.Paused || b.Workspace != nil && b.Workspace.Status == "delivered"
	})
	b, _, err := s.Store.Workspace(ctx, id)
	if _, stat := os.Stat(marker); err != nil || !b.Paused || !strings.Contains(b.Workspace.Message, "workspace.json") || !os.IsNotExist(stat) || servers[1].pushes.Load() != 0 {
		t.Fatal("changed manifest used", b.Workspace.Message, err, stat)
	}
}

func TestWorkspaceRecoveryConflict(t *testing.T) {
	for _, kind := range []string{"drift", "merged_target"} {
		t.Run(kind, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 65*time.Second)
			defer stop()
			servers := make([]workspaceRemote, 2)
			s, id := startGroup(t, ctx, feedbackGroup(t, servers))
			_, p := awaitGroup(t, ctx, s.Store, id, "delivered")
			s.Shutdown()
			svc := control.New(ctx, s.Store)
			servers[0].comment.Store(true)
			groupAction(t, ctx, svc, p[1], "feedback")
			servers[1].drift.Store(kind == "drift")
			servers[0].merged.Store(kind == "merged_target")
			done := make(chan struct{})
			go func() { defer close(done); svc.Loop() }()
			defer func() { svc.Shutdown(); <-done }()
			deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			b, q := awaitGroup(t, deadline, s.Store, id, "attention_required")
			if !b.Paused || b.Workspace.Message == "" || len(q[1].Notes) == 0 || !q[1].Notes[0].Pending || servers[0].writesAfterMerge.Load() != 0 {
				t.Fatal("lost recovery state", b.Workspace)
			}
			if kind == "merged_target" {
				a := contract.Action{OperationID: contract.ID(), ExpectedRevision: b.Revision, Action: "resume"}
				if _, err := s.Store.ApplyBatch(ctx, id, a); err == nil || !strings.Contains(err.Error(), "уже слит") {
					t.Fatal("resumed a merged repair target", err)
				}
				groupAction(t, ctx, svc, q[1], "cancel")
				return
			}
			if servers[1].restores.Load() != 0 || !q[0].Publication.ReadyPending {
				t.Fatal("unsafe recovery of changed MR")
			}
			servers[1].drift.Store(false)
			resumeGroup(t, ctx, s.Store, b)
			_, after := awaitGroup(t, ctx, s.Store, id, "delivered")
			if after[1].CandidateSHA == p[1].CandidateSHA {
				t.Fatal("missed repair after recovery")
			}
		})
	}
}
