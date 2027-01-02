package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
	"reviewloop/internal/contract"
	"reviewloop/internal/fault"
	"reviewloop/internal/process"
)

type Store struct {
	Fault fault.Hook
	DB    *sql.DB
	Dir   string
}

func Open(dir string) (*Store, error) { return OpenWithFaults(dir, nil) }

func OpenWithFaults(dir string, hook fault.Hook) (*Store, error) {
	var err error
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{DB: db, Dir: dir, Fault: hook}
	_, err = db.Exec(`PRAGMA foreign_keys=ON; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;`)
	if err != nil {
		db.Close()
		return nil, err
	}
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version > 1 {
		db.Close()
		return nil, fmt.Errorf("неподдерживаемая версия схемы %d: %v", version, err)
	}
	err = s.exec(context.Background(), "db.schema", `
CREATE TABLE IF NOT EXISTS projects(id TEXT PRIMARY KEY, summary BLOB NOT NULL, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS project_tasks(id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id), operation_id TEXT NOT NULL UNIQUE, data BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS tasks_by_project ON project_tasks(project_id);
CREATE TABLE IF NOT EXISTS saved_models(id TEXT PRIMARY KEY, data BLOB NOT NULL, active INTEGER NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX IF NOT EXISTS one_active_model ON saved_models(active) WHERE active=1;
CREATE TABLE IF NOT EXISTS runs(id TEXT PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS delivery_scans(run_id TEXT PRIMARY KEY REFERENCES runs(id),revision INTEGER NOT NULL,failures INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS runs_status ON runs(json_extract(CAST(data AS TEXT), '$.status'));
CREATE INDEX IF NOT EXISTS runs_issue ON runs(rtrim(json_extract(CAST(data AS TEXT),'$.profile.sources.jira.url'),'/'),json_extract(CAST(data AS TEXT),'$.documents[0].id'));
CREATE TABLE IF NOT EXISTS jira_outbox(id INTEGER PRIMARY KEY,run_id TEXT NOT NULL REFERENCES runs(id),kind TEXT NOT NULL,ref TEXT NOT NULL,state TEXT NOT NULL DEFAULT 'pending',attempts INTEGER NOT NULL DEFAULT 0,posted INTEGER NOT NULL DEFAULT 0,next_at INTEGER NOT NULL DEFAULT 0,detail TEXT NOT NULL DEFAULT '',UNIQUE(run_id,kind,ref));
CREATE INDEX IF NOT EXISTS jira_due ON jira_outbox(state,next_at);
CREATE TABLE IF NOT EXISTS intake_failures(route TEXT NOT NULL,issue_id TEXT NOT NULL,reason TEXT NOT NULL,retry_at INTEGER NOT NULL,PRIMARY KEY(route,issue_id));
CREATE TABLE IF NOT EXISTS issue_claims(source_id TEXT NOT NULL,issue_id TEXT NOT NULL,generation INTEGER NOT NULL,run_id TEXT NOT NULL UNIQUE REFERENCES runs(id),day TEXT NOT NULL,PRIMARY KEY(source_id,issue_id,generation));
CREATE INDEX IF NOT EXISTS issue_claims_day ON issue_claims(day);
CREATE TABLE IF NOT EXISTS jobs(id TEXT PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), logical_key TEXT NOT NULL, data BLOB NOT NULL, UNIQUE(run_id,logical_key));
CREATE TABLE IF NOT EXISTS attempts(id TEXT PRIMARY KEY, job_id TEXT NOT NULL REFERENCES jobs(id), status TEXT NOT NULL, data BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS attempts_job ON attempts(job_id);
CREATE TABLE IF NOT EXISTS review_outcomes(
 run_id TEXT NOT NULL REFERENCES runs(id), finding_id TEXT NOT NULL, reviewer TEXT NOT NULL,
 fingerprint TEXT NOT NULL, verdict TEXT NOT NULL, PRIMARY KEY(run_id,finding_id));
CREATE TABLE IF NOT EXISTS artifacts(id TEXT PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), path TEXT NOT NULL, data BLOB NOT NULL, UNIQUE(run_id,path));
CREATE TABLE IF NOT EXISTS controls(id TEXT PRIMARY KEY, digest TEXT NOT NULL, response BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS batches(id TEXT PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS events(sequence INTEGER PRIMARY KEY AUTOINCREMENT, scope TEXT NOT NULL, revision INTEGER NOT NULL, kind TEXT NOT NULL, at TEXT NOT NULL, data BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS events_scope ON events(scope,sequence);
CREATE TABLE IF NOT EXISTS publication_operations(id TEXT PRIMARY KEY, run_id TEXT NOT NULL REFERENCES runs(id), data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS memory(key TEXT UNIQUE,scope TEXT NOT NULL,data BLOB NOT NULL,created INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS memory_scope ON memory(scope,created);
CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(body);
CREATE TABLE IF NOT EXISTS connection_health(id TEXT PRIMARY KEY, data BLOB NOT NULL);
PRAGMA user_version=1;`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() error            { return s.DB.Close() }
func (s *Store) RunDir(id string) string { return filepath.Join(s.Dir, "runs", id) }

func readRun(ctx context.Context, tx *sql.Tx, id string) (contract.Run, error) {
	var r contract.Run
	var data []byte
	err := tx.QueryRowContext(ctx, "SELECT data FROM runs WHERE id=?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return r, contract.Fail("not_found", "запуск не найден")
	}
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal(data, &r); err != nil {
		return r, err
	}
	r.Actions()
	return r, nil
}
func event(ctx context.Context, tx *sql.Tx, scope string, revision int64, kind string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO events(scope,revision,kind,at,data) VALUES(?,?,?,?,?)", scope, revision, kind, contract.Now(), data)
	return err
}

// Tie the one-shot readback to this delivery transaction. Acknowledging
// an older read must never consume a subsequent delivery's request.
func scheduleDeliveryScan(ctx context.Context, tx *sql.Tx, r contract.Run) error {
	g := r.Profile.Forge()
	if r.Status != "delivered" || g == nil || len(g.ReviewerIDs) == 0 || r.Publication == nil || r.Publication.MRIID == 0 || (r.Member != nil && r.Member.Merged) {
		return nil
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO delivery_scans(run_id,revision) VALUES(?,?) ON CONFLICT(run_id) DO UPDATE SET revision=excluded.revision,failures=0", r.ID, r.Revision+1)
	return err
}

func writeRun(ctx context.Context, tx *sql.Tx, r *contract.Run, kind string) error {
	if kind == "run.created" || kind == "control.applied" && r.Status == "queued" {
		if err := checkRunIssue(ctx, tx, r); err != nil {
			return err
		}
	}
	r.Clock = r.Clock.At(time.Now().UnixMilli())
	r.Clock.State = ""
	switch r.Status {
	case "running", "queued":
		if r.Phase == "await_ci" || r.Phase == "verify_delivery" {
			r.Clock.State = "ci"
		} else if r.Status == "queued" {
			r.Clock.State = "queue"
		} else {
			r.Clock.State = "active"
		}
	case "attention_required", "interrupted":
		r.Clock.State = "human"
	}
	var operation, action string
	if r.Publication != nil && !r.Publication.ReadyPending {
		if r.Status == "cancelled" && r.CancelOperation != "" {
			operation, action = r.CancelOperation, "cancel"
		} else if r.FeedbackOperation != "" {
			operation, action = r.FeedbackOperation, "feedback"
		}
		r.CancelOperation, r.FeedbackOperation = "", ""
	}
	r.Revision++
	r.UpdatedAt = contract.Now()
	r.Actions()
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO runs(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", r.ID, data)
	if err != nil {
		return err
	}
	if err := enqueueJira(ctx, tx, *r); err != nil {
		return err
	}
	// A successful compensation changes the run revision. Commit its final
	// receipt alongside the state so both retries and resume use that revision.
	if operation != "" {
		var receipt contract.Receipt
		var raw []byte
		if err := tx.QueryRowContext(ctx, "SELECT response FROM controls WHERE id=?", operation).Scan(&raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &receipt); err != nil {
			return err
		}
		if receipt.RunID != r.ID || receipt.Action == nil || receipt.Action.Action != action {
			return fmt.Errorf("invalid Draft recovery receipt")
		}
		receipt.Run, receipt.Revision = r, r.Revision
		raw, err = json.Marshal(receipt)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE controls SET response=? WHERE id=?", raw, operation); err != nil {
			return err
		}
	}
	return event(ctx, tx, r.ID, r.Revision, kind, r)
}
func (s *Store) Get(ctx context.Context, id string) (contract.Run, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contract.Run{}, err
	}
	defer tx.Rollback()
	r, err := readRun(ctx, tx, id)
	if err != nil {
		return r, err
	}
	return r, s.Fault.Do("db.get", tx.Commit)
}
func (s *Store) Update(ctx context.Context, id string, fn func(*contract.Run) error) error {
	return s.update(ctx, id, "db.update", fn, nil)
}

// UpdateReview stores the verdicts atomically with the phase transition.
func (s *Store) UpdateReview(ctx context.Context, id string, fn func(*contract.Run) error) error {
	return s.update(ctx, id, "db.review", fn, recordOutcomes)
}

func (s *Store) update(ctx context.Context, id, point string, fn func(*contract.Run) error, after func(context.Context, *sql.Tx, contract.Run) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := readRun(ctx, tx, id)
	if err != nil {
		return err
	}
	if err = fn(&r); err != nil {
		return err
	}
	if after != nil {
		if err = after(ctx, tx, r); err != nil {
			return err
		}
	}
	if err = writeRun(ctx, tx, &r, "run.changed"); err != nil {
		return err
	}
	return s.Fault.Do(point, tx.Commit)
}
func previous(ctx context.Context, tx *sql.Tx, id, digest string) (*contract.Receipt, error) {
	if !contract.ValidID(id) {
		return nil, contract.Fail("invalid_input", "operation_id должен быть UUID")
	}
	var old string
	var data []byte
	err := tx.QueryRowContext(ctx, "SELECT digest,response FROM controls WHERE id=?", id).Scan(&old, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if old != digest {
		return nil, contract.Fail("invalid_input", "operation_id уже использован с другим payload")
	}
	var result contract.Receipt
	err = json.Unmarshal(data, &result)
	return &result, err
}
func (s *Store) Receipt(ctx context.Context, id, digest string) (*contract.Receipt, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	receipt, err := previous(ctx, tx, id, digest)
	if err != nil {
		return nil, err
	}
	return receipt, s.Fault.Do("db.receipt", tx.Commit)
}
func saveReceipt(ctx context.Context, tx *sql.Tx, id, digest string, result contract.Receipt) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO controls(id,digest,response) VALUES(?,?,?)", id, digest, data)
	return err
}
func (s *Store) Create(ctx context.Context, r contract.Run, operationID, digest string, artifacts []contract.Artifact) (contract.Receipt, error) {
	return s.CreateWithClaim(ctx, r, operationID, digest, artifacts, nil)
}
func (s *Store) CreateWithClaim(ctx context.Context, r contract.Run, operationID, digest string, artifacts []contract.Artifact, claim *Claim) (contract.Receipt, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contract.Receipt{}, err
	}
	defer tx.Rollback()
	old, err := previous(ctx, tx, operationID, digest)
	if err != nil {
		return contract.Receipt{}, err
	}
	if old != nil {
		return *old, nil
	}
	if claim != nil {
		if err := checkClaim(ctx, tx, *claim); err != nil {
			return contract.Receipt{}, err
		}
		r.Scheduled = true
	}
	if err = writeRun(ctx, tx, &r, "run.created"); err != nil {
		return contract.Receipt{}, err
	}
	if claim != nil {
		if _, err = tx.ExecContext(ctx, "INSERT INTO issue_claims(source_id,issue_id,generation,run_id,day) VALUES(?,?,?,?,date('now'))", claim.Source, claim.Issue, claim.Generation, r.ID); err != nil {
			return contract.Receipt{}, err
		}
	}
	for _, a := range artifacts {
		if err = register(ctx, tx, a); err != nil {
			return contract.Receipt{}, err
		}
	}
	result := contract.Receipt{OperationID: operationID, Accepted: true, RunID: r.ID, Revision: r.Revision, Run: &r}
	if err = saveReceipt(ctx, tx, operationID, digest, result); err != nil {
		return result, err
	}
	return result, s.Fault.Do("db.create", tx.Commit)
}
func (s *Store) Apply(ctx context.Context, id string, action contract.Action, fn func(*contract.Run, *sql.Tx) error) (contract.Receipt, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contract.Receipt{}, err
	}
	defer tx.Rollback()
	digest := contract.Digest(struct {
		ID     string
		Action contract.Action
	}{id, action})
	old, err := previous(ctx, tx, action.OperationID, digest)
	if err != nil {
		return contract.Receipt{}, err
	}
	if old != nil {
		return *old, nil
	}
	r, err := readRun(ctx, tx, id)
	if err != nil {
		return contract.Receipt{}, err
	}
	if r.Revision != action.ExpectedRevision {
		return contract.Receipt{}, &contract.Error{Code: "revision_conflict", Message: "состояние изменилось, перечитайте запуск", Details: r}
	}
	previousState := contract.WorkspaceSuspension{Status: r.Status, Stop: r.Stop}
	if err = fn(&r, tx); err != nil {
		return contract.Receipt{}, err
	}
	if r.Member != nil && (action.Action == "cancel" || action.Action == "resume" && r.Member.Suspended != nil) {
		if err = changeWorkspaceState(ctx, tx, &r, action.Action, previousState); err != nil {
			return contract.Receipt{}, err
		}
	}
	if r.Member != nil && action.Action == "feedback" && r.Status == "queued" {
		if err = reopenWorkspace(ctx, tx, &r); err != nil {
			return contract.Receipt{}, err
		}
	}
	if err = writeRun(ctx, tx, &r, "control.applied"); err != nil {
		return contract.Receipt{}, err
	}
	result := contract.Receipt{OperationID: action.OperationID, Accepted: true, RunID: id, Revision: r.Revision, Run: &r}
	// Preserve the digest for retries, but keep the note out of events and receipts.
	if action.Action == "accept" {
		action.Params.Reason = ""
	}
	if action.Action == "remember" {
		action.Params.Text = ""
	}
	result.Action = &action
	if err = event(ctx, tx, id, r.Revision, "control.recorded", action); err != nil {
		return result, err
	}
	if err = saveReceipt(ctx, tx, action.OperationID, digest, result); err != nil {
		return result, err
	}
	return result, s.Fault.Do("db.apply", tx.Commit)
}
func register(ctx context.Context, tx *sql.Tx, a contract.Artifact) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO artifacts(id,run_id,path,data) VALUES(?,?,?,?)", a.ID, a.RunID, a.Path, data)
	return err
}
func (s *Store) RegisterTx(ctx context.Context, tx *sql.Tx, a contract.Artifact) error {
	return register(ctx, tx, a)
}
func (s *Store) File(runID, jobID, kind string, data []byte, secrets []string) (contract.Artifact, error) {
	data = []byte(process.Redact(string(data), secrets))
	a := contract.Artifact{ID: contract.ID(), RunID: runID, JobID: jobID, Kind: kind, Hash: contract.Hash(data), Size: int64(len(data))}
	a.Path = filepath.Join("artifacts", a.ID+".txt")
	return a, s.Fault.Do("file.artifact", func() error { return process.Atomic(filepath.Join(s.RunDir(runID), a.Path), data, 0600) })
}
func (s *Store) Register(ctx context.Context, a contract.Artifact) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = register(ctx, tx, a); err != nil {
		return err
	}
	return s.Fault.Do("db.register", tx.Commit)
}
func (s *Store) Artifact(ctx context.Context, id string) (contract.Artifact, []byte, error) {
	var a contract.Artifact
	var data []byte
	if err := s.DB.QueryRowContext(ctx, "SELECT data FROM artifacts WHERE id=?", id).Scan(&data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return a, nil, contract.Fail("not_found", "артефакт не найден")
		}
		return a, nil, err
	}
	if err := json.Unmarshal(data, &a); err != nil {
		return a, nil, err
	}
	root, err := os.OpenRoot(s.RunDir(a.RunID))
	if err != nil {
		return a, nil, err
	}
	defer root.Close()
	data, err = root.ReadFile(a.Path)
	if err != nil {
		return a, nil, err
	}
	if int64(len(data)) != a.Size || contract.Hash(data) != a.Hash {
		return a, nil, contract.Fail("evidence_stale", "повреждён артефакт "+id)
	}
	return a, data, nil
}
func (s *Store) Artifacts(ctx context.Context, runID string) ([]contract.Artifact, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT data FROM artifacts WHERE run_id=? ORDER BY rowid", runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []contract.Artifact{}
	for rows.Next() {
		var data []byte
		var a contract.Artifact
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &a); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, rows.Err()
}
func (s *Store) Snapshot(ctx context.Context) (contract.Snapshot, error) {
	return s.snapshot(ctx, false, "")
}

func (s *Store) DashboardSnapshot(ctx context.Context) (contract.Snapshot, error) {
	return s.snapshot(ctx, true, "")
}

func (s *Store) ProjectSnapshot(ctx context.Context, id string) (contract.Snapshot, error) {
	if id != "archive" && !contract.ValidID(id) {
		return contract.Snapshot{}, contract.Fail("invalid_input", "Неверный ID проекта.")
	}
	return s.snapshot(ctx, true, id)
}

func (s *Store) snapshot(ctx context.Context, includeStoppedReviews bool, projectID string) (contract.Snapshot, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contract.Snapshot{}, err
	}
	defer tx.Rollback()
	result := contract.Snapshot{Runs: []contract.Run{}, Batches: []contract.Batch{}}
	if err = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(sequence),0) FROM events").Scan(&result.Sequence); err != nil {
		return result, err
	}
	var scope map[string][]string
	if projectID != "" {
		scope, err = projectScope(ctx, tx, projectID, &result)
		if err != nil {
			return result, err
		}
	}
	for table, dest := range map[string]any{"runs": &result.Runs, "batches": &result.Batches} {
		query := "SELECT data FROM " + table
		var args []any
		if scope != nil {
			op := " IN "
			if projectID == "archive" {
				op = " NOT IN "
			}
			ids, err := json.Marshal(scope[table])
			if err != nil {
				return result, err
			}
			query += " WHERE id" + op + "(SELECT value FROM json_each(?))"
			args = append(args, string(ids))
		}
		rows, err := tx.QueryContext(ctx, query+" ORDER BY rowid DESC", args...)
		if err != nil {
			return result, err
		}
		var values []json.RawMessage
		for rows.Next() {
			var data []byte
			if err = rows.Scan(&data); err != nil {
				rows.Close()
				return result, err
			}
			values = append(values, data)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return result, err
		}
		if len(values) > 0 {
			data, _ := json.Marshal(values)
			if err = json.Unmarshal(data, dest); err != nil {
				return result, err
			}
		}
	}
	for i := range result.Runs {
		run := &result.Runs[i]
		run.Actions()
		if includeStoppedReviews {
			if err := readStoppedReviewSource(ctx, tx, run); err != nil {
				return result, err
			}
		}
	}
	return result, s.Fault.Do("db.snapshot", tx.Commit)
}

// Recover the review mode and round from when older feedback was recorded.
func readStoppedReviewSource(ctx context.Context, tx *sql.Tx, run *contract.Run) error {
	if run.Stop == nil || run.Stop.Category != "budget_exhausted" {
		return nil
	}
	switch run.Stop.Budget {
	case "plan_rounds", "code_rounds":
	default:
		return nil
	}
	var feedback struct {
		Round    int               `json:"review_round"`
		Findings []json.RawMessage `json:"findings"`
	}
	if err := json.Unmarshal([]byte(run.Feedback), &feedback); err != nil || feedback.Round != 0 || len(feedback.Findings) == 0 {
		return nil
	}

	var source contract.ReviewSource
	err := tx.QueryRowContext(ctx, `
		WITH history AS (
			SELECT sequence, kind, data,
				LAG(data) OVER (ORDER BY sequence) AS previous
			FROM events
			WHERE scope = ? AND revision <= ?
				AND kind IN ('run.created', 'run.changed', 'control.applied')
		)
		SELECT json_extract(previous, '$.phase'),
			COALESCE(CASE json_extract(previous, '$.phase')
				WHEN 'plan_review' THEN json_extract(previous, '$.plan_round')
				ELSE json_extract(previous, '$.code_round')
			END, 0),
			COALESCE(json_extract(data, '$.review_mode'), '')
		FROM history
		WHERE kind = 'run.changed'
			AND json_extract(previous, '$.phase') IN ('plan_review', 'code_review')
			AND json_extract(data, '$.phase') IN ('implement', 'plan', 'checks')
			AND json_extract(data, '$.feedback') = ?
		ORDER BY sequence DESC LIMIT 1`, run.ID, run.Revision, run.Feedback).
		Scan(&source.Stage, &source.Round, &source.Mode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		run.Stop.ReviewSource = &source
	}
	return err
}

func (s *Store) EventRange(ctx context.Context, scope string) (first, last int64, err error) {
	err = s.DB.QueryRowContext(ctx, "SELECT COALESCE(MIN(sequence),0),COALESCE(MAX(sequence),0) FROM events WHERE scope=?", scope).Scan(&first, &last)
	return
}

func (s *Store) Events(ctx context.Context, after int64, scope string, limit int) ([]contract.Event, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT sequence,scope,revision,kind,at,data FROM events WHERE sequence>? AND (?='' OR scope=?) ORDER BY sequence LIMIT ?", after, scope, scope, min(max(limit, 1), 1000))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []contract.Event{}
	for rows.Next() {
		e := contract.Event{SchemaVersion: 1}
		var scopeID string
		if err = rows.Scan(&e.Sequence, &scopeID, &e.Revision, &e.Type, &e.OccurredAt, &e.Data); err != nil {
			return nil, err
		}
		if strings.HasPrefix(e.Type, "project.") {
			e.ProjectID = strings.TrimPrefix(scopeID, "project:")
		} else if strings.HasPrefix(e.Type, "batch.") {
			e.BatchID = scopeID
		} else {
			e.RunID = scopeID
		}
		result = append(result, e)
	}
	return result, rows.Err()
}
func (s *Store) Historical(ctx context.Context, id string, sequence int64) (contract.Run, error) {
	var r contract.Run
	var first, last int64
	if err := s.DB.QueryRowContext(ctx, "SELECT COALESCE(MIN(sequence),0),COALESCE(MAX(sequence),0) FROM events WHERE scope=?", id).Scan(&first, &last); err != nil {
		return r, err
	}
	if sequence < first || sequence > last {
		return r, contract.Fail("invalid_input", "исторический срез вне доступного диапазона")
	}
	var data []byte
	err := s.DB.QueryRowContext(ctx, "SELECT data FROM events WHERE scope=? AND sequence<=? AND kind IN ('run.created','run.changed','control.applied') ORDER BY sequence DESC LIMIT 1", id, sequence).Scan(&data)
	if err != nil {
		return r, contract.Fail("invalid_input", "исторический срез вне доступного диапазона")
	}
	err = json.Unmarshal(data, &r)
	return r, err
}
func (s *Store) HistoricalJobs(ctx context.Context, id string, sequence int64) ([]contract.Job, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT data FROM events WHERE scope=? AND sequence<=? AND kind IN ('job.queued','job.started','job.finished') ORDER BY sequence", id, sequence)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]contract.Job{}
	order := []string{}
	for rows.Next() {
		var data []byte
		var job contract.Job
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &job); err != nil {
			return nil, err
		}
		if _, exists := byID[job.ID]; !exists {
			order = append(order, job.ID)
		}
		byID[job.ID] = job
	}
	result := make([]contract.Job, 0, len(order))
	for _, id := range order {
		result = append(result, byID[id])
	}
	return result, rows.Err()
}

func (s *Store) Jobs(ctx context.Context, id string) ([]contract.Job, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT data FROM jobs WHERE run_id=? ORDER BY rowid", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []contract.Job{}
	for rows.Next() {
		var data []byte
		var j contract.Job
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &j); err != nil {
			return nil, err
		}
		result = append(result, j)
	}
	return result, rows.Err()
}
func jobAllowed(r contract.Run, kind, role string) bool {
	if kind == "workspace_review" || role == "workspace_reviewer" {
		return kind == "workspace_review" && role == "workspace_reviewer" && r.Member != nil && r.Member.Lead && (r.Status == "workspace_local" || r.Status == "workspace_ci")
	}
	return r.Status == "running"
}
func (s *Store) Reserve(ctx context.Context, id, kind, role, target string, round int) (contract.Job, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contract.Job{}, err
	}
	defer tx.Rollback()
	r, err := readRun(ctx, tx, id)
	if err != nil {
		return contract.Job{}, err
	}
	if !jobAllowed(r, kind, role) {
		return contract.Job{}, context.Canceled
	}
	key := fmt.Sprintf("%s/%s/%s/%d", kind, role, target, round)
	var j contract.Job
	var data []byte
	err = tx.QueryRowContext(ctx, "SELECT data FROM jobs WHERE run_id=? AND logical_key=?", id, key).Scan(&data)
	if err == nil {
		if err = json.Unmarshal(data, &j); err != nil {
			return j, err
		}
		if j.Status == "succeeded" && j.Reusable {
			return j, nil
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		j = contract.Job{ID: contract.ID(), RunID: id, Kind: kind, Role: role, Target: target, Round: round, AttemptLimit: r.Profile.Limits.Attempts}
	} else {
		return j, err
	}
	if j.Attempts >= j.AttemptLimit {
		return j, &contract.Error{Code: "budget_exhausted", Message: "исчерпаны попытки работы", Details: j.ID}
	}
	j.Usage = nil
	j.FinishedAt = ""
	j.ArtifactID = ""
	j.Attempts++
	j.AttemptID = contract.ID()
	j.Status = "pending"
	j.Error = ""
	j.StartedAt = contract.Now()
	data, _ = json.Marshal(j)
	_, err = tx.ExecContext(ctx, "INSERT INTO jobs(id,run_id,logical_key,data) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", j.ID, id, key, data)
	if err != nil {
		return j, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO attempts(id,job_id,status,data) VALUES(?,?,?,?)", j.AttemptID, j.ID, "pending", data)
	if err != nil {
		return j, err
	}
	if err = event(ctx, tx, id, r.Revision, "job.queued", j); err != nil {
		return j, err
	}
	return j, s.Fault.Do("db.reserve", tx.Commit)
}
func (s *Store) StartJob(ctx context.Context, j contract.Job) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := readRun(ctx, tx, j.RunID)
	if err != nil {
		return err
	}
	if !jobAllowed(r, j.Kind, j.Role) {
		return context.Canceled
	}
	var data []byte
	if err = tx.QueryRowContext(ctx, "SELECT data FROM jobs WHERE id=?", j.ID).Scan(&data); err != nil {
		return err
	}
	var saved contract.Job
	if err = json.Unmarshal(data, &saved); err != nil {
		return err
	}
	if saved.AttemptID != j.AttemptID {
		return contract.Fail("revision_conflict", "попытка уже изменилась")
	}
	j.Status = "running"
	data, _ = json.Marshal(j)
	if _, err = tx.ExecContext(ctx, "UPDATE jobs SET data=? WHERE id=?", data, j.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE attempts SET status='running',data=? WHERE id=?", data, j.AttemptID); err != nil {
		return err
	}
	if err = event(ctx, tx, j.RunID, r.Revision, "job.started", j); err != nil {
		return err
	}
	return s.Fault.Do("db.startJob", tx.Commit)
}
func (s *Store) Finish(ctx context.Context, j contract.Job, a contract.Artifact, reusable bool, jobErr error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var data []byte
	if err = tx.QueryRowContext(ctx, "SELECT data FROM jobs WHERE id=?", j.ID).Scan(&data); err != nil {
		return err
	}
	var current contract.Job
	if err = json.Unmarshal(data, &current); err != nil {
		return err
	}
	if current.AttemptID != j.AttemptID {
		return contract.Fail("revision_conflict", "поздний результат прежней попытки")
	}
	j.Status = "succeeded"
	j.Reusable = reusable
	j.FinishedAt = contract.Now()
	if jobErr != nil {
		j.Status = "failed"
		j.Error = jobErr.Error()
	}
	if a.ID != "" {
		if err = register(ctx, tx, a); err != nil {
			return err
		}
		j.ArtifactID = a.ID
	}
	data, _ = json.Marshal(j)
	if _, err = tx.ExecContext(ctx, "UPDATE jobs SET data=? WHERE id=?", data, j.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE attempts SET status=?,data=? WHERE id=?", j.Status, data, j.AttemptID); err != nil {
		return err
	}
	if err = event(ctx, tx, j.RunID, 0, "job.finished", j); err != nil {
		return err
	}
	return s.Fault.Do("db.finishJob", tx.Commit)
}
func (s *Store) ExtendJob(ctx context.Context, tx *sql.Tx, runID, id string, amount int) error {
	var data []byte
	if err := tx.QueryRowContext(ctx, "SELECT data FROM jobs WHERE id=? AND run_id=?", id, runID).Scan(&data); err != nil {
		return err
	}
	var j contract.Job
	if err := json.Unmarshal(data, &j); err != nil {
		return err
	}
	j.AttemptLimit += amount
	data, _ = json.Marshal(j)
	_, err := tx.ExecContext(ctx, "UPDATE jobs SET data=? WHERE id=?", data, id)
	return err
}

// Do not discard artifacts on an ambiguous commit result. A retry can read
// the original operation receipt and must still find all frozen inputs.
func (s *Store) DiscardUncommitted(id string) {
	if id == "" {
		return
	}
	var exists bool
	if err := s.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM runs WHERE id=?)", id).Scan(&exists); err == nil && !exists {
		_ = os.RemoveAll(s.RunDir(id))
	}
}

func (s *Store) exec(ctx context.Context, point, query string, args ...any) error {
	return s.Fault.Do(point, func() error {
		_, err := s.DB.ExecContext(ctx, query, args...)
		return err
	})
}
