package evals

import (
	"context"
	"testing"
)

func TestOracleAndScoring(t *testing.T) {
	if err := SelfTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	var s Score
	for _, c := range Cases() {
		s.add(Trial{Case: c, Predicted: true})
	}
	if s.TP != 10 || s.FP != 10 || *s.Precision != 0.5 || *s.Recall != 1 || s.EstimatedUSD != nil {
		t.Fatal(s)
	}
}
