package policy

import "math"

// Thresholds on the cosine of bare document embeddings.
const (
	// TauAssoc marks two texts as possibly the same matter. Provisional
	// until it is calibrated on labelled pairs.
	TauAssoc = 0.80
	// RecallTripwireCos marks a recall query as a near-repeat of an insight
	// already captured or recalled in the session.
	RecallTripwireCos = 0.95
)

// Cosine returns the cosine similarity of a and b, or 0 when either is empty,
// zero, of a different length, or not finite.
func Cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	c := dot / math.Sqrt(na*nb)
	if math.IsNaN(c) || math.IsInf(c, 0) {
		return 0
	}
	return c
}
