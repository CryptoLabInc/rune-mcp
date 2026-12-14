package policy_test

import (
	"math"
	"testing"

	"github.com/CryptoLabInc/rune-mcp/internal/policy"
)

func TestCosine(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b []float32
		want float64
	}{
		{"identical", []float32{3, 4}, []float32{3, 4}, 1},
		{"scaled", []float32{3, 4}, []float32{6, 8}, 1},
		{"orthogonal", []float32{1, 0}, []float32{0, 1}, 0},
		{"opposite", []float32{1, 0}, []float32{-1, 0}, -1},
		{"known angle", []float32{1, 0}, []float32{3, 4}, 0.6},
		{"length mismatch", []float32{1, 0}, []float32{1, 0, 0}, 0},
		{"empty", nil, nil, 0},
		{"zero vector", []float32{0, 0}, []float32{1, 0}, 0},
		{"nan", []float32{float32(math.NaN()), 0}, []float32{1, 0}, 0},
		{"inf", []float32{float32(math.Inf(1)), 0}, []float32{float32(math.Inf(1)), 0}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// !(diff <= eps) rather than diff > eps: a NaN result must fail.
			if got := policy.Cosine(tc.a, tc.b); !(math.Abs(got-tc.want) <= 1e-9) {
				t.Fatalf("Cosine = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSimilarityThresholds(t *testing.T) {
	if policy.TauAssoc != 0.80 {
		t.Errorf("TauAssoc = %v, want 0.80", policy.TauAssoc)
	}
	if policy.RecallTripwireCos != 0.95 {
		t.Errorf("RecallTripwireCos = %v, want 0.95", policy.RecallTripwireCos)
	}
	if policy.TauAssoc >= policy.RecallTripwireCos {
		t.Error("the association threshold must stay below the recall tripwire")
	}
}
