package evals

import (
	"context"
	"reviewloop/internal/store"
	"testing"
)

func TestLoopScoring(t *testing.T) {
	var s Score
	cost := 1.0
	for _, oracle := range []string{"passed", "failed", "stopped", "inconclusive"} {
		s.add(Trial{Oracle: oracle, Metrics: store.RunMetrics{FirstPass: true, AutonomousComplete: true, Total: store.AgentMetrics{Cost: &cost}}})
	}
	if s.Accepted != 1 || s.Escaped != 1 || s.Stopped != 1 || s.Inconclusive != 1 || *s.AutonomousRate != 0.25 || *s.FirstPassRate != 0.25 || *s.CostPerAccepted != 4 || s.Precision != nil {
		t.Fatal(s)
	}
	s.add(Trial{Oracle: "passed"})
	if s.CostPerAccepted != nil {
		t.Fatal("missing price reported as free")
	}
}

func TestOracleAndScoring(t *testing.T) {
	if err := SelfTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	var s Score
	for _, c := range Cases() {
		s.add(Trial{Case: c, Predicted: true})
	}
	if s.TP != len(pairs) || s.FP != len(pairs) || *s.Precision != 0.5 || *s.Recall != 1 || s.EstimatedUSD != nil {
		t.Fatal(s)
	}
}
