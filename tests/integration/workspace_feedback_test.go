package integration

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/source"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

func feedbackGroup(t *testing.T, servers []workspaceRemote) contract.WorkspaceRequest {
	t.Helper()
	in := publishedGroup(t, servers)
	in.Checks.Contracts = []string{"test", "-s", "api/implemented.txt"}
	return in
}

func TestWorkspaceUpstreamRefresh(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 75*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	s, id := startGroup(t, ctx, feedbackGroup(t, servers))
	_, p := awaitGroup(t, ctx, s.Store, id, "delivered")
	servers[1].comment.Store(true)
	groupAction(t, ctx, s, p[0], "feedback")
	_, q := awaitGroup(t, ctx, s.Store, id, "delivered")
	if p[0].CandidateSHA == q[0].CandidateSHA || !strings.Contains(q[1].Member.Upstream, q[0].CandidateSHA) ||
		strings.Contains(q[1].Member.Upstream, p[0].CandidateSHA) || p[1].InputVersion == q[1].InputVersion ||
		p[1].Gates["code"].Target == q[1].Gates["code"].Target {
		t.Fatal("stale consumer review or upstream context")
	}
}

func TestWorkspaceSequentialFeedback(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 90*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	in := feedbackGroup(t, servers)
	// Independent peers isolate note closure from upstream invalidation.
	in.Components[0].Depends = nil
	s, id := startGroup(t, ctx, in)
	_, p := awaitGroup(t, ctx, s.Store, id, "delivered")
	servers[0].comment.Store(true)
	groupAction(t, ctx, s, p[0], "feedback")
	_, q := awaitGroup(t, ctx, s.Store, id, "delivered")
	if len(q[0].Notes) != 1 || q[0].Notes[0].Pending || q[0].CandidateSHA == p[0].CandidateSHA {
		t.Fatal("first feedback not closed")
	}
	servers[0].comment.Store(false)
	servers[1].comment.Store(true)
	groupAction(t, ctx, s, q[1], "feedback")
	_, after := awaitGroup(t, ctx, s.Store, id, "delivered")
	if q[1].CandidateSHA == after[1].CandidateSHA || after[0].CandidateSHA != q[0].CandidateSHA ||
		after[0].Gates["code"].Target != q[0].Gates["code"].Target || len(after[1].Notes) != 1 || after[1].Notes[0].Pending {
		t.Fatal("second delivery invalidated the first review")
	}
}

func TestWorkspaceCancelReopening(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 45*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	s, id := startGroup(t, ctx, feedbackGroup(t, servers))
	_, p := awaitGroup(t, ctx, s.Store, id, "delivered")
	s.Shutdown()
	svc := control.New(ctx, s.Store)
	servers[1].merged.Store(true)
	servers[0].comment.Store(true)
	groupAction(t, ctx, svc, p[1], "feedback")
	b, q, err := s.Store.Workspace(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if b.Workspace.Status != "reopening" {
		t.Fatal(b.Workspace.Status)
	}
	groupAction(t, ctx, svc, q[1], "cancel")
	done := make(chan struct{})
	go func() { defer close(done); svc.Loop() }()
	defer func() { svc.Shutdown(); <-done }()
	waitWorkspaceCondition(t, ctx, func() bool {
		_, peers, err := s.Store.Workspace(ctx, id)
		return err == nil && !peers[0].Publication.ReadyPending && !peers[1].Publication.ReadyPending
	})
	b, q, err = s.Store.Workspace(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if b.Workspace.Status != "cancelled" || !q[0].Member.Merged || q[0].Status != "cancelled" {
		t.Fatal("lost merge or resumed during recovery")
	}
	a := contract.Action{Action: "resume", OperationID: contract.ID(), ExpectedRevision: q[1].Revision}
	a.Params.Reason = "restart"
	if _, err := svc.Action(ctx, q[1].ID, a); err != nil {
		t.Fatal("resume failed after merged peer", err)
	}
	_, after := awaitGroup(t, ctx, s.Store, id, "delivered")
	if after[0].CandidateSHA != p[0].CandidateSHA || after[1].CandidateSHA == p[1].CandidateSHA || servers[1].writesAfterMerge.Load() != 0 {
		t.Fatal("incorrect post-resume delivery")
	}
}

func TestWorkspaceRejectsUnreviewedBase(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 45*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	in := publishedGroup(t, servers)
	repo := in.Components[1].Repo
	if err := os.WriteFile(repo+"/unrelated.txt", []byte("unrelated local change"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "unrelated.txt"}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "local only"}} {
		if _, err := workspace.Git(ctx, repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	s, id := startGroup(t, ctx, in)
	waitWorkspaceCondition(t, ctx, func() bool {
		b, p, err := s.Store.Workspace(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if b.Workspace.Status == "delivered" || servers[1].pushes.Load() > 0 {
			t.Fatal("pushed unreviewed change")
		}
		if p[0].Stop == nil {
			return false
		}
		if p[0].Stop.Category != "evidence_stale" || p[0].Publication != nil {
			t.Fatal(p[0].Stop)
		}
		return true
	})
}

func TestWorkspaceSimultaneousFeedback(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 55*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	s, id := startGroup(t, ctx, feedbackGroup(t, servers))
	_, p := awaitGroup(t, ctx, s.Store, id, "delivered")
	servers[0].comment.Store(true)
	servers[1].comment.Store(true)
	groupAction(t, ctx, s, p[1], "feedback")
	_, q := awaitGroup(t, ctx, s.Store, id, "delivered")
	for i, r := range q {
		if r.CandidateSHA == p[i].CandidateSHA || len(r.Notes) != 1 || r.Notes[0].Pending {
			t.Fatal("missed peer feedback", r.Member.Name)
		}
	}
}

func TestWorkspaceJiraOwner(t *testing.T) {
	ctx := context.Background()
	in := jiraGroup(t)
	in.Sources.Writeback = true
	in.Publish = true
	t.Setenv("FIX_WRITER", "writer-test-secret")
	t.Setenv("WS_TOKEN", "workspace-test-secret")
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := control.New(ctx, db)
	defer svc.Shutdown()
	for i := range in.Components {
		p := profile(t)
		p.GitLab = &contract.GitLab{BaseURL: "https://gitlab.example", ProjectID: i + 1, AuthEnv: "WS_TOKEN", TargetBranch: "main", PipelineKind: "branch", TargetPolicy: "require_same_target", RequiredJobs: []string{"unit"}}
		in.Components[i].Profile = profileFile(t, p)
		w := source.WriteRoute{Jira: contract.Endpoint{Edition: "dc", URL: "https://jira.example", TokenEnv: "FIX_WRITER"}, Project: "WS", GitLabURL: "https://gitlab.example", GitLabID: i + 1, Link: true, Progress: &source.Transition{From: []string{"New"}, To: "Work"}, Review: &source.Transition{From: []string{"Work"}, To: "Review"}, Done: &source.Transition{From: []string{"Review"}, To: "Done"}}
		if err := w.Validate(); err != nil {
			t.Fatal(err)
		}
		svc.Writers = append(svc.Writers, w)
	}
	res, err := svc.CreateWorkspace(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	_, p, err := db.Workspace(ctx, res.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 2 || !p[0].Member.Lead || p[0].JiraRoute == "" {
		t.Fatal("setup")
	}
	for _, kind := range []string{"progress", "review", "done", "link"} {
		newer, err := db.JiraSuperseded(ctx, store.JiraEvent{RunID: p[0].ID, Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if newer {
			t.Error("same workspace marked newer", kind)
		}
	}
	groupAction(t, ctx, svc, p[0], "cancel")
	in.OperationID = contract.ID()
	if _, err := svc.CreateWorkspace(ctx, in); err != nil {
		t.Fatal(err)
	}
	newer, err := db.JiraSuperseded(ctx, store.JiraEvent{RunID: p[0].ID, Kind: "done"})
	if err != nil || !newer {
		t.Fatal("replacement workspace must supersede old owner", err)
	}
}

func TestWorkspaceTrustedPeer(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 65*time.Second)
	defer stop()
	servers := make([]workspaceRemote, 2)
	in := feedbackGroup(t, servers)
	var profileAPI contract.Profile
	d, err := os.ReadFile(in.Components[1].Profile)
	if err != nil {
		t.Fatal(err)
	}
	if err = contract.Decode(d, &profileAPI); err != nil {
		t.Fatal(err)
	}
	profileAPI.GitLab.Feedback = contract.FeedbackPolicy{Mode: "trusted", Debounce: 1}
	in.Components[1].Profile = profileFile(t, profileAPI)
	s, id := startGroup(t, ctx, in)
	_, p := awaitGroup(t, ctx, s.Store, id, "delivered")
	// The server only exposes this note after the peer delivery completes.
	created := time.Now()
	servers[0].comment.Store(true)
	groupAction(t, ctx, s, p[1], "feedback")
	_, q := awaitGroup(t, ctx, s.Store, id, "delivered")
	if p[0].CandidateSHA != q[0].CandidateSHA || p[0].Publication.DeliveredAt != q[0].Publication.DeliveredAt {
		t.Fatal("changed feedback cutoff for unchanged SHA")
	}
	servers[1].trustedAt.Store(&created)
	notes, err := s.Engine.Publication.Feedback(ctx, q[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].Suggestion {
		t.Fatal("trusted repair demoted on unchanged API")
	}
}
