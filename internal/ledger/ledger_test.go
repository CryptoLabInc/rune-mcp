package ledger_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CryptoLabInc/rune-mcp/internal/ledger"
	"github.com/CryptoLabInc/rune-mcp/internal/policy"
)

var t0 = time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)

func entry(id string, kind ledger.Kind, at int, vec ...float32) ledger.Entry {
	return ledger.Entry{ID: id, Kind: kind, Insight: "insight " + id, At: t0.Add(time.Duration(at) * time.Minute), Vec: vec}
}

func ids(rs []ledger.Related) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}

func TestNilLedgerIsDisabled(t *testing.T) {
	var l *ledger.Ledger
	l.Partition("p")
	l.Add("p", entry("a", ledger.KindCapture, 0, 1, 0))
	l.SetVector("p", "a", []float32{1, 0})
	if _, ok := l.Get("p", "a"); ok {
		t.Fatal("nil ledger returned an entry")
	}
	if got := l.Missing("p"); got != nil {
		t.Fatalf("Missing = %v", got)
	}
	if got := l.Related("p", []float32{1, 0}, 3, 0, nil); got != nil {
		t.Fatalf("Related = %v", got)
	}
	if _, _, ok := l.Nearest("p", []float32{1, 0}); ok {
		t.Fatal("nil ledger has a nearest entry")
	}
}

func TestAddGetOwnsVectors(t *testing.T) {
	l := ledger.New(8)
	l.Partition("p")
	vec := []float32{1, 0}
	l.Add("p", entry("a", ledger.KindCapture, 0, vec...))
	vec[0] = 9
	got, ok := l.Get("p", "a")
	if !ok || got.Vec[0] != 1 || got.Kind != ledger.KindCapture || got.Insight != "insight a" || !got.At.Equal(t0) {
		t.Fatalf("Get = %+v, %v", got, ok)
	}
	got.Vec[0] = 7
	if again, _ := l.Get("p", "a"); again.Vec[0] != 1 {
		t.Fatal("Get exposed the stored vector")
	}
	if _, ok := l.Get("p", "missing"); ok {
		t.Fatal("unknown id found")
	}
}

func TestAddKeepsCachedVectorAndCaptureKind(t *testing.T) {
	l := ledger.New(8)
	l.Partition("p")
	l.Add("p", ledger.Entry{ID: "a", MemoryID: "m", Kind: ledger.KindCapture, Insight: "x", At: t0, Vec: []float32{1, 0}})
	l.Add("p", ledger.Entry{ID: "a", Kind: ledger.KindRecall, Insight: "x", At: t0})
	got, _ := l.Get("p", "a")
	if got.Kind != ledger.KindCapture || got.MemoryID != "m" || len(got.Vec) != 2 {
		t.Fatalf("recall hit replaced the capture: %+v", got)
	}
	l.Add("p", ledger.Entry{ID: "b", Kind: ledger.KindPending, Insight: "y", At: t0, Vec: []float32{0, 1}})
	l.Add("p", ledger.Entry{ID: "b", Kind: ledger.KindCapture, Insight: "y", At: t0})
	if got, _ := l.Get("p", "b"); got.Kind != ledger.KindCapture || len(got.Vec) != 2 {
		t.Fatalf("confirmed capture lost its vector: %+v", got)
	}
}

func TestBoundedEvictsOldest(t *testing.T) {
	l := ledger.New(3)
	l.Partition("p")
	for i := range 5 {
		l.Add("p", entry(strconv.Itoa(i), ledger.KindCapture, i, 1, 0))
	}
	for i := range 5 {
		_, ok := l.Get("p", strconv.Itoa(i))
		if ok != (i >= 2) {
			t.Fatalf("entry %d present=%v", i, ok)
		}
	}
	l.Add("p", entry("2", ledger.KindCapture, 9, 1, 0))
	l.Add("p", entry("5", ledger.KindCapture, 10, 1, 0))
	if _, ok := l.Get("p", "2"); !ok {
		t.Fatal("re-added entry was evicted as oldest")
	}
	if _, ok := l.Get("p", "3"); ok {
		t.Fatal("oldest entry kept past the bound")
	}
}

func TestNewDefaultsBound(t *testing.T) {
	l := ledger.New(0)
	l.Partition("p")
	for i := range ledger.DefaultMax + 10 {
		l.Add("p", entry(strconv.Itoa(i), ledger.KindRecall, i))
	}
	if got := len(l.Missing("p")); got != ledger.DefaultMax {
		t.Fatalf("kept %d entries, want %d", got, ledger.DefaultMax)
	}
}

func TestPartitionSwitchDropsEntries(t *testing.T) {
	l := ledger.New(8)
	l.Partition("agent-a|console-1")
	l.Add("agent-a|console-1", entry("a", ledger.KindCapture, 0, 1, 0))
	l.Partition("agent-a|console-1")
	if _, ok := l.Get("agent-a|console-1", "a"); !ok {
		t.Fatal("re-selecting the same partition dropped entries")
	}
	l.Partition("agent-b|console-1")
	if _, ok := l.Get("agent-a|console-1", "a"); ok {
		t.Fatal("old partition still readable")
	}
	l.Add("agent-a|console-1", entry("late", ledger.KindCapture, 1, 1, 0))
	l.SetVector("agent-a|console-1", "late", []float32{1, 0})
	for _, p := range []string{"agent-a|console-1", "agent-b|console-1"} {
		if _, ok := l.Get(p, "late"); ok {
			t.Fatalf("stale-partition add landed in %s", p)
		}
		if got := l.Related(p, []float32{1, 0}, 3, 0, nil); len(got) != 0 {
			t.Fatalf("Related(%s) = %v", p, got)
		}
		if _, _, ok := l.Nearest(p, []float32{1, 0}); ok {
			t.Fatalf("Nearest(%s) found an entry", p)
		}
	}
	l.Partition("agent-a|console-1")
	if _, ok := l.Get("agent-a|console-1", "a"); ok {
		t.Fatal("switching back restored dropped entries")
	}
	l.Partition("")
	l.Add("", entry("x", ledger.KindCapture, 0, 1, 0))
	if _, ok := l.Get("", "x"); ok {
		t.Fatal("empty partition accepted entries")
	}
}

func TestMissingAndSetVector(t *testing.T) {
	l := ledger.New(8)
	l.Partition("p")
	l.Add("p", entry("old", ledger.KindRecall, 0))
	l.Add("p", entry("cap", ledger.KindCapture, 1, 1, 0))
	l.Add("p", entry("new", ledger.KindRecall, 2))
	missing := l.Missing("p")
	if len(missing) != 2 || missing[0].ID != "new" || missing[1].ID != "old" {
		t.Fatalf("Missing = %+v, want new then old", missing)
	}
	l.SetVector("p", "new", []float32{0, 1})
	l.SetVector("p", "unknown", []float32{0, 1})
	if missing := l.Missing("p"); len(missing) != 1 || missing[0].ID != "old" {
		t.Fatalf("Missing after SetVector = %+v", missing)
	}
	if got, _ := l.Get("p", "new"); len(got.Vec) != 2 || got.Vec[1] != 1 {
		t.Fatalf("SetVector not stored: %+v", got)
	}
}

func TestRelatedFiltersSortsAndBounds(t *testing.T) {
	l := ledger.New(16)
	l.Partition("p")
	l.Add("p", entry("tie-old", ledger.KindCapture, 0, 1, 0))
	l.Add("p", entry("tie-new", ledger.KindRecall, 5, 1, 0))
	l.Add("p", entry("tie-mid", ledger.KindCapture, 3, 1, 0))
	l.Add("p", entry("close", ledger.KindCapture, 9, 0.9, 0.43589))
	l.Add("p", entry("far", ledger.KindCapture, 9, 0, 1))
	l.Add("p", entry("pending", ledger.KindPending, 9, 1, 0))
	l.Add("p", entry("no-vector", ledger.KindRecall, 9))
	l.Add("p", entry("self", ledger.KindCapture, 9, 1, 0))
	exclude := map[string]bool{"self": true}

	got := l.Related("p", []float32{1, 0}, 3, policy.TauAssoc, exclude)
	if want := []string{"tie-new", "tie-mid", "tie-old"}; strings.Join(ids(got), ",") != strings.Join(want, ",") {
		t.Fatalf("Related = %v, want %v", ids(got), want)
	}
	if got[0].Similarity != 1 || got[0].Insight != "insight tie-new" {
		t.Fatalf("Related[0] = %+v", got[0])
	}
	got = l.Related("p", []float32{1, 0}, 10, policy.TauAssoc, exclude)
	if want := []string{"tie-new", "tie-mid", "tie-old", "close"}; strings.Join(ids(got), ",") != strings.Join(want, ",") {
		t.Fatalf("Related(k=10) = %v, want %v", ids(got), want)
	}
	if got := l.Related("p", []float32{1, 0}, 3, 1, exclude); len(got) != 3 {
		t.Fatalf("Related(tau=1) = %v, want the three entries at exactly tau", ids(got))
	}
	if got := l.Related("p", []float32{1, 0}, 0, policy.TauAssoc, exclude); got != nil {
		t.Fatalf("Related(k=0) = %v", got)
	}
	if got := l.Related("p", nil, 3, policy.TauAssoc, exclude); got != nil {
		t.Fatalf("Related(nil vector) = %v", got)
	}
}

func TestNearestSeesEveryKindWithAVector(t *testing.T) {
	l := ledger.New(8)
	l.Partition("p")
	if _, _, ok := l.Nearest("p", []float32{1, 0}); ok {
		t.Fatal("empty ledger has a nearest entry")
	}
	l.Add("p", entry("recall", ledger.KindRecall, 0, 0, 1))
	l.Add("p", entry("pending", ledger.KindPending, 1, 1, 0))
	l.Add("p", entry("no-vector", ledger.KindRecall, 2))
	e, sim, ok := l.Nearest("p", []float32{1, 0})
	if !ok || e.ID != "pending" || sim != 1 {
		t.Fatalf("Nearest = %+v %v %v", e, sim, ok)
	}
	e.Vec[0] = 5
	if again, _, _ := l.Nearest("p", []float32{1, 0}); again.Vec[0] != 1 {
		t.Fatal("Nearest exposed the stored vector")
	}
	if e, _, _ := l.Nearest("p", []float32{0, 1}); e.ID != "recall" {
		t.Fatalf("Nearest(0,1) = %s, want recall", e.ID)
	}
}

func TestSimilarityMatchesPolicyCosine(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 200 {
		a, b := make([]float32, 16), make([]float32, 16)
		for j := range a {
			a[j], b[j] = float32(r.NormFloat64()), float32(r.NormFloat64())
		}
		l := ledger.New(1)
		l.Partition("p")
		l.Add("p", ledger.Entry{ID: "x", Kind: ledger.KindCapture, Vec: b})
		_, got, _ := l.Nearest("p", a)
		if want := policy.Cosine(a, b); math.Abs(got-want) > 1e-12 {
			t.Fatalf("case %d: ledger similarity %v != policy.Cosine %v", i, got, want)
		}
	}
}

func TestConcurrentUseNeverMixesPartitions(t *testing.T) {
	l := ledger.New(64)
	partitions := []string{"agent-a|c", "agent-b|c"}
	l.Partition(partitions[0])
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				p := partitions[(w+i)%2]
				id := fmt.Sprintf("%s/%d/%d", p, w, i)
				l.Add(p, ledger.Entry{ID: id, Kind: ledger.KindRecall, Insight: id, At: t0})
				l.SetVector(p, id, []float32{1, float32(i % 3)})
				for _, r := range l.Related(p, []float32{1, 0}, 3, 0, nil) {
					if !strings.HasPrefix(r.ID, p+"/") {
						t.Errorf("partition %s returned %s", p, r.ID)
					}
				}
				if e, _, ok := l.Nearest(p, []float32{1, 1}); ok && !strings.HasPrefix(e.ID, p+"/") {
					t.Errorf("partition %s nearest %s", p, e.ID)
				}
				for _, m := range l.Missing(p) {
					if !strings.HasPrefix(m.ID, p+"/") {
						t.Errorf("partition %s missing %s", p, m.ID)
					}
				}
			}
		}()
	}
	for i := range 200 {
		l.Partition(partitions[i%2])
	}
	close(stop)
	wg.Wait()
	l.Partition("agent-c|c")
	for _, p := range partitions {
		if got := l.Related(p, []float32{1, 0}, 3, 0, nil); len(got) != 0 {
			t.Fatalf("entries survived the switch: %v", got)
		}
	}
}

func TestLedgerDoesNotLog(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "ledger.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range f.Imports {
		switch path, _ := strconv.Unquote(imp.Path.Value); path {
		case "log", "log/slog", "fmt", "os":
			t.Errorf("ledger imports %s; its content must never be logged", path)
		}
	}
}
