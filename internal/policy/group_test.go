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

// groupNow is a fixed "now" a few days after the fixtures' record times.
var groupNow = day.Add(72 * time.Hour)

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
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow)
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
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow)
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
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow)
	if groups != 1 || got[0].RecordID != "c" || got[2].RecordID != "a" {
		t.Fatalf("groups=%d order=%v", groups, order(got))
	}
}

// A group with a member that has no record time keeps rank order and carries
// no newer/older label: nothing is known about the untimed member's age.
func TestGroupSameMatterKeepsRankWhenATimeIsMissing(t *testing.T) {
	hits := []domain.SearchHit{{RecordID: "first"}, {RecordID: "second"}, hitAt("timed", 0)}
	vecs := [][]float32{{1, 0}, {1, 0}, {1, 0}}
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow)
	if want := []string{"first", "second", "timed"}; groups != 1 || !slices.Equal(order(got), want) {
		t.Fatalf("groups=%d order=%v, want 1 and %v", groups, order(got), want)
	}
	for _, h := range got {
		if h.Group != 1 || h.GroupLabel != "" {
			t.Fatalf("%s: group=%d label=%q, want 1 and no label", h.RecordID, h.Group, h.GroupLabel)
		}
	}
}

// A record time in the future (beyond the clock skew) is not usable: the
// group keeps rank order, so a writer-claimed future time is not taken as "newer".
func TestGroupSameMatterIgnoresFutureTimes(t *testing.T) {
	future := domain.SearchHit{RecordID: "future", Timestamp: groupNow.Add(365 * 24 * time.Hour)}
	hits := []domain.SearchHit{hitAt("real", 5), future}
	vecs := [][]float32{{1, 0}, {1, 0}}
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow)
	if groups != 1 || !slices.Equal(order(got), []string{"real", "future"}) {
		t.Fatalf("groups=%d order=%v", groups, order(got))
	}
	for _, h := range got {
		if h.GroupLabel != "" {
			t.Fatalf("%s labelled %q", h.RecordID, h.GroupLabel)
		}
	}
	// Within the skew the time still counts.
	near := domain.SearchHit{RecordID: "near", Timestamp: groupNow.Add(policy.GroupClockSkew / 2)}
	got, _ = policy.GroupSameMatter([]domain.SearchHit{hitAt("real", 5), near}, vecs, policy.TauAssoc, groupNow)
	if got[0].RecordID != "near" || got[0].GroupLabel != policy.GroupLabelNewer {
		t.Fatalf("time within the skew: %+v", got)
	}
}

// Equal newest times are reordered but not labelled: no member is newer.
func TestGroupSameMatterLeavesTiesUnlabelled(t *testing.T) {
	hits := []domain.SearchHit{hitAt("old", 1), hitAt("a", 3), hitAt("b", 3)}
	vecs := [][]float32{{1, 0}, {1, 0}, {1, 0}}
	got, _ := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow)
	if want := []string{"a", "b", "old"}; !slices.Equal(order(got), want) {
		t.Fatalf("order = %v, want %v", order(got), want)
	}
	for _, h := range got {
		if h.Group != 1 || h.GroupLabel != "" {
			t.Fatalf("%s: group=%d label=%q", h.RecordID, h.Group, h.GroupLabel)
		}
	}
}

func TestGroupSameMatterLeavesUnembeddedAlone(t *testing.T) {
	hits := []domain.SearchHit{hitAt("a", 0), hitAt("b", 1), hitAt("c", 2)}
	got, groups := policy.GroupSameMatter(hits, [][]float32{{1, 0}, nil}, policy.TauAssoc, groupNow)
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
		got, _ := policy.GroupSameMatter(slices.Clone(hits), vecs, policy.TauAssoc, groupNow)
		want := order(hits)
		have := order(got)
		slices.Sort(want)
		slices.Sort(have)
		if !slices.Equal(want, have) {
			t.Fatalf("trial %d: results changed: %v -> %v", trial, want, have)
		}
	}
}

func TestRecordTimeUnixSecondsIsUTC(t *testing.T) {
	ts, ok := policy.RecordTime(map[string]any{"timestamp": float64(1700000000)})
	if !ok || ts.Location() != time.UTC {
		t.Fatalf("RecordTime = %v (zone %v), %v; want a UTC time", ts, ts.Location(), ok)
	}
}

// Two results at cosine exactly TauAssoc (4/5) belong to one group.
func TestGroupSameMatterAtExactlyTau(t *testing.T) {
	hits := []domain.SearchHit{hitAt("a", 0), hitAt("b", 1)}
	vecs := [][]float32{{4, 3}, {1, 0}}
	if c := policy.Cosine(vecs[0], vecs[1]); c != policy.TauAssoc {
		t.Fatalf("fixture cosine = %v, want exactly TauAssoc", c)
	}
	if _, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow); groups != 1 {
		t.Fatalf("groups = %d, want 1: cosine >= tau must group", groups)
	}
}

// a ~ b and c ~ b but a !~ c, with b last: both links end in one group.
func TestGroupSameMatterMergesTwoLinksIntoOneGroup(t *testing.T) {
	hits := []domain.SearchHit{hitAt("a", 0), hitAt("c", 1), hitAt("b", 2)}
	vecs := [][]float32{{1, 0}, {0.44, 0.89800}, {0.85, 0.52678}}
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow)
	if groups != 1 {
		t.Fatalf("groups = %d, want 1", groups)
	}
	for _, h := range got {
		if h.Group != 1 {
			t.Fatalf("%s: group = %d, want 1 (%v)", h.RecordID, h.Group, order(got))
		}
	}
}

// First-position and last-position numbering disagree here: the group whose
// first member comes first is group 1.
func TestGroupSameMatterNumbersByFirstNotLastPosition(t *testing.T) {
	hits := []domain.SearchHit{hitAt("p0", 0), hitAt("p1", 0), hitAt("p2", 0), hitAt("p3", 0)}
	vecs := [][]float32{{1, 0}, {0, 1}, {0, 1}, {1, 0}}
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow)
	if groups != 2 || got[0].Group != 1 || got[3].Group != 1 || got[1].Group != 2 || got[2].Group != 2 {
		t.Fatalf("groups=%d numbers=%d %d %d %d, want 2 and 1 2 2 1", groups, got[0].Group, got[1].Group, got[2].Group, got[3].Group)
	}
}

// A group larger than the sort's insertion threshold keeps rank order among
// members with equal times (the sort must be stable).
func TestGroupSameMatterKeepsRankOrderInLargeGroup(t *testing.T) {
	const n = 60
	hits := make([]domain.SearchHit, n)
	vecs := make([][]float32, n)
	for i := range hits {
		hits[i] = hitAt(strconv.Itoa(i), i%3)
		vecs[i] = []float32{1, 0}
	}
	got, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, groupNow)
	var want []string
	for h := 2; h >= 0; h-- {
		for i := range n {
			if i%3 == h {
				want = append(want, strconv.Itoa(i))
			}
		}
	}
	if groups != 1 || !slices.Equal(order(got), want) {
		t.Fatalf("groups=%d order=%v\nwant %v", groups, order(got), want)
	}
}

func TestGroupSameMatterMissingVectorsStayUngroupedAtTauZero(t *testing.T) {
	hits := []domain.SearchHit{hitAt("a", 0), hitAt("b", 1)}
	if _, groups := policy.GroupSameMatter(hits, [][]float32{nil, nil}, 0, groupNow); groups != 0 {
		t.Fatalf("groups = %d, want 0", groups)
	}
}
