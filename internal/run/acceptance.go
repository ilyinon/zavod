package run

import (
	"context"
	"fmt"
	"slices"

	"reviewloop/internal/contract"
	"reviewloop/internal/source"
)

func (e *Engine) acceptance(ctx context.Context, r contract.Run) error {
	for _, c := range r.Profile.Criteria {
		gate := r.Gates["accept:"+c.ID]
		valid := gate.SHA == r.CandidateSHA && gate.Target == contract.Digest(c) && len(gate.Artifacts) == 1
		if !valid {
			if c.Manual {
				return contract.Fail("manual_acceptance", fmt.Sprintf("Confirm %s at %s: %s", c.ID, r.CandidateSHA, c.Expected))
			}
			return contract.Fail("evidence_stale", "missing acceptance evidence: "+c.ID)
		}
		id := gate.Artifacts[0]
		art, _, err := e.Store.Artifact(ctx, id)
		if err != nil {
			return err
		}
		if art.RunID != r.ID || c.Manual && art.Kind != "accept:"+c.ID || !c.Manual && (art.Kind != "check:"+c.Check || !slices.Contains(r.Gates["checks"].Artifacts, id)) {
			return contract.Fail("evidence_stale", "invalid criterion evidence: "+c.ID)
		}
	}
	return nil
}
func checkSources(ctx context.Context, r contract.Run) error {
	if len(r.Documents) == 0 {
		return nil
	}
	if r.Profile.Sources == nil {
		return contract.Fail("evidence_stale", "missing source configuration")
	}
	current, err := source.Load(ctx, *r.Profile.Sources, r.Key)
	if err != nil {
		return err
	}
	for i := range current {
		current[i].Body = ""
	}
	if contract.Digest(current) != contract.Digest(r.Documents) {
		return contract.Fail("requirements_changed", "Requirements changed. Review the changes and start a new import.")
	}
	return nil
}
