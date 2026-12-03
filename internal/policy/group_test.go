package policy_test

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/CryptoLabInc/rune-mcp/internal/domain"
	"github.com/CryptoLabInc/rune-mcp/internal/policy"
)

func TestRecordTime(t *testing.T) {
	want := time.Date(2026, 11, 8, 3, 4, 5, 600, time.UTC)
	for _, tc := range []struct {
		name string
		meta map[string]any
		want time.Time
		ok   bool
	}{
		{"rfc3339 nano", map[string]any{"timestamp": want.Format(time.RFC3339Nano)}, want, true},
		{"unix seconds", map[string]any{"timestamp": float64(want.Unix())}, want.Truncate(time.Second), true},
		{"missing", map[string]any{}, time.Time{}, false},
		{"unparsable", map[string]any{"timestamp": "yesterday"}, time.Time{}, false},
		{"other type", map[string]any{"timestamp": true}, time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := policy.RecordTime(tc.meta)
			if ok != tc.ok || !got.Equal(tc.want) {
				t.Fatalf("RecordTime = %v, %v; want %v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

var day = time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)

func hitAt(id string, hour int) domain.SearchHit {
	return domain.SearchHit{RecordID: id, Timestamp: day.Add(time.Duration(hour) * time.Hour)}
}

func order(hits []domain.SearchHit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.RecordID
	}
	return out
}

func TestGroupSameMatterOrdersNewestFirstWithinItsPositions(t *testing.T) {
	hits := []domain.SearchHit{hitAt("A", 1), hitAt("B", 5), hitAt("C", 9), hitAt("D", 3)}
	vecs := [][]float32{{1, 0}, {0, 1}, {0.95, 0.31225}, {0, -1}}
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc)
	if groups != 1 {
		t.Fatalf("groups = %d, want 1", groups)
	}
	if want := []string{"C", "B", "A", "D"}; !slices.Equal(order(got), want) {
		t.Fatalf("order = %v, want %v", order(got), want)
	}
	for _, tc := range []struct {
		i     int
		group int
		label string
	}{
		{0, 1, policy.GroupLabelNewer},
		{1, 0, ""},
		{2, 1, policy.GroupLabelOlder},
		{3, 0, ""},
	} {
		if got[tc.i].Group != tc.group || got[tc.i].GroupLabel != tc.label {
			t.Errorf("hit %s: group=%d label=%q, want %d %q", got[tc.i].RecordID, got[tc.i].Group, got[tc.i].GroupLabel, tc.group, tc.label)
		}
	}
	if policy.GroupLabelNewer != "possibly same matter, newer" || policy.GroupLabelOlder != "possibly same matter, older" {
		t.Fatal("group labels changed")
	}
}

func TestGroupSameMatterNumbersGroupsByFirstPosition(t *testing.T) {
	hits := []domain.SearchHit{hitAt("x1", 0), hitAt("y1", 0), hitAt("x2", 1), hitAt("y2", 1)}
	vecs := [][]float32{{1, 0}, {0, 1}, {1, 0}, {0, 1}}
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc)
	if groups != 2 {
		t.Fatalf("groups = %d, want 2", groups)
	}
	if want := []string{"x2", "y2", "x1", "y1"}; !slices.Equal(order(got), want) {
		t.Fatalf("order = %v, want %v", order(got), want)
	}
	if got[0].Group != 1 || got[1].Group != 2 || got[2].Group != 1 || got[3].Group != 2 {
		t.Fatalf("groups = %d %d %d %d", got[0].Group, got[1].Group, got[2].Group, got[3].Group)
	}
}

func TestGroupSameMatterLinksTransitively(t *testing.T) {
	hits := []domain.SearchHit{hitAt("a", 0), hitAt("b", 1), hitAt("c", 2)}
	vecs := [][]float32{{1, 0}, {0.85, 0.52678}, {0.44, 0.89800}}
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc)
	if groups != 1 || got[0].RecordID != "c" || got[2].RecordID != "a" {
		t.Fatalf("groups=%d order=%v", groups, order(got))
	}
}

func TestGroupSameMatterKeepsRankOnEqualOrMissingTimes(t *testing.T) {
	hits := []domain.SearchHit{{RecordID: "first"}, {RecordID: "second"}, hitAt("timed", 0)}
	vecs := [][]float32{{1, 0}, {1, 0}, {1, 0}}
	got, _ := policy.GroupSameMatter(hits, vecs, policy.TauAssoc)
	if want := []string{"timed", "first", "second"}; !slices.Equal(order(got), want) {
		t.Fatalf("order = %v, want %v", order(got), want)
	}
}

func TestGroupSameMatterLeavesUnembeddedAlone(t *testing.T) {
	hits := []domain.SearchHit{hitAt("a", 0), hitAt("b", 1), hitAt("c", 2)}
	got, groups := policy.GroupSameMatter(hits, [][]float32{{1, 0}, nil}, policy.TauAssoc)
	if groups != 0 || !slices.Equal(order(got), []string{"a", "b", "c"}) {
		t.Fatalf("groups=%d order=%v", groups, order(got))
	}
	for _, h := range got {
		if h.Group != 0 || h.GroupLabel != "" {
			t.Fatalf("ungrouped hit labelled: %+v", h)
		}
	}
}

func TestGroupSameMatterNeverDropsOrAdds(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for trial := range 100 {
		n := 1 + r.IntN(20)
		hits := make([]domain.SearchHit, n)
		vecs := make([][]float32, n)
		for i := range hits {
			hits[i] = hitAt(strconv.Itoa(i), r.IntN(48))
			vecs[i] = []float32{float32(r.IntN(3)), float32(r.IntN(3))}
		}
		got, _ := policy.GroupSameMatter(slices.Clone(hits), vecs, policy.TauAssoc)
		want := order(hits)
		have := order(got)
		slices.Sort(want)
		slices.Sort(have)
		if !slices.Equal(want, have) {
			t.Fatalf("trial %d: results changed: %v -> %v", trial, want, have)
		}
	}
}
