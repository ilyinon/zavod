package run

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"reviewloop/internal/contract"
)

// parseNumstat expects --no-renames -z. Paths can contain tabs and newlines.
func parseNumstat(raw, sha string) (*contract.DiffStats, string, error) {
	stats := &contract.DiffStats{SHA: sha}
	var paths strings.Builder
	for raw != "" {
		record, rest, ok := strings.Cut(raw, "\x00")
		parts := strings.SplitN(record, "\t", 3)
		if !ok || len(parts) != 3 || parts[2] == "" {
			return nil, "", fmt.Errorf("invalid git numstat record")
		}
		raw = rest
		stats.Files++
		if paths.Len() < 500 {
			if paths.Len() > 0 {
				paths.WriteString(", ")
			}
			paths.WriteString(parts[2])
		}
		if parts[0] == "-" && parts[1] == "-" {
			stats.Binary++
			continue
		}
		add, err1 := strconv.Atoi(parts[0])
		del, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil || add < 0 || del < 0 {
			return nil, "", fmt.Errorf("invalid git numstat count")
		}
		stats.Additions += add
		stats.Deletions += del
	}
	return stats, fmt.Sprintf("%.500s", paths.String()), nil
}

// Keep the author's untrusted text local. Only the controller reports gates.
func (e *Engine) mrDraft(ctx context.Context, r contract.Run) (contract.Artifact, error) {
	a, data, err := e.Store.Artifact(ctx, r.AuthorArtifact)
	if err != nil {
		return contract.Artifact{}, err
	}
	var result struct {
		Summary string `json:"summary"`
	}
	if a.RunID != r.ID || json.Unmarshal(data, &result) != nil || r.Gates["checks"].SHA != r.CandidateSHA || r.Gates["code"].SHA != r.CandidateSHA {
		return contract.Artifact{}, contract.Fail("evidence_stale", "Не подтверждена версия для описания MR")
	}
	var checks []string
	for _, id := range r.Gates["checks"].Artifacts {
		a, _, err := e.Store.Artifact(ctx, id)
		if err != nil {
			return contract.Artifact{}, err
		}
		if name, ok := strings.CutPrefix(a.Kind, "check:"); ok {
			checks = append(checks, name)
		}
	}
	ci := "результат не подтверждён"
	if p := r.Publication; r.Publish && p != nil && p.Ready && p.CandidateSHA == r.CandidateSHA && p.PipelineID > 0 {
		ci = fmt.Sprintf("обязательные задания прошли в pipeline %d", p.PipelineID)
	}
	label := "GitLab CI"
	if r.Profile.GitHub != nil {
		label = "GitHub Actions"
		if r.Publication != nil && r.Publication.Ready && r.Publication.Outcome == "passed" {
			ci = "обязательные задания прошли"
		}
	}
	if g := r.Profile.Forge(); g != nil && g.SkipCI {
		ci = "отключено профилем"
	}
	text := fmt.Sprintf("## Изменения по оценке автора\n\n%.4000s\n\n## Проверки для %s\n\n- Ревью кода пройдено\n- Обязательные проверки пройдены (%s)\n- %s — %s\n", strings.TrimSpace(result.Summary), r.CandidateSHA, strings.Join(checks, ", "), label, ci)
	return e.Store.File(r.ID, "", "mr_description", []byte(text), e.secrets(r))
}
