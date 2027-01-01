package run

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/regression"
	"reviewloop/internal/review"
)

// Only a named failing assertion is reproduction evidence. Compilation,
// infrastructure failures and passing probes never disprove a finding.
type probeReport struct {
	BaseSHA        string `json:"base_sha,omitempty"`
	FindingID      string `json:"finding_id"`
	Source         string `json:"source"`
	Package        string `json:"package"`
	Base, Head     regression.Result
	SourceArtifact string `json:"source_artifact"`
}
type probeSet struct {
	reports  map[string]probeReport
	evidence map[string]string
}

func (e *Engine) probes(ctx context.Context, r contract.Run, root, target string, round int, findings []contract.Finding, signals review.Signals) (probeSet, error) {
	ps := probeSet{map[string]probeReport{}, map[string]string{}}
	if r.Phase != "code_review" || r.Profile.RegressionImage == "" {
		return ps, nil
	}
	for _, f := range findings {
		file, _, _ := strings.Cut(f.Location, ":")
		if f.Severity != "major" || !strings.HasPrefix(file, "head/") || !strings.HasSuffix(file, ".go") {
			continue
		}
		pkg := path.Dir(strings.TrimPrefix(file, "head/"))
		data, _ := json.Marshal(f)
		instruction := "For package directory " + pkg + ", return a complete file with imports and only TestReviewLoopRegression. On contract violation call t.Fatal or t.Fatalf directly with REVIEWLOOP_EXPECTED in the first string literal. Never skip. If infeasible, return applicable=false with empty source and explain why in reason. Finding: " + string(data)
		signals.Paths = []string{file}
		result, sourceID, err := e.jobWith(ctx, r, "test_generator", contract.Digest([]string{target, f.ID, "probe-v1"}), round, instruction, jobPolicy{signals: signals})
		if err != nil {
			return ps, err
		}
		if !result["applicable"].(bool) {
			continue
		}
		source := result["source"].(string)
		if process.Redact(source, e.secrets(r)) != source {
			return ps, fmt.Errorf("generated probe contains protected values")
		}
		report := probeReport{FindingID: f.ID, Package: pkg, Source: source, SourceArtifact: sourceID}
		report.Head, err = regression.Execute(ctx, r.Profile.RegressionImage, filepath.Join(root, "head"), pkg, source)
		if err != nil {
			return ps, err
		}
		report.Base, err = regression.Execute(ctx, r.Profile.RegressionImage, filepath.Join(root, "base"), pkg, source)
		if err != nil {
			return ps, err
		}
		report.Head.Detail = process.Redact(report.Head.Detail, e.secrets(r))
		report.Base.Detail = process.Redact(report.Base.Detail, e.secrets(r))
		reportData, _ := json.Marshal(report)
		a, err := e.Store.File(r.ID, "", "regression_result", reportData, e.secrets(r))
		if err != nil {
			return ps, err
		}
		if err = e.Store.Register(ctx, a); err != nil {
			return ps, err
		}
		ps.reports[f.ID] = report
		ps.evidence[f.ID] = a.ID
	}
	return ps, nil
}

func (ps probeSet) validate(data []byte) error {
	var v struct {
		Decisions []contract.Decision `json:"decisions"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	for _, d := range v.Decisions {
		if d.Level == "reproduced" && ps.reports[d.FindingID].Head.State != "failed" {
			return fmt.Errorf("нет воспроизведения для %s", d.FindingID)
		}
	}
	return nil
}

func (e *Engine) recheck(ctx context.Context, r contract.Run) ([]string, error) {
	if len(r.Probes) == 0 {
		return nil, nil
	}
	root, _, err := e.reviewContext(ctx, r, false)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	var ids []string
	for _, probe := range r.Probes {
		a, data, err := e.Store.Artifact(ctx, probe.Artifact)
		if err != nil {
			return nil, err
		}
		var report probeReport
		if a.RunID != r.ID || a.Kind != "regression_result" || json.Unmarshal(data, &report) != nil || (report.Head.State != "failed" && !(probe.Artifact == r.RegressionProof && report.BaseSHA == r.BaseSHA && report.Base.State == "failed")) || report.FindingID != probe.FindingID {
			return nil, contract.Fail("evidence_stale", "неверный артефакт теста")
		}
		res, err := regression.Execute(ctx, r.Profile.RegressionImage, filepath.Join(root, "head"), report.Package, report.Source)
		if err != nil {
			return nil, err
		}
		result, _ := json.Marshal(map[string]any{"source": probe.Artifact, "candidate_sha": r.CandidateSHA, "result": res})
		proof, err := e.Store.File(r.ID, "", "regression_recheck", result, e.secrets(r))
		if err != nil {
			return nil, err
		}
		if err = e.Store.Register(ctx, proof); err != nil {
			return nil, err
		}
		if res.State == "failed" {
			return nil, contract.Fail("regression_failed", fmt.Sprintf("Регрессия %s сохраняется. %s", probe.FindingID, process.Redact(res.Detail, e.secrets(r))))
		}
		if res.State != "passed" {
			return nil, contract.Fail("regression_inconclusive", "Регрессионный тест не подтвердил исправление. См. "+proof.ID)
		}
		ids = append(ids, proof.ID, probe.Artifact)
	}
	return ids, nil
}
