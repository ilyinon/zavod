package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"reviewloop/internal/workspace"
	"strings"
	"time"

	"reviewloop/internal/contract"
)

type Fact struct {
	Dependencies map[string]string `json:"dependencies,omitempty"`
	Environment  string            `json:"environment,omitempty"`
	Kind         string            `json:"kind"`
	Text         string            `json:"text"`
	Source       string            `json:"run_id"`
	SHA          string            `json:"sha"`
	Evidence     []string          `json:"evidence"`
	Observed     string            `json:"observed_at"`
}

// Do not carry facts across repositories or provider configurations.
func scope(r contract.Run) string { return contract.Digest([]any{r.Repo, r.Profile.Connections}) }

func saveFact(ctx context.Context, tx *sql.Tx, r contract.Run, f Fact) error {
	if r.Profile.DisableMemory || r.Repo == "" {
		return nil
	}
	if r.Status != "verified_local" && r.Status != "delivered" && r.Status != "already_fixed" {
		return contract.Fail("invalid_transition", "Память требует проверенного результата")
	}
	if len(f.Evidence) == 0 || r.Gates["checks"].SHA != r.CandidateSHA || r.Gates["code"].SHA != r.CandidateSHA {
		return contract.Fail("evidence_stale", "Память требует актуальных проверок и ревью")
	}
	if f.Kind == "environment" {
		f.Environment = contract.Digest([]any{r.Profile.Execution, r.Profile.Checks})
	}
	f.Source = r.ID
	f.SHA = r.CandidateSHA
	f.Observed = contract.Now()
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	key := contract.Digest([]string{scope(r), f.Kind, f.Text})
	if _, err = tx.ExecContext(ctx, "DELETE FROM memory_fts WHERE rowid=(SELECT rowid FROM memory WHERE key=?)", key); err != nil {
		return err
	}
	var id int64
	if err = tx.QueryRowContext(ctx, `INSERT INTO memory(key,scope,data,created) VALUES(?,?,?,?)
 ON CONFLICT(key) DO UPDATE SET data=excluded.data,created=excluded.created RETURNING rowid`, key, scope(r), data, time.Now().Unix()).Scan(&id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO memory_fts(rowid,body) VALUES(?,?)", id, f.Text)
	return err
}

func (s *Store) Complete(ctx context.Context, id string, fn func(*contract.Run) error, facts []Fact, artifacts ...contract.Artifact) error {
	return s.update(ctx, id, "db.complete", fn, func(ctx context.Context, tx *sql.Tx, r contract.Run) error {
		if err := scheduleDeliveryScan(ctx, tx, r); err != nil {
			return err
		}
		for _, a := range artifacts {
			if a.RunID != id {
				return contract.Fail("invalid_input", "Артефакт другого запуска")
			}
			if err := register(ctx, tx, a); err != nil {
				return err
			}
		}
		for _, f := range facts {
			if f.Kind == "failure" && r.Status == "delivered" {
				f.Evidence = append(f.Evidence, r.Gates["publication"].Artifacts...)
			}
			if err := saveFact(ctx, tx, r, f); err != nil {
				return err
			}
		}
		return nil
	})
}

func objectID(ctx context.Context, dir, sha, path string) (string, error) {
	if !filepath.IsLocal(path) || filepath.Clean(path) != path || path == "." || len(path) > 512 || strings.ContainsAny(path, "\r\n\x00") {
		return "", contract.Fail("invalid_input", "invalid dependency path")
	}
	id, err := workspace.Git(ctx, dir, "rev-parse", "--verify", "--end-of-options", sha+":"+path)
	if err != nil {
		return "", contract.Fail("invalid_input", "dependency unavailable")
	}
	return id, nil
}
func CurrentFact(ctx context.Context, r contract.Run, f Fact) bool {
	if f.Kind == "environment" && f.Environment != contract.Digest([]any{r.Profile.Execution, r.Profile.Checks}) {
		return false
	}
	if f.SHA == r.BaseSHA {
		return true
	}
	if len(f.Dependencies) == 0 {
		return f.Kind == "failure" || f.Kind == "operator" || f.Kind == "project"
	}
	for path, oid := range f.Dependencies {
		id, err := objectID(ctx, r.Repo, r.BaseSHA, path)
		if err != nil || id != oid {
			return false
		}
	}
	return true
}

func (s *Store) Remember(ctx context.Context, tx *sql.Tx, r contract.Run, kind string, paths []string, text string) error {
	switch kind {
	case "":
		kind = "operator"
	case "operator", "architecture", "invariant", "test_strategy", "review_pattern", "failure", "environment":
	default:
		return contract.Fail("invalid_input", "unknown memory kind")
	}
	if len(paths) > 8 {
		return contract.Fail("invalid_input", "limit dependencies to eight paths")
	}
	deps := map[string]string{}
	for _, path := range paths {
		id, err := objectID(ctx, filepath.Join(s.RunDir(r.ID), "work"), r.CandidateSHA, path)
		if err != nil {
			return err
		}
		deps[path] = id
	}
	text = strings.TrimSpace(text)
	if r.Profile.DisableMemory || len(text) < 8 || len(text) > 1024 {
		return contract.Fail("invalid_input", "Память выключена или длина записи вне 8–1024 байт")
	}
	return saveFact(ctx, tx, r, Fact{Kind: kind, Dependencies: deps, Text: text, Evidence: r.Gates["code"].Artifacts})
}

var terms = regexp.MustCompile(`[\pL\pN_]{3,48}`)

func (s *Store) Recall(ctx context.Context, r contract.Run, query string) ([]Fact, error) {
	out := []Fact{}
	if r.Profile.DisableMemory {
		return out, nil
	}
	args := []any{scope(r), time.Now().AddDate(0, 0, -90).Unix()}
	sqlText := "SELECT m.data FROM memory m WHERE m.scope=? AND m.created>=? "
	var words []string
	for _, word := range terms.FindAllString(query, 24) {
		words = append(words, fmt.Sprintf("%q", word))
	}
	if r.Profile.MatchMemory {
		if len(words) == 0 {
			return out, nil
		}
		sqlText += "AND m.rowid IN (SELECT rowid FROM memory_fts WHERE memory_fts MATCH ?) ORDER BY "
		args = append(args, strings.Join(words, " OR "))
	} else if len(words) > 0 {
		sqlText += "ORDER BY m.rowid IN (SELECT rowid FROM memory_fts WHERE memory_fts MATCH ?) DESC, "
		args = append(args, strings.Join(words, " OR "))
	} else {
		sqlText += "ORDER BY "
	}
	sqlText += "m.created DESC,m.rowid DESC LIMIT 64"
	rows, err := s.DB.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var f Fact
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	// The DB has a single connection. Exhaust the cursor before reading evidence.
	valid := out[:0]
	for _, f := range out {
		if len(valid) == 8 {
			break
		}
		if !CurrentFact(ctx, r, f) {
			continue
		}
		ok := len(f.Evidence) > 0
		for _, id := range f.Evidence {
			a, _, e := s.Artifact(ctx, id)
			if e != nil || a.RunID != f.Source {
				ok = false
				break
			}
		}
		if ok {
			valid = append(valid, f)
		}
	}
	return valid, ctx.Err()
}
