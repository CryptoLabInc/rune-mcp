// Package ledger keeps this session's captures and recall results in memory
// for local similarity hints. It never blocks, deletes or links records.
//
// Entries hold plaintext insights and vectors: never log them. A nil *Ledger
// is valid and holds nothing.
package ledger

import (
	"cmp"
	"math"
	"slices"
	"sync"
	"time"
)

// DefaultMax bounds the entries kept for one session.
const DefaultMax = 512

type Kind string

const (
	KindCapture Kind = "capture"
	KindRecall  Kind = "recall"
	// KindPending is a capture whose Insert has not been confirmed. Only
	// Nearest sees it.
	KindPending Kind = "pending"
)

type Entry struct {
	ID       string // record_id / version_id
	MemoryID string // empty until Console reports memory IDs
	Kind     Kind
	Insight  string
	At       time.Time
	Vec      []float32 // nil until embedded
}

type Related struct {
	ID         string  `json:"record_id"`
	MemoryID   string  `json:"memory_id,omitempty"`
	Insight    string  `json:"insight"`
	Similarity float64 `json:"similarity"`
}

// Ledger is safe for concurrent use. Every call names a partition; calls for
// a partition other than the current one are ignored.
type Ledger struct {
	mu        sync.Mutex
	partition string
	max       int
	entries   []Entry // oldest first
}

func New(max int) *Ledger {
	if max <= 0 {
		max = DefaultMax
	}
	return &Ledger{max: max}
}

// Partition selects the current partition. Switching drops every entry; ""
// disables the ledger.
func (l *Ledger) Partition(p string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if p == l.partition {
		return
	}
	l.partition = p
	l.entries = nil
}

// Add inserts e as the newest entry, replacing an entry with the same ID. A
// nil Vec or empty MemoryID keeps the stored value, and a recall result does
// not turn a capture into a recall entry.
//
// Over the bound, the oldest recall result goes first: recall results can be
// fetched again from the Console, captures and pending captures cannot, and
// the recall tripwire depends on them. Only when no recall result is left
// does the oldest capture or pending entry go.
func (l *Ledger) Add(p string, e Entry) {
	if l == nil || e.ID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.current(p) {
		return
	}
	if i := l.index(e.ID); i >= 0 {
		old := l.entries[i]
		if e.Vec == nil {
			e.Vec = old.Vec
		}
		if e.MemoryID == "" {
			e.MemoryID = old.MemoryID
		}
		if e.Kind == KindRecall && old.Kind == KindCapture {
			e.Kind = KindCapture
		}
		l.entries = slices.Delete(l.entries, i, i+1)
	}
	e.Vec = slices.Clone(e.Vec)
	l.entries = append(l.entries, e)
	for len(l.entries) > l.max {
		i := slices.IndexFunc(l.entries, func(x Entry) bool { return x.Kind == KindRecall })
		if i < 0 {
			i = 0
		}
		l.entries = slices.Delete(l.entries, i, i+1)
	}
}

// Missing returns the entries that have no vector yet, newest first.
func (l *Ledger) Missing(p string) []Entry {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.current(p) {
		return nil
	}
	var out []Entry
	for i := len(l.entries) - 1; i >= 0; i-- {
		if len(l.entries[i].Vec) == 0 {
			out = append(out, l.entries[i])
		}
	}
	return out
}

func (l *Ledger) SetVector(p, id string, vec []float32) {
	if l == nil || len(vec) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.current(p) {
		return
	}
	if i := l.index(id); i >= 0 {
		l.entries[i].Vec = slices.Clone(vec)
	}
}

// Get returns a copy of the entry with id.
func (l *Ledger) Get(p, id string) (Entry, bool) {
	if l == nil {
		return Entry{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.current(p) {
		return Entry{}, false
	}
	i := l.index(id)
	if i < 0 {
		return Entry{}, false
	}
	return copyEntry(l.entries[i]), true
}

// Related returns up to k captures and recall results whose cosine with vec
// is at least tau, most similar first and newest first among ties. Pending
// captures, entries without vectors and excluded IDs are skipped.
func (l *Ledger) Related(p string, vec []float32, k int, tau float64, exclude map[string]bool) []Related {
	if l == nil || k <= 0 || len(vec) == 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.current(p) {
		return nil
	}
	type scored struct {
		e   *Entry
		sim float64
	}
	var hits []scored
	for i := range l.entries {
		e := &l.entries[i]
		if e.Kind == KindPending || len(e.Vec) == 0 || exclude[e.ID] {
			continue
		}
		if sim := cosine(vec, e.Vec); sim >= tau {
			hits = append(hits, scored{e, sim})
		}
	}
	slices.SortFunc(hits, func(a, b scored) int {
		if c := cmp.Compare(b.sim, a.sim); c != 0 {
			return c
		}
		if c := b.e.At.Compare(a.e.At); c != 0 {
			return c
		}
		return cmp.Compare(a.e.ID, b.e.ID)
	})
	if len(hits) > k {
		hits = hits[:k]
	}
	out := make([]Related, len(hits))
	for i, h := range hits {
		out[i] = Related{ID: h.e.ID, MemoryID: h.e.MemoryID, Insight: h.e.Insight, Similarity: h.sim}
	}
	return out
}

// Nearest returns the entry of any kind whose vector is closest to vec.
func (l *Ledger) Nearest(p string, vec []float32) (Entry, float64, bool) {
	if l == nil || len(vec) == 0 {
		return Entry{}, 0, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.current(p) {
		return Entry{}, 0, false
	}
	best, bestSim := -1, math.Inf(-1)
	for i := range l.entries {
		if len(l.entries[i].Vec) == 0 {
			continue
		}
		if sim := cosine(vec, l.entries[i].Vec); sim > bestSim {
			best, bestSim = i, sim
		}
	}
	if best < 0 {
		return Entry{}, 0, false
	}
	return copyEntry(l.entries[best]), bestSim, true
}

func (l *Ledger) current(p string) bool {
	return p != "" && p == l.partition
}

func (l *Ledger) index(id string) int {
	return slices.IndexFunc(l.entries, func(e Entry) bool { return e.ID == id })
}

func copyEntry(e Entry) Entry {
	e.Vec = slices.Clone(e.Vec)
	return e
}

// cosine matches policy.Cosine. ledger imports no internal package so that
// domain can use its types.
func cosine(a, b []float32) float64 {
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
