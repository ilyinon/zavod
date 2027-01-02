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
	"reviewloop/internal/store"
)

func waitWorkspaceCondition(t *testing.T, ctx context.Context, ok func() bool) {
	t.Helper()
	for !ok() {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func groupAction(t *testing.T, ctx context.Context, s *control.Service, r contract.Run, kind string) {
	t.Helper()
	a := contract.Action{Action: kind, ExpectedRevision: r.Revision, OperationID: contract.ID()}
	a.Params.Reason = "scope changed"
	if kind == "answer" {
		a.Params.Text = "fixture_postreview"
	}
	if _, err := s.Action(ctx, r.ID, a); err != nil {
		t.Fatal(err)
	}
}

func publishedGroup(t *testing.T, servers []workspaceRemote) contract.WorkspaceRequest {
	t.Helper()
	t.Setenv("WS_TOKEN", "workspace-test-secret")
	in := newWorkspace(t)
	in.Publish = true
	in.Components = in.Components[:len(servers)]
	for i := range servers {
		in.Components[i].Match = nil
		p := profile(t)
		p.GitLab = &contract.GitLab{BaseURL: fixtureProject(t, in.Components[i].Repo, &servers[i]), ProjectID: 42, AuthEnv: "WS_TOKEN", TargetBranch: "main", PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}, ReviewerIDs: []int{17}}
		in.Components[i].Profile = profileFile(t, p)
	}
	return in
}

func TestWorkspaceIndependentDraftRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	// Topological order is api, web, other. Only api refuses rollback.
	servers := make([]workspaceRemote, 3)
	servers[2].deny.Store(true)
	servers[1].denyDraft.Store(true)
	db, id := startWorkspace(t, ctx, publishedGroup(t, servers))
	waitWorkspaceCondition(t, ctx, func() bool { return servers[1].restores.Load() >= 2 })
	if !servers[0].draft.Load() || servers[0].restores.Load() != 1 {
		t.Fatal("reachable web MR left Ready or restored twice")
	}
	if servers[1].draft.Load() || !servers[2].draft.Load() {
		t.Fatal("unexpected Draft state")
	}
	paused, _ := awaitGroup(t, ctx, db, id, "attention_required")
	if _, err := db.ApplyBatch(ctx, id, contract.Action{OperationID: contract.ID(), Action: "resume", ExpectedRevision: paused.Revision}); err == nil {
		t.Fatal("resumed while rollback is incomplete")
	}
	servers[1].denyDraft.Store(false)
	waitWorkspaceCondition(t, ctx, func() bool {
		_, peers, err := db.Workspace(ctx, id)
		return err == nil && servers[1].draft.Load() && !peers[0].Publication.ReadyPending
	})
	b, peers := awaitGroup(t, ctx, db, id, "attention_required")
	if !b.Paused {
		t.Fatal("unsafe automatic promotion")
	}
	for _, r := range peers {
		if r.Status == "delivered" || r.Publication.Ready {
			t.Fatal(r.Status, r.Publication)
		}
	}
}

func TestWorkspaceFeedbackAfterMerge(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	servers := make([]workspaceRemote, 2)
	in := publishedGroup(t, servers)
	in.Checks.Contracts = []string{"test", "-s", "api/implemented.txt"}
	svc, id := startGroup(t, ctx, in)
	_, peers := awaitGroup(t, ctx, svc.Store, id, "delivered")
	servers[1].merged.Store(true)
	servers[0].comment.Store(true)
	groupAction(t, ctx, svc, peers[1], "feedback")
	// Limit only the initial recovery check, the repair can take longer.
	recovery, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	waitWorkspaceCondition(t, recovery, func() bool {
		b, _, err := svc.Store.Workspace(ctx, id)
		return err == nil && b.Workspace.Status != "reopening"
	})
	_, after := awaitGroup(t, ctx, svc.Store, id, "delivered")
	if after[0].CandidateSHA != peers[0].CandidateSHA || after[1].CandidateSHA == peers[1].CandidateSHA || servers[1].writesAfterMerge.Load() != 0 || servers[0].draft.Load() || servers[0].restores.Load() == 0 {
		t.Fatal("merged member changed or feedback not delivered")
	}
}

func TestWorkspaceUnrelatedChangeKeepsBlocker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	in := newWorkspace(t)
	in.Components[2].Match = nil
	in.Checks.Review = nil
	in.Checks.ReviewByModel = true
	in.Task += " fixture_incompatible"
	svc, id := startGroup(t, ctx, in)
	b, peers := awaitGroup(t, ctx, svc.Store, id, "attention_required")
	if len(b.Workspace.BlockedSets) != 1 {
		t.Fatal(b.Workspace.Message)
	}
	groupAction(t, ctx, svc, peers[2], "answer")
	if _, err := svc.Store.ApplyBatch(ctx, id, contract.Action{Action: "resume", OperationID: contract.ID(), ExpectedRevision: b.Revision}); err != nil {
		t.Fatal(err)
	}
	waitWorkspaceCondition(t, ctx, func() bool {
		b, after, err := svc.Store.Workspace(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if b.Workspace.Status == "verified_local" {
			t.Fatal("review forgot unresolved blocker")
		}
		if !b.Paused {
			return false
		}
		if !strings.Contains(b.Workspace.Message, "blocked") || after[0].CandidateSHA != peers[0].CandidateSHA || after[1].CandidateSHA != peers[1].CandidateSHA || after[2].CandidateSHA == peers[2].CandidateSHA {
			t.Fatal(b.Workspace.Message)
		}
		return true
	})
}

func TestWorkspaceCancelReleasesJira(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	defer svc.Shutdown()
	in := jiraGroup(t)
	first, err := svc.CreateWorkspace(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	_, peers, err := db.Workspace(ctx, first.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	in.OperationID = contract.ID()
	if _, err = svc.CreateWorkspace(ctx, in); !errors.Is(err, store.ErrClaimed) {
		t.Fatal("active claim lost", err)
	}
	groupAction(t, ctx, svc, peers[0], "cancel")
	replacement, err := svc.CreateWorkspace(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	b, peers, err := db.Workspace(ctx, first.BatchID)
	if err != nil || b.Workspace.Status != "cancelled" || peers[1].Status != "cancelled" {
		t.Fatal("incomplete cancellation", err)
	}
	a := contract.Action{Action: "resume", ExpectedRevision: peers[0].Revision, OperationID: contract.ID()}
	a.Params.Reason = "retry"
	if _, err = svc.Action(ctx, peers[0].ID, a); !errors.Is(err, store.ErrClaimed) {
		t.Fatal("resumed over another claim", err)
	}
	_, newPeers, err := db.Workspace(ctx, replacement.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	groupAction(t, ctx, svc, newPeers[1], "cancel")
	groupAction(t, ctx, svc, peers[0], "resume")
	_, peers, err = db.Workspace(ctx, first.BatchID)
	if err != nil || peers[0].Status != "queued" || peers[1].Status != "workspace_blocked" {
		t.Fatal("dependency state lost", err)
	}
}

func checkingGroup(t *testing.T, ctx context.Context) (*control.Service, string, string) {
	t.Helper()
	in := newWorkspace(t)
	dir := t.TempDir()
	in.Checks.Review = []string{"sh", "-c", `touch "$1/start"; while ! test -f "$1/go"; do sleep 0.05; done`, "--", dir}
	in.Checks.Contracts = []string{"touch", dir + "/contracts"}
	in.Checks.Integration = []string{"touch", dir + "/integration"}
	svc, id := startGroup(t, ctx, in)
	waitWorkspaceCondition(t, ctx, func() bool { _, err := os.Stat(dir + "/start"); return err == nil })
	return svc, id, dir
}

func TestWorkspaceCancelStopsChecks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	svc, id, dir := checkingGroup(t, ctx)
	_, peers, err := svc.Store.Workspace(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	groupAction(t, ctx, svc, peers[0], "cancel")
	if err = os.WriteFile(dir+"/go", nil, 0600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	for _, name := range []string{"contracts", "integration"} {
		if _, err := os.Stat(dir + "/" + name); !os.IsNotExist(err) {
			t.Errorf("%s started after cancellation", name)
		}
	}
	b, _, err := svc.Store.Workspace(ctx, id)
	if err != nil || b.Workspace.Status != "cancelled" {
		t.Fatal("stale parent", err)
	}
}

func TestWorkspaceIndependentCoordination(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	svc, id, dir := checkingGroup(t, ctx)
	second := newWorkspace(t)
	second.Key = "WS-2"
	other, err := svc.CreateWorkspace(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	independent, stop := context.WithTimeout(ctx, 13*time.Second)
	defer stop()
	awaitGroup(t, independent, svc.Store, other.BatchID, "verified_local")
	if err = os.WriteFile(dir+"/go", nil, 0600); err != nil {
		t.Fatal(err)
	}
	awaitGroup(t, ctx, svc.Store, id, "verified_local")
}
