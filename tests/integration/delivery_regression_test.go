package integration

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/fault"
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
		name               string
		publish, unrelated bool
	}{{"local_answer", false, false}, {"published_feedback", true, false}, {"local_diff_proof", false, true}, {"published_diff_proof", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			publish := tc.publish
			ctx, stop := context.WithTimeout(t.Context(), 60*time.Second)
			defer stop()
			var server workspaceRemote
			task := "fixture_major_once fixture_revert"
			if tc.unrelated {
				task += " fixture_diff_proof"
			}
			s, id := singleDelivery(t, ctx, &server, task, publish)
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
			wantDiff := ""
			if tc.unrelated {
				refs := first.Ledger[key].Decision.Refs
				if len(refs) != 1 || refs[0].Path != "artifacts/diff.patch" {
					t.Fatal("expected diff-only proof", refs)
				}
				wantDiff = "notes.txt"
			}
			diff, err := workspace.Git(ctx, s.Store.RunDir(id)+"/work", "diff", "--name-only", old, final.CandidateSHA)
			if err != nil || diff != wantDiff || old == final.CandidateSHA || final.Status != "attention_required" || !final.Ledger[key].Pending() || final.Reopened != 1 || server.pushes.Load() != wantPushes || final.Publication != nil && final.Publication.Ready {
				t.Fatal("reverted defect accepted", err, final.Status, final.Stop, final.Reopened, server.pushes.Load())
			}
		})
	}
}

func TestDeliveryFeedbackBarrier(t *testing.T) {
	for _, name := range []string{"during_ci", "after_ready", "during_final_jobs"} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 50*time.Second)
			defer stop()
			var server workspaceRemote
			server.duringCI.Store(name == "during_ci")
			server.afterReady.Store(name == "after_ready")
			server.duringFinalJobs.Store(name == "during_final_jobs")
			s, id := singleDelivery(t, ctx, &server, "", true)
			s.Engine.Execute(ctx, id)
			r, err := s.Store.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Notes) != 1 || server.pushes.Load() != 1 || !server.draft.Load() || !r.Notes[0].Pending || r.Publication.Ready {
				t.Fatal("missed feedback", r.Status, r.Stop, r.Notes)
			}
			if name == "during_ci" && server.readyWrites.Load() != 0 {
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
	for _, mode := range []string{"next_page", "link_and_pages"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
			defer stop()
			var server workspaceRemote
			server.shortPage.Store(true)
			server.linkPage.Store(mode == "link_and_pages")
			s, id := singleDelivery(t, ctx, &server, "", true)
			s.Engine.Execute(ctx, id)
			r, err := s.Store.Get(ctx, id)
			if err != nil || r.Stop == nil || r.Stop.Category != "ci_ambiguous" || server.secondPage.Load() == 0 || !server.draft.Load() {
				t.Fatal("missed duplicate on short page", r.Status, r.Stop, err)
			}
		})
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

func TestFeedbackRestoresDraftBeforeRepair(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 60*time.Second)
	defer stop()
	var remote workspaceRemote
	s, id := singleDelivery(t, ctx, &remote, "fixture_major_once fixture_revert", true)
	s.Engine.Execute(ctx, id)
	r, err := s.Store.Get(ctx, id)
	if err != nil || r.Status != "delivered" || remote.draft.Load() {
		t.Fatal(r.Status, r.Stop, err)
	}
	remote.comment.Store(true)
	remote.regress.Store(true)
	groupAction(t, ctx, s, r, "feedback")
	if !remote.draft.Load() {
		t.Error("accepted repair while MR remained Ready")
	}
	s.Engine.Execute(ctx, id)
	q, err := s.Store.Get(ctx, id)
	if err != nil || q.Status != "attention_required" || len(q.Notes) != 1 || !q.Notes[0].Pending || q.Publication.Ready || !remote.draft.Load() || remote.pushes.Load() != 1 {
		t.Fatal("stopped repair left MR ready", q.Status, q.Stop, err)
	}
}

func TestWorkspaceCancelMergedFeedback(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 60*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	s, id := startGroup(t, ctx, feedbackGroup(t, servers))
	_, p := awaitGroup(t, ctx, s.Store, id, "delivered")
	s.Shutdown()
	svc := control.New(ctx, s.Store)
	defer svc.Shutdown()
	servers[0].comment.Store(true)
	groupAction(t, ctx, svc, p[1], "feedback")
	servers[0].merged.Store(true)
	_, q, err := s.Store.Workspace(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	a := contract.Action{Action: "cancel", OperationID: contract.ID(), ExpectedRevision: q[1].Revision}
	a.Params.Reason = "stop"
	first, err := svc.Action(ctx, q[1].ID, a)
	if err != nil {
		t.Fatal(err)
	}
	svc.Shutdown()
	recovered := control.New(ctx, s.Store)
	done := make(chan struct{})
	go func() { defer close(done); recovered.Loop() }()
	defer func() { recovered.Shutdown(); <-done }()
	waitWorkspaceCondition(t, ctx, func() bool {
		_, runs, err := s.Store.Workspace(ctx, id)
		return err == nil && !runs[0].Publication.ReadyPending
	})
	again, err := recovered.Action(ctx, q[1].ID, a)
	if err != nil || first.Revision != again.Revision || again.Run.CancelOperation != "" {
		t.Fatal("incomplete cancellation", err)
	}
	b, z, err := s.Store.Workspace(ctx, id)
	if err != nil || b.Workspace.Status != "cancelled" || z[1].Publication.ReadyPending || z[1].Publication.Ready || !z[1].Notes[0].Pending || servers[0].writesAfterMerge.Load() != 0 {
		t.Fatal("unsafe compensation", err)
	}
	resume := contract.Action{OperationID: contract.ID(), Action: "resume", ExpectedRevision: z[0].Revision}
	resume.Params.Reason = "continue"
	if _, err := recovered.Action(ctx, z[0].ID, resume); err == nil || !strings.Contains(err.Error(), "уже слит") {
		t.Fatal("must explain why repair cannot resume", err)
	}
}

func TestFeedbackDraftRetryAfterRestart(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	var remote workspaceRemote
	s, id := singleDelivery(t, ctx, &remote, "", true)
	s.Engine.Execute(ctx, id)
	first, err := s.Store.Get(ctx, id)
	if err != nil || first.Status != "delivered" {
		t.Fatal(first.Status, err)
	}
	remote.comment.Store(true)
	remote.denyDraft.Store(true)
	action := contract.Action{Action: "feedback", OperationID: contract.ID(), ExpectedRevision: first.Revision}
	if _, err := s.Action(ctx, id, action); err == nil {
		t.Fatal("unconfirmed Draft accepted")
	}
	pending, err := s.Store.Get(ctx, id)
	if err != nil || !pending.Publication.ReadyPending || pending.FeedbackOperation != action.OperationID || len(pending.Notes) != 1 || !pending.Notes[0].Pending {
		t.Fatal("missing durable feedback", err)
	}
	s.Shutdown()
	remote.denyDraft.Store(false)
	svc := control.New(ctx, s.Store)
	defer svc.Shutdown()
	rec, err := svc.Action(ctx, id, action)
	if err != nil || rec.Run.FeedbackOperation != "" || rec.Run.Publication.ReadyPending || !remote.draft.Load() || len(rec.Run.Notes) != 1 {
		t.Fatal("Draft retry", err)
	}
	again, err := svc.Action(ctx, id, action)
	if err != nil || again.Revision != rec.Revision || remote.restores.Load() != 2 {
		t.Fatal("non-idempotent feedback", err)
	}
}

func TestMergedSingleFeedbackCancellation(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	var remote workspaceRemote
	s, id := singleDelivery(t, ctx, &remote, "", true)
	s.Engine.Execute(ctx, id)
	r, err := s.Store.Get(ctx, id)
	if err != nil || r.Status != "delivered" {
		t.Fatal(r.Status, err)
	}
	remote.comment.Store(true)
	remote.denyDraft.Store(true)
	a := contract.Action{Action: "feedback", OperationID: contract.ID(), ExpectedRevision: r.Revision}
	if _, err = s.Action(ctx, id, a); err == nil {
		t.Fatal("accepted failed Draft")
	}
	remote.denyDraft.Store(false)
	remote.merged.Store(true)
	if _, err = s.Action(ctx, id, a); err == nil {
		t.Fatal("resumed against merged MR")
	}
	q, err := s.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	c := contract.Action{Action: "cancel", OperationID: contract.ID(), ExpectedRevision: q.Revision}
	c.Params.Reason = "MR merged"
	first, err := s.Action(ctx, id, c)
	if err != nil {
		t.Fatal(err)
	}
	s.Shutdown()
	svc := control.New(ctx, s.Store)
	defer svc.Shutdown()
	again, err := svc.Action(ctx, id, c)
	if err != nil || first.Revision != again.Revision || again.Run == nil {
		t.Fatal("cancel replay", err)
	}
	p := again.Run
	if p.Status != "cancelled" || p.Publication.ReadyPending || p.FeedbackOperation != "" || p.CancelOperation != "" || len(p.AllowedActions) > 0 || len(p.Notes) != 1 || !p.Notes[0].Pending || remote.writesAfterMerge.Load() != 0 || p.Stop == nil || p.Stop.Category != "merged_target" {
		t.Fatal("unsafe cancellation", p.Status, p.Stop, p.AllowedActions)
	}
}

func TestLateFeedbackSurvivesDraftFailure(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	var remote workspaceRemote
	remote.afterReady.Store(true)
	remote.denyDraft.Store(true)
	s, id := singleDelivery(t, ctx, &remote, "", true)
	s.Engine.Execute(ctx, id)
	q, err := s.Store.Get(ctx, id)
	if err != nil || q.Status != "attention_required" || !q.Publication.ReadyPending || len(q.Notes) != 1 || !q.Notes[0].Pending || q.Phase != "implement" || remote.pushes.Load() != 1 || remote.restores.Load() == 0 {
		t.Fatal("lost feedback", q.Status, q.Stop, q.Phase, q.Notes, err)
	}
	s.Shutdown()
	remote.comment.Store(false)
	remote.afterReady.Store(false)
	remote.denyDraft.Store(false)
	svc := control.New(ctx, s.Store)
	defer svc.Shutdown()
	if err := svc.Engine.Publication.ReconcileDraft(ctx, id); err != nil {
		t.Fatal(err)
	}
	p, err := svc.Store.Get(ctx, id)
	if err != nil || !remote.draft.Load() {
		t.Fatal("Draft not restored", err)
	}
	groupAction(t, ctx, svc, p, "resume")
	svc.Engine.Execute(ctx, id)
	p, err = svc.Store.Get(ctx, id)
	if err != nil || p.Status != "delivered" || len(p.Notes) != 1 || p.Notes[0].Pending || p.FeedbackRounds != 1 || remote.pushes.Load() != 2 || p.CandidateSHA == q.CandidateSHA {
		t.Fatal("missing repair", p.Status, p.Stop, p.Notes, err)
	}
}

func TestGitLabEmptyPromisedPage(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	var remote workspaceRemote
	remote.emptyNext.Store(true)
	s, id := singleDelivery(t, ctx, &remote, "", true)
	s.Engine.Execute(ctx, id)
	p, err := s.Store.Get(ctx, id)
	if err != nil || p.Status != "queued" || p.NextPoll == 0 || remote.secondPage.Load() == 0 || !remote.draft.Load() || remote.readyWrites.Load() != 0 {
		t.Fatal("expected transient retry", p.Status, p.Stop, err)
	}
	remote.emptyNext.Store(false)
	s.Engine.Execute(ctx, id)
	p, err = s.Store.Get(ctx, id)
	if err != nil || p.Status != "delivered" {
		t.Fatal("retry", p.Status, p.Stop, err)
	}
}

func TestWorkspaceLateFeedbackSurvivesDraftFailure(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 75*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	servers[1].afterReady.Store(true)
	servers[1].denyDraft.Store(true)
	s, id := startGroup(t, ctx, feedbackGroup(t, servers))
	_, runs := awaitGroup(t, ctx, s.Store, id, "attention_required")
	r := runs[0]
	if !r.Publication.ReadyPending || r.Status != "queued" || r.Phase != "implement" || len(r.Notes) != 1 || !r.Notes[0].Pending || servers[1].pushes.Load() != 1 || !servers[0].draft.Load() {
		t.Fatal("feedback or peer compensation lost", r.Status, r.Phase, r.Notes)
	}
	servers[1].comment.Store(false)
	servers[1].afterReady.Store(false)
	servers[1].denyDraft.Store(false)
	waitWorkspaceCondition(t, ctx, func() bool {
		_, peers, err := s.Store.Workspace(ctx, id)
		return err == nil && !peers[0].Publication.ReadyPending && servers[1].draft.Load()
	})
}

// API is confirmed first. Change its remote state while the frontend's
// verification is still in progress, without changing the local snapshot.
func TestWorkspaceFinalReadback(t *testing.T) {
	for _, tc := range []string{"target", "job"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
			defer cancel()
			servers := make([]workspaceRemote, 2)
			web, api := &servers[0], &servers[1]
			web.onFinalJobs = func() {
				if !api.finalJobs.Load() {
					return
				}
				if tc == "target" {
					api.changedTarget.Store(true)
				} else {
					api.retriedJob.Store(true)
				}
			}
			s, id := startGroup(t, ctx, feedbackGroup(t, servers))
			var b contract.Batch
			var runs []contract.Run
			waitWorkspaceCondition(t, ctx, func() bool {
				var err error
				b, runs, err = s.Store.Workspace(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return b.Paused || b.Workspace.Status == "delivered"
			})
			if !api.changedTarget.Load() && !api.retriedJob.Load() {
				t.Fatal("peer did not change during verification", b.Workspace.Message)
			}
			if b.Workspace.Status != "attention_required" || !b.Paused {
				t.Fatal("stale workspace", b.Workspace.Status)
			}
			for i, r := range runs {
				if !servers[i].draft.Load() || servers[i].restores.Load() == 0 || r.Status == "delivered" || r.Publication.Ready || r.Publication.ReadyPending || r.Gates["publication"].SHA != "" {
					t.Fatal("incomplete rollback", r.Member.Name, r.Status, r.Publication)
				}
			}
		})
	}
}

func TestLateFeedbackDatabaseFailure(t *testing.T) {
	for _, tc := range []string{"before_commit", "lost_response", "restart", "journal_failure"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			var remote workspaceRemote
			remote.afterReady.Store(true)
			s, id := singleDelivery(t, ctx, &remote, "", true)
			failures := 0
			edge := fault.Before
			failPoint := "db.update"
			if tc == "journal_failure" {
				failPoint = "file.feedback"
			}
			if tc == "lost_response" {
				edge = fault.After
			}
			s.Store.Fault = func(point string, e fault.Edge) error {
				if point == failPoint && e == edge && remote.readNote.Load() && remote.restores.Load() == 0 && (failures == 0 || tc == "restart") {
					failures++
					return errors.New("feedback commit interrupted")
				}
				return nil
			}
			s.Engine.Execute(ctx, id)
			r, err := s.Store.Get(ctx, id)
			if err != nil || failures == 0 || !remote.draft.Load() || remote.pushes.Load() != 1 || r.Status == "delivered" {
				t.Fatal("unsafe recovery", err, failures, r.Status, r.Stop)
			}
			if tc != "restart" && (len(r.Notes) != 1 || !r.Notes[0].Pending || r.FeedbackRounds != 1) {
				t.Fatal("expected exactly one saved repair", r.Notes, r.FeedbackRounds)
			}
			s.Shutdown()
			remote.comment.Store(false)
			remote.afterReady.Store(false)
			if tc == "restart" && (failures < 2 || len(r.Notes) != 0 || r.Status != "attention_required") {
				t.Fatal("expected uncommitted batch", failures, r.Notes, r.Status)
			}
			dir := s.Store.Dir
			if err = s.Store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if err = reopened.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			svc := control.New(ctx, reopened)
			defer svc.Shutdown()
			if r.Status == "attention_required" {
				groupAction(t, ctx, svc, r, "resume")
			}
			for range 3 {
				svc.Engine.Execute(ctx, id)
				cur, err := svc.Store.Get(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if cur.Status != "queued" {
					break
				}
			}
			q, err := svc.Store.Get(ctx, id)
			if err != nil || q.Status != "delivered" || len(q.Notes) != 1 || q.Notes[0].Pending || q.FeedbackRounds != 1 || q.CandidateSHA == r.CandidateSHA || remote.pushes.Load() != 2 || remote.draft.Load() {
				t.Fatal("repair lost or replayed", err, q.Status, q.Stop, q.Notes, q.FeedbackRounds, remote.pushes.Load())
			}
		})
	}
}
