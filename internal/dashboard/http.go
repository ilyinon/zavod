package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/process"
	"reviewloop/internal/review"
	"reviewloop/web"
)

type Server struct {
	Service *control.Service
	Token   string
	URL     string
}
type unixTransportKey struct{}

func (s *Server) RPCHandler() http.Handler {
	handler := s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), unixTransportKey{}, true)
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.modelRoutes(mux)
	s.projectRoutes(mux)
	mux.HandleFunc("GET /api/v1/bootstrap", func(w http.ResponseWriter, r *http.Request) {
		respond(w, map[string]string{"token": s.Token, "url": s.URL}, nil)
	})
	mux.HandleFunc("GET /api/v1/snapshot", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.Service.Store.DashboardSnapshot(r.Context())
		respond(w, value, err)
	})
	mux.HandleFunc("GET /api/v1/runs", s.list)
	mux.HandleFunc("POST /api/v1/runs", func(w http.ResponseWriter, r *http.Request) {
		var input contract.CreateRun
		if !decode(w, r, &input) {
			return
		}
		result, err := s.Service.Create(r.Context(), input)
		respond(w, result, err)
	})
	mux.HandleFunc("GET /api/v1/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		result, err := s.Service.Store.Get(r.Context(), r.PathValue("id"))
		if r.URL.Query().Has("at_sequence") {
			sequence, parseErr := strconv.ParseInt(r.URL.Query().Get("at_sequence"), 10, 64)
			if parseErr != nil {
				respond(w, nil, contract.Fail("invalid_input", "неверный at_sequence"))
				return
			}
			result, err = s.Service.Store.Historical(r.Context(), r.PathValue("id"), sequence)
		}
		respond(w, result, err)
	})
	mux.HandleFunc("POST /api/v1/runs/{id}/actions", func(w http.ResponseWriter, r *http.Request) {
		var action contract.Action
		if !decode(w, r, &action) {
			return
		}
		result, err := s.Service.Action(r.Context(), r.PathValue("id"), action)
		respond(w, result, err)
	})
	mux.HandleFunc("GET /api/v1/runs/{id}/memory", func(w http.ResponseWriter, r *http.Request) {
		run, err := s.Service.Store.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			respond(w, nil, err)
			return
		}
		facts, err := s.Service.Store.Recall(r.Context(), run, run.Task)
		respond(w, facts, err)
	})
	mux.HandleFunc("GET /api/v1/runs/{id}/jira-outbox", func(w http.ResponseWriter, r *http.Request) {
		status, err := s.Service.Store.JiraStatus(r.Context(), r.PathValue("id"))
		respond(w, status, err)
	})
	mux.HandleFunc("GET /api/v1/runs/{id}/metrics", func(w http.ResponseWriter, r *http.Request) {
		metrics, err := s.Service.Store.Metrics(r.Context(), r.PathValue("id"))
		respond(w, metrics, err)
	})
	mux.HandleFunc("GET /api/v1/runs/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		result, err := s.Service.Store.Jobs(r.Context(), r.PathValue("id"))
		if r.URL.Query().Has("at_sequence") {
			sequence, parseErr := strconv.ParseInt(r.URL.Query().Get("at_sequence"), 10, 64)
			if parseErr != nil {
				respond(w, nil, contract.Fail("invalid_input", "неверный at_sequence"))
				return
			}
			result, err = s.Service.Store.HistoricalJobs(r.Context(), r.PathValue("id"), sequence)
		}
		respond(w, result, err)
	})
	mux.HandleFunc("GET /api/v1/runs/{id}/jobs/{job}/log", s.liveLog)
	mux.HandleFunc("GET /api/v1/runs/{id}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		result, err := s.Service.Store.Artifacts(r.Context(), r.PathValue("id"))
		respond(w, result, err)
	})
	mux.HandleFunc("GET /api/v1/artifacts/{id}", s.artifact)
	mux.HandleFunc("GET /api/v1/runs/{id}/graph", s.graph)
	mux.HandleFunc("GET /api/v1/runs/{id}/history", s.history)
	mux.HandleFunc("GET /api/v1/events", s.events)
	mux.HandleFunc("POST /api/v1/workspaces", func(w http.ResponseWriter, r *http.Request) {
		var input contract.WorkspaceRequest
		if !decode(w, r, &input) {
			return
		}
		receipt, err := s.Service.CreateWorkspace(r.Context(), input)
		respond(w, receipt, err)
	})
	mux.HandleFunc("GET /api/v1/workspaces/{id}", func(w http.ResponseWriter, r *http.Request) {
		b, runs, err := s.Service.Store.Workspace(r.Context(), r.PathValue("id"))
		respond(w, map[string]any{"batch": b, "runs": runs}, err)
	})
	mux.HandleFunc("GET /api/v1/batches", func(w http.ResponseWriter, r *http.Request) {
		result, err := s.Service.Store.Snapshot(r.Context())
		respond(w, result.Batches, err)
	})
	mux.HandleFunc("POST /api/v1/batches", func(w http.ResponseWriter, r *http.Request) {
		var input contract.BatchRequest
		if !decode(w, r, &input) {
			return
		}
		result, err := s.Service.CreateBatch(r.Context(), input)
		respond(w, result, err)
	})
	mux.HandleFunc("GET /api/v1/batches/{id}", func(w http.ResponseWriter, r *http.Request) {
		result, err := s.Service.Store.Snapshot(r.Context())
		if err != nil {
			respond(w, nil, err)
			return
		}
		for _, b := range result.Batches {
			if b.ID == r.PathValue("id") {
				respond(w, b, nil)
				return
			}
		}
		respond(w, nil, contract.Fail("not_found", "batch не найден"))
	})
	mux.HandleFunc("POST /api/v1/batches/{id}/actions", func(w http.ResponseWriter, r *http.Request) {
		var action contract.Action
		if !decode(w, r, &action) {
			return
		}
		result, err := s.Service.Store.ApplyBatch(r.Context(), r.PathValue("id"), action)
		respond(w, result, err)
	})
	assets, _ := fs.Sub(web.Assets, "dist")
	mux.Handle("/", http.FileServerFS(assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if trusted, _ := r.Context().Value(unixTransportKey{}).(bool); !trusted {
			expected := strings.TrimPrefix(s.URL, "http://")
			if r.Host != expected {
				http.Error(w, "неверный Host", http.StatusForbidden)
				return
			}
			origin := r.Header.Get("Origin")
			if origin != "" && origin != s.URL {
				http.Error(w, "неверный Origin", http.StatusForbidden)
				return
			}
			if r.Method != "GET" && r.Method != "HEAD" {
				if origin != s.URL || r.Header.Get("X-ReviewLoop-Token") != s.Token {
					http.Error(w, "неверная UI-сессия", http.StatusForbidden)
					return
				}
			}
		}
		mux.ServeHTTP(w, r)
	})
}
func (s *Server) liveLog(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.Service.Store.Jobs(r.Context(), r.PathValue("id"))
	if err != nil {
		respond(w, nil, err)
		return
	}
	for _, job := range jobs {
		if job.ID != r.PathValue("job") {
			continue
		}
		root, err := os.OpenRoot(s.Service.Store.RunDir(job.RunID))
		if err != nil {
			respond(w, nil, err)
			return
		}
		defer root.Close()
		file, err := root.Open(filepath.Join("execution", job.AttemptID+".json.log"))
		if os.IsNotExist(err) {
			respond(w, map[string]any{"content": "", "size": 0, "partial": true, "next_cursor": ""}, nil)
			return
		}
		if err != nil {
			respond(w, nil, err)
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			respond(w, nil, err)
			return
		}
		offset := max(int64(0), info.Size()-(64<<10))
		if _, err = file.Seek(offset, io.SeekStart); err != nil {
			respond(w, nil, err)
			return
		}
		data, err := io.ReadAll(io.LimitReader(file, 64<<10))
		respond(w, map[string]any{"content": string(data), "size": info.Size(), "partial": true, "next_cursor": "", "updated_at": info.ModTime().UTC().Format(time.RFC3339Nano)}, err)
		return
	}
	respond(w, nil, contract.Fail("not_found", "работа не найдена"))
}
func decode(w http.ResponseWriter, r *http.Request, target any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err == nil {
		err = contract.Decode(data, target)
	}
	if err != nil {
		respond(w, nil, contract.Fail("invalid_input", err.Error()))
		return false
	}
	return true
}
func respond(w http.ResponseWriter, value any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		var typed *contract.Error
		if !errors.As(err, &typed) {
			typed = &contract.Error{Code: "internal_error", Message: err.Error()}
		}
		status := http.StatusBadRequest
		switch typed.Code {
		case "not_found":
			status = 404
		case "revision_conflict", "invalid_transition", "evidence_stale":
			status = 409
		case "internal_error":
			status = 500
		case "provider_unavailable":
			status = 503
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(typed)
		return
	}
	_ = json.NewEncoder(w).Encode(value)
}
func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	snapshot, err := s.Service.Store.Snapshot(r.Context())
	if err != nil {
		respond(w, nil, err)
		return
	}
	items := []contract.Run{}
	offset, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 200)
	for _, item := range snapshot.Runs {
		if status := r.URL.Query().Get("status"); status != "" && item.Status != status {
			continue
		}
		if key := r.URL.Query().Get("key"); key != "" && !strings.Contains(item.Key, key) {
			continue
		}
		if repo := r.URL.Query().Get("repo"); repo != "" && !strings.Contains(item.Repo, repo) {
			continue
		}
		items = append(items, item)
	}
	offset = min(max(0, offset), len(items))
	end := min(len(items), offset+limit)
	next := ""
	if end < len(items) {
		next = strconv.Itoa(end)
	}
	respond(w, map[string]any{"items": items[offset:end], "next_cursor": next}, nil)
}
func (s *Server) artifact(w http.ResponseWriter, r *http.Request) {
	a, data, err := s.Service.Store.Artifact(r.Context(), r.PathValue("id"))
	if err != nil {
		respond(w, nil, err)
		return
	}
	view := r.URL.Query().Get("view")
	if view == "check" || view == "check_output" {
		var report struct {
			RunID     string           `json:"run_id"`
			Command   contract.Command `json:"command"`
			Candidate string           `json:"candidate_sha"`
			Result    process.Result   `json:"result"`
		}
		if !strings.HasPrefix(a.Kind, "check:") || json.Unmarshal(data, &report) != nil || len(report.Command.Argv) == 0 {
			respond(w, nil, contract.Fail("invalid_input", "артефакт не содержит результата проверки"))
			return
		}
		if view == "check" {
			report.RunID = a.RunID
			report.Result.Output = ""
			respond(w, report, nil)
			return
		}
		data = []byte(report.Result.Output)
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	if start < 0 || start > len(data) {
		respond(w, nil, contract.Fail("invalid_input", "cursor вне артефакта"))
		return
	}
	end := min(len(data), start+(64<<10))
	if view == "check_output" {
		for end < len(data) && end > start && !utf8.RuneStart(data[end]) {
			end--
		}
	}
	next := ""
	if end < len(data) {
		next = strconv.Itoa(end)
	}
	respond(w, map[string]any{"artifact": a, "content": string(data[start:end]), "next_cursor": next, "partial": end < len(data), "size": len(data)}, nil)
}
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		after, _ = strconv.ParseInt(last, 10, 64)
	}
	if after < 0 {
		respond(w, nil, contract.Fail("invalid_input", "отрицательный cursor"))
		return
	}
	if r.URL.Query().Get("once") == "1" {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 1000
		}
		events, err := s.Service.Store.Events(r.Context(), after, r.URL.Query().Get("scope"), limit)
		respond(w, events, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "stream unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = io.WriteString(w, ": connected\n\n")
	flusher.Flush()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		events, err := s.Service.Store.Events(r.Context(), after, r.URL.Query().Get("scope"), 200)
		if err != nil {
			return
		}
		if len(events) > 0 {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
			for _, event := range events {
				data, _ := json.Marshal(event)
				if _, err = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.Sequence, data); err != nil {
					return
				}
				after = event.Sequence
			}
			flusher.Flush()
			_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		}
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
			_, err = io.WriteString(w, ": heartbeat\n\n")
			if err != nil {
				return
			}
			flusher.Flush()
			_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		case <-ticker.C:
		}
	}
}
func (s *Server) graph(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	current, err := s.Service.Store.Get(r.Context(), id)
	if err != nil {
		respond(w, nil, err)
		return
	}
	sequence, err := strconv.ParseInt(r.URL.Query().Get("at_sequence"), 10, 64)
	if r.URL.Query().Has("at_sequence") {
		if err != nil {
			respond(w, nil, contract.Fail("invalid_input", "неверный at_sequence"))
			return
		}
		current, err = s.Service.Store.Historical(r.Context(), id, sequence)
		if err != nil {
			respond(w, nil, err)
			return
		}
	}
	nodes := []map[string]any{}
	edges := []map[string]string{}
	stages := []string{"prepare", "plan", "plan_review", "implement", "checks", "code_review", "publish", "await_ci", "verify_delivery"}
	active := 0
	for i, stage := range stages {
		if stage == current.Phase {
			active = i
		}
	}
	for i, stage := range stages {
		status := "pending"
		if i < active {
			status = "succeeded"
		}
		if i == active {
			status = current.Status
		}
		node := map[string]any{"id": stage, "kind": "stage", "stage": stage, "label": stage, "status": status, "artifact_ids": []string{}}
		if stage == "prepare" {
			node["workspace_path"] = filepath.Join(s.Service.Store.RunDir(current.ID), "work")
		}
		if stage == current.Phase {
			switch stage {
			case "plan_review":
				node["round"] = current.PlanRound
			case "code_review":
				node["round"] = current.CodeRound
			}
		}
		nodes = append(nodes, node)
		if i > 0 {
			edges = append(edges, map[string]string{"id": stages[i-1] + "-" + stage, "source": stages[i-1], "target": stage, "kind": "flow"})
		}
	}
	jobs, err := s.Service.Store.Jobs(r.Context(), id)
	if r.URL.Query().Has("at_sequence") {
		jobs, err = s.Service.Store.HistoricalJobs(r.Context(), id, sequence)
	}
	if err != nil {
		respond(w, nil, err)
		return
	}
	latestReview := map[string]int{"plan_review": current.PlanRound, "code_review": current.CodeRound}
	for _, job := range jobs {
		if round, isReview := latestReview[job.Kind]; isReview && job.Round > round {
			latestReview[job.Kind] = job.Round
		}
	}
	for _, job := range jobs {
		node := map[string]any{"id": job.ID, "kind": "job", "stage": job.Kind, "label": job.Role, "status": job.Status, "job_id": job.ID, "attempt_id": job.AttemptID, "target": job.Target, "round": job.Round, "started_at": job.StartedAt, "artifact_ids": []string{job.ArtifactID}}
		if job.Status == "succeeded" && job.ArtifactID != "" {
			switch job.Role {
			case "author":
				if title, summary := s.authorResultText(r.Context(), current.Key, job); title != "" || summary != "" {
					node["job_title"], node["job_summary"] = title, summary
				}
			case "planner":
				if outcome, summary, plan, blockers := s.plannerResult(r.Context(), current, job); outcome != "" {
					node["job_outcome"], node["job_summary"], node["job_plan"], node["job_blockers"] = outcome, summary, plan, blockers
				}
			}
			if round, isReview := latestReview[job.Kind]; isReview && job.Round == round && job.Role != "test_generator" {
				if report := s.reviewReport(r.Context(), job); report != nil {
					node["job_review"] = report
				}
			}
		}
		nodes = append(nodes, node)
		edges = append(edges, map[string]string{"id": job.Kind + "-" + job.ID, "source": job.Kind, "target": job.ID, "kind": "review_of"})
	}
	for _, finding := range current.Findings {
		nodes = append(nodes, map[string]any{"id": finding.ID, "kind": "finding", "stage": current.Phase, "label": finding.Title, "status": finding.Severity, "finding_id": finding.ID, "artifact_ids": []string{}})
		edges = append(edges, map[string]string{"id": "finding-" + finding.ID, "source": current.Phase, "target": finding.ID, "kind": "review_of"})
	}
	for _, decision := range current.Decisions {
		nodeID := "decision-" + decision.FindingID
		nodes = append(nodes, map[string]any{"id": nodeID, "kind": "decision", "stage": current.Phase, "label": decision.Verdict, "status": decision.Verdict, "finding_id": decision.FindingID, "artifact_ids": []string{}})
		edges = append(edges, map[string]string{"id": "decides-" + decision.FindingID, "source": decision.FindingID, "target": nodeID, "kind": "confirms"})
	}
	for _, kind := range []string{"plan", "human_plan", "checks", "code", "publication"} {
		gate, exists := current.Gates[kind]
		if !exists {
			continue
		}
		stage := kind
		switch kind {
		case "plan", "human_plan":
			stage = "plan_review"
		case "code":
			stage = "code_review"
		case "publication":
			stage = "verify_delivery"
		}
		nodeID := "gate-" + kind
		nodes = append(nodes, map[string]any{"id": nodeID, "kind": "gate", "stage": stage, "label": kind + " gate", "status": "succeeded", "target": gate.Target, "artifact_ids": gate.Artifacts})
		edges = append(edges, map[string]string{"id": "confirms-" + kind, "source": nodeID, "target": stage, "kind": "confirms"})
	}
	first, last, err := s.Service.Store.EventRange(r.Context(), id)
	if err != nil {
		respond(w, nil, err)
		return
	}
	if !r.URL.Query().Has("at_sequence") {
		sequence = last
	}
	respond(w, map[string]any{"run_id": id, "revision": current.Revision, "target_version": current.InputVersion, "sequence": sequence, "history_range": map[string]int64{"first": first, "last": last}, "nodes": nodes, "edges": edges}, nil)
}

func (s *Server) readJobResult(ctx context.Context, job contract.Job, result any) bool {
	artifact, data, err := s.Service.Store.Artifact(ctx, job.ArtifactID)
	if err != nil || artifact.Kind != "result" || artifact.RunID != job.RunID || artifact.JobID != job.ID {
		return false
	}
	return json.Unmarshal(data, result) == nil
}

type reviewReport struct {
	Checks     []review.Check        `json:"checks,omitempty"`
	Assessment string                `json:"assessment,omitempty"`
	Findings   []reviewReportFinding `json:"findings,omitempty"`
	Verdicts   map[string]int        `json:"verdicts,omitempty"`
}

type reviewReportFinding struct {
	Title    string `json:"title"`
	Location string `json:"location"`
}

func (s *Server) reviewReport(ctx context.Context, job contract.Job) *reviewReport {
	var result struct {
		Checks     []review.Check        `json:"checks"`
		Assessment string                `json:"assessment"`
		Findings   []reviewReportFinding `json:"findings"`
		Decisions  []contract.Decision   `json:"decisions"`
	}
	if !s.readJobResult(ctx, job, &result) {
		return nil
	}
	report := &reviewReport{Checks: result.Checks, Assessment: previewText(result.Assessment, 1000), Findings: result.Findings}
	if job.Role == "adjudicator" {
		report.Verdicts = make(map[string]int)
		for _, decision := range result.Decisions {
			report.Verdicts[decision.Verdict]++
		}
	}
	return report
}

func (s *Server) plannerResult(ctx context.Context, run contract.Run, job contract.Job) (outcome, summary, plan string, blockers []string) {
	var result struct {
		Plan     string   `json:"plan_markdown"`
		Blockers []string `json:"blockers"`
	}
	if !s.readJobResult(ctx, job, &result) {
		return "", "", "", nil
	}
	plan = previewText(result.Plan, 8000)
	if len(result.Blockers) > 0 {
		for _, blocker := range result.Blockers {
			blockers = append(blockers, previewText(blocker, 1200))
		}
		return "clarification_required", previewText(blockers[0], 350), plan, blockers
	}
	if plan == "" {
		return "", "", "", nil
	}
	outcome = "plan_prepared"
	if _, accepted := run.Gates["plan"]; accepted && run.PlanVersion == contract.Digest([]string{run.InputVersion, result.Plan}) {
		outcome = "plan_review_passed"
	}
	for _, line := range strings.Split(plan, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			summary = previewText(line, 350)
			break
		}
	}
	return outcome, summary, plan, nil
}

func (s *Server) authorResultText(ctx context.Context, taskKey string, job contract.Job) (title, summary string) {
	var result struct {
		CommitMessage string `json:"commit_message"`
		Summary       string `json:"summary"`
	}
	if !s.readJobResult(ctx, job, &result) {
		return "", ""
	}
	subject, _, _ := strings.Cut(result.CommitMessage, "\n")
	subject = strings.TrimSpace(subject)
	if rest, ok := strings.CutPrefix(subject, taskKey); ok {
		if clean := strings.TrimLeft(rest, " \t:—–-"); clean != rest && clean != "" {
			subject = clean
		}
	}
	return previewText(subject, 160), previewText(result.Summary, 1000)
}

func previewText(value string, length int) string {
	value = strings.TrimSpace(value)
	count := 0
	for i := range value {
		if count == length {
			return value[:i] + "…"
		}
		count++
	}
	return value
}

func Shutdown(ctx context.Context, servers ...*http.Server) {
	for _, server := range servers {
		_ = server.Shutdown(ctx)
	}
}
