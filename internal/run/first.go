package run

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/regression"
	"reviewloop/internal/workspace"
)

// Freeze one red test before the author gets a writable checkout.
// The original task, not a second generated test, defines the repair.
func (e *Engine) reproduce(ctx context.Context, r contract.Run) error {
	if r.Profile.RegressionImage == "" {
		return contract.Fail("regression_required", "--bugfix requires a pinned regression_image. Set regression_package for a non-root Go package.")
	}
	pkg := r.Profile.RegressionPackage
	if pkg == "" {
		pkg = "."
	}
	target := contract.Digest([]string{"regression-first-v1", r.BaseSHA, r.InputVersion, r.PlanVersion, pkg})
	instruction := "Reproduce the reported defect in base/" + pkg + ". Return a complete Go file containing only imports and TestReviewLoopRegression. Call t.Fatal with REVIEWLOOP_EXPECTED on the specific wrong behavior. Include a passing control. If infeasible, return applicable=false and explain."
	result, sourceID, err := e.job(ctx, r, "test_generator", target, 1, instruction)
	if err != nil {
		return err
	}
	if !result["applicable"].(bool) {
		return contract.Fail("clarification_required", result["reason"].(string))
	}
	source := result["source"].(string)
	if source != process.Redact(source, e.secrets(r)) {
		return contract.Fail("regression_required", "sensitive value in regression test")
	}
	root, err := workspace.Snapshot(ctx, e.Store.RunDir(r.ID), r, "red-"+contract.ID())
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	red, err := regression.Execute(ctx, r.Profile.RegressionImage, filepath.Join(root, "base"), pkg, source)
	if err != nil {
		return err
	}
	if red.State != "failed" {
		return contract.Fail("clarification_required", "Base did not reproduce the named assertion: "+red.State+" "+process.Redact(red.Detail, e.secrets(r)))
	}
	report := probeReport{FindingID: target, Package: pkg, Source: source, SourceArtifact: sourceID, Base: red, BaseSHA: r.BaseSHA}
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	art, err := e.Store.File(r.ID, "", "regression_result", data, e.secrets(r))
	if err != nil {
		return err
	}
	if err = e.Store.Register(ctx, art); err != nil {
		return err
	}
	return e.update(ctx, r, func(cur *contract.Run) error {
		cur.Probes = append(cur.Probes, contract.Probe{FindingID: target, Artifact: art.ID})
		cur.RegressionProof = art.ID
		return nil
	})
}
