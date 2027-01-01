package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/store"
)

func TestAC10BatchPauseRestartResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	firstCtx, stopFirst := context.WithCancel(ctx)
	defer stopFirst()
	svc := control.New(firstCtx, s)
	source := repo(t)
	files := t.TempDir()
	profilePath := filepath.Join(files, "profile.json")
	data, _ := json.Marshal(profile(t))
	if err = os.WriteFile(profilePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{"schema_version": 1, "operation_id": contract.ID(), "title": "batch fixture", "parallelism": 2, "repository_mode": "serial", "tasks": []any{}}
	tasks := []any{}
	for i := 0; i < 3; i++ {
		taskPath := filepath.Join(files, fmt.Sprintf("task%d.md", i))
		if err = os.WriteFile(taskPath, []byte("Добавить implemented.txt"), 0600); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, map[string]any{"key": fmt.Sprintf("BATCH-%d", i), "repo": source, "base": "main", "task": taskPath, "profile": profilePath, "resources": []string{"db:shared"}})
	}
	manifest["tasks"] = tasks
	data, _ = json.Marshal(manifest)
	var input contract.BatchRequest
	if err = contract.Decode(data, &input); err != nil {
		t.Fatal(err)
	}
	receipt, err := svc.CreateBatch(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	go svc.Loop()
	var batch contract.Batch
	for {
		snapshot, err := s.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		batch = snapshot.Batches[0]
		running := 0
		for _, r := range snapshot.Runs {
			if r.Status == "running" {
				running++
			}
		}
		if running > 1 {
			t.Fatal("serial repository executed concurrently")
		}
		if running == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	a := contract.Action{OperationID: contract.ID(), ExpectedRevision: batch.Revision, Action: "pause"}
	if _, err = s.ApplyBatch(ctx, receipt.BatchID, a); err != nil {
		t.Fatal(err)
	}
	waitRun(t, ctx, s, batch.RunIDs[0], "verified_local")
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	queued := 0
	for _, r := range snapshot.Runs {
		if r.Status == "queued" {
			queued++
		}
	}
	if queued != 2 {
		t.Fatalf("pause lost queued tasks: %d", queued)
	}
	stopFirst()
	svc.Shutdown()
	if err = s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot, err = s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	batch = snapshot.Batches[0]
	a = contract.Action{OperationID: contract.ID(), ExpectedRevision: batch.Revision, Action: "resume"}
	if _, err = s.ApplyBatch(ctx, batch.ID, a); err != nil {
		t.Fatal(err)
	}
	second := control.New(ctx, s)
	go second.Loop()
	defer second.Shutdown()
	for _, id := range batch.RunIDs {
		waitRun(t, ctx, s, id, "verified_local")
	}
	snapshot, err = s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Runs) != 3 {
		t.Fatalf("runs duplicated: %d", len(snapshot.Runs))
	}
}
