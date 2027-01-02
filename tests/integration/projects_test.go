package integration

import (
	"os"
	"testing"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
)

func TestProjectTaskLifecycle(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := control.New(ctx, db)
	path := repo(t)
	config := profile(t)
	p := contract.Project{ID: contract.ID(), Name: "API", Repo: path, Base: "main", Mode: "local", Profile: &config}
	q := p
	q.ID, q.Name = contract.ID(), "Other"
	for _, project := range []contract.Project{p, q, p} {
		if _, err = s.CreateProject(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	task := contract.TaskInput{ID: contract.ID(), Key: "OPS-1", Text: "Добавить implemented.txt с текстом done."}
	for range 2 {
		if _, err = s.CreateTask(ctx, p.ID, task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.CreateTask(ctx, q.ID, task); err == nil {
		t.Fatal("task moved to a second project")
	}
	if _, err = s.StartTask(ctx, q.ID, task.ID, contract.StartTask{}); err == nil {
		t.Fatal("cross-project start")
	}
	if snap, err := db.Snapshot(ctx); err != nil || len(snap.Runs)+len(snap.Batches) != 0 {
		t.Fatal("creation started work", err)
	}
	s.Shutdown()
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = control.New(ctx, db)
	defer s.Shutdown()
	projects, err := db.Projects(ctx)
	if err != nil || len(projects) != 2 || projects[1].TaskCount != 1 || projects[0].TaskCount != 0 {
		t.Fatal(projects, err)
	}
	snap, err := db.ProjectSnapshot(ctx, p.ID)
	if err != nil || len(snap.Tasks) != 1 || snap.Tasks[0].RunID != "" || snap.Tasks[0].Text != task.Text {
		t.Fatal(snap.Tasks, err)
	}
	first, err := s.StartTask(ctx, p.ID, task.ID, contract.StartTask{})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.StartTask(ctx, p.ID, task.ID, contract.StartTask{})
	if err != nil || again.RunID != first.RunID {
		t.Fatal("duplicate", err)
	}
	if _, err = s.StartTask(ctx, p.ID, task.ID, contract.StartTask{Publish: true}); err == nil {
		t.Fatal("changed request replayed")
	}
	s.Engine.Execute(ctx, first.RunID)
	snap, err = db.ProjectSnapshot(ctx, p.ID)
	if err != nil || len(snap.Runs) != 1 || snap.Runs[0].Status != "verified_local" || snap.Tasks[0].RunID != first.RunID {
		t.Fatal("task not linked", err, snap.Tasks)
	}
	legacy, err := s.Create(ctx, contract.CreateRun{OperationID: contract.ID(), Key: task.Key, Task: task.Text, Repo: path, Base: "main", Profile: config})
	if err != nil {
		t.Fatal(err)
	}
	if other, err := db.ProjectSnapshot(ctx, q.ID); err != nil || len(other.Runs)+len(other.Tasks) != 0 {
		t.Fatal("project leak", err)
	}
	if archive, err := db.ProjectSnapshot(ctx, "archive"); err != nil || len(archive.Runs) != 1 || archive.Runs[0].ID != legacy.RunID {
		t.Fatal("wrong archive", err)
	}
}

func TestProjectWorkspaceDraft(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := control.New(ctx, db)
	defer s.Shutdown()
	w := newWorkspace(t)
	w.Publish = true
	w.SavedModelID = "missing"
	p := contract.Project{ID: contract.ID(), Name: "Suite", Mode: "workspace", Workspace: &w}
	if _, err = s.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	saved, err := db.Project(ctx, p.ID)
	if err != nil || saved.Workspace.Publish || saved.Workspace.Key != "" || saved.Workspace.Task != "" || saved.Workspace.SavedModelID != "" || saved.Workspace.OperationID != "" {
		t.Fatal("inherited task", err)
	}
	task := contract.TaskInput{ID: contract.ID(), Key: "WS-2", Text: "Добавить implemented.txt"}
	if _, err = s.CreateTask(ctx, p.ID, task); err != nil {
		t.Fatal(err)
	}
	if x, err := db.ProjectSnapshot(ctx, p.ID); err != nil || len(x.Tasks) != 1 || len(x.Runs)+len(x.Batches) != 0 {
		t.Fatal(err)
	}
	rec, err := s.StartTask(ctx, p.ID, task.ID, contract.StartTask{})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.StartTask(ctx, p.ID, task.ID, contract.StartTask{})
	if err != nil || again.BatchID != rec.BatchID {
		t.Fatal(err)
	}
	x, err := db.ProjectSnapshot(ctx, p.ID)
	if err != nil || len(x.Tasks) != 1 || x.Tasks[0].BatchID != rec.BatchID || len(x.Runs) != 2 || len(x.Batches) != 1 || x.Runs[0].Publish {
		t.Fatal("workspace", err)
	}
	if other, err := db.ProjectSnapshot(ctx, "archive"); err != nil || len(other.Runs)+len(other.Batches) != 0 {
		t.Fatal("workspace in archive", err)
	}
}

func TestProjectExternalDrafts(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := control.New(ctx, db)
	defer s.Shutdown()
	path := repo(t)
	for _, mode := range []string{"project", "github"} {
		data, err := os.ReadFile("../../examples/profile." + mode + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var config contract.Profile
		if err = contract.Decode(data, &config); err != nil {
			t.Fatal(err)
		}
		p := contract.Project{ID: contract.ID(), Mode: "project", Repo: path, Base: "main", Name: mode, Profile: &config}
		task := contract.TaskInput{ID: contract.ID(), Key: "OPS-42"}
		if mode == "github" {
			p.Mode = "local"
			task.Issue = 42
		}
		summary, err := s.CreateProject(ctx, p)
		if err != nil || summary.Jira != (mode == "project") || (summary.Forge == "GitHub") != (mode == "github") {
			t.Fatal(mode, summary, err)
		}
		if _, err = s.CreateTask(ctx, p.ID, task); err != nil {
			t.Fatal(mode, err)
		}
		task.ID, task.Text = contract.ID(), "ambiguous"
		if _, err = s.CreateTask(ctx, p.ID, task); err == nil {
			t.Fatal("accepted both text and external issue")
		}
		snap, err := db.ProjectSnapshot(ctx, p.ID)
		if err != nil || len(snap.Tasks) != 1 || len(snap.Runs) != 0 || snap.Tasks[0].Issue != task.Issue {
			t.Fatal(mode, err, snap.Tasks)
		}
	}
}
