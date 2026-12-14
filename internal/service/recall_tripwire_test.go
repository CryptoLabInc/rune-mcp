package service

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CryptoLabInc/rune-mcp/internal/adapters/console"
	"github.com/CryptoLabInc/rune-mcp/internal/domain"
	"github.com/CryptoLabInc/rune-mcp/internal/ledger"
	"github.com/CryptoLabInc/rune-mcp/internal/policy"
)

const repeated = "we pin the console to sqlite and add a downgrade guard"

// sessionPair wires capture and recall to one ledger, as buildDeps does.
func sessionPair(t *testing.T, e *vectorEmbedder, captureConsole console.Client) (*CaptureService, *RecallService, *recallConsole) {
	t.Helper()
	s := newLedgerCapture(t, e, captureConsole)
	c := &recallConsole{}
	r := NewRecallService()
	r.Console = c
	r.Embedder = e
	r.Now = func() time.Time { return recallNow }
	r.Ledger = s.Ledger
	r.Partition = s.LedgerPartition
	return s, r, c
}

func wantDedupRefusal(t *testing.T, err error, c *recallConsole, e *vectorEmbedder, query string) {
	t.Helper()
	var re *domain.RuneError
	if !errors.As(err, &re) || re.Code != domain.CodeRecallLooksLikeDedup || re.Retryable || re.RecoveryHint == "" {
		t.Fatalf("want RECALL_LOOKS_LIKE_DEDUP, got %v", err)
	}
	if strings.Contains(re.Message, query) || strings.Contains(re.RecoveryHint, query) {
		t.Fatal("refusal echoes the query")
	}
	if n := c.searches(); n != 0 {
		t.Fatalf("refused recall reached Console Search %d times", n)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.singleTexts) != 0 {
		t.Fatalf("refused recall embedded the search query: %v", e.singleTexts)
	}
}

func TestRecallRefusesQueryRepeatingACapture(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{repeated: {1, 0, 0, 0}}}
	s, r, c := sessionPair(t, e, &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}})
	capture(t, s, repeated)

	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: repeated, TopK: 5})
	wantDedupRefusal(t, err, c, e, repeated)
	if batches := e.batchCalls(); len(batches) == 0 || !slices.Equal(batches[len(batches)-1], []string{repeated}) {
		t.Fatalf("tripwire must embed the raw query alone, bare: %v", batches)
	}
}

type blockingInsertConsole struct {
	*privacyConsole
	entered chan struct{}
	release chan struct{}
}

func (c *blockingInsertConsole) Insert(_ context.Context, item console.InsertItem) (string, error) {
	close(c.entered)
	<-c.release
	return item.ID, nil
}

func TestRecallRefusesQueryRepeatingACaptureInFlight(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{repeated: {1, 0, 0, 0}}}
	blocking := &blockingInsertConsole{
		privacyConsole: &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}},
		entered:        make(chan struct{}),
		release:        make(chan struct{}),
	}
	s, r, c := sessionPair(t, e, blocking)
	var wg sync.WaitGroup
	wg.Add(1)
	var captureErr error
	go func() {
		defer wg.Done()
		_, captureErr = s.Handle(context.Background(), &domain.CaptureRequest{Insight: repeated})
	}()
	<-blocking.entered

	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: repeated, TopK: 5})
	close(blocking.release)
	wg.Wait()
	wantDedupRefusal(t, err, c, e, repeated)
	if captureErr != nil {
		t.Fatalf("capture: %v", captureErr)
	}
}

func TestRecallTripwireKeepsCapturesWhoseInsertFailed(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{repeated: {1, 0, 0, 0}}}
	failing := &failingInsertConsole{
		privacyConsole: &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}},
		err:            &console.Error{Code: console.ErrConsoleTimeout.Code},
	}
	s, r, c := sessionPair(t, e, failing)
	if _, err := s.Handle(t.Context(), &domain.CaptureRequest{Insight: repeated}); err == nil {
		t.Fatal("failed insert reported success")
	}
	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: repeated, TopK: 5})
	wantDedupRefusal(t, err, c, e, repeated)
}

func TestRecallRefusesQueryRepeatingARecallResult(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"stored insight text": {0, 1, 0, 0}}}
	_, r, c := sessionPair(t, e, &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}})
	c.hits = []console.Hit{{ID: "hit-1", Score: 0.9, Metadata: recordJSON(t, "stored insight text", at(1))}}
	if _, err := r.Handle(t.Context(), &domain.RecallArgs{Query: "what is stored", TopK: 5}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.topKs = nil
	c.mu.Unlock()
	e.mu.Lock()
	e.singleTexts = nil
	e.mu.Unlock()

	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: "stored insight text", TopK: 5})
	wantDedupRefusal(t, err, c, e, "stored insight text")
}

func TestRecallTripwireThreshold(t *testing.T) {
	near := func(cos float64) []float32 { return []float32{float32(cos), float32(math.Sqrt(1 - cos*cos)), 0, 0} }
	e := &vectorEmbedder{vectors: map[string][]float32{
		repeated:         {1, 0, 0, 0},
		"just above":     near(policy.RecallTripwireCos + 0.001),
		"just below":     near(policy.RecallTripwireCos - 0.001),
		"a new question": {0, 0, 1, 0},
	}}
	s, r, c := sessionPair(t, e, &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}})
	capture(t, s, repeated)

	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: "just above", TopK: 5})
	wantDedupRefusal(t, err, c, e, "just above")
	for _, query := range []string{"just below", "a new question"} {
		if _, err := r.Handle(t.Context(), &domain.RecallArgs{Query: query, TopK: 5}); err != nil {
			t.Fatalf("recall %q refused: %v", query, err)
		}
	}
	if n := c.searches(); n != 2 {
		t.Fatalf("Search calls = %d, want 2", n)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if want := []string{policy.QueryText("just below"), policy.QueryText("a new question")}; !slices.Equal(e.singleTexts, want) {
		t.Fatalf("search embeddings = %q, want %q", e.singleTexts, want)
	}
}

func TestRecallTripwireIgnoresAnotherWorkspace(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{repeated: {1, 0, 0, 0}}}
	s, r, c := sessionPair(t, e, &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}})
	capture(t, s, repeated)
	d := s.Dependencies()
	d.AgentID = "agent-next"
	s.SetDependencies(d)
	if _, err := r.Handle(t.Context(), &domain.RecallArgs{Query: repeated, TopK: 5}); err != nil {
		t.Fatalf("recall refused using another workspace's entries: %v", err)
	}
	if n := c.searches(); n != 1 {
		t.Fatalf("Search calls = %d, want 1", n)
	}
}

func TestRecallTripwireFailsClosedWhenEmbeddingFails(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{repeated: {1, 0, 0, 0}}}
	s, r, c := sessionPair(t, e, &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}})
	capture(t, s, repeated)
	e.batchErr = errors.New("runed unavailable")
	if _, err := r.Handle(t.Context(), &domain.RecallArgs{Query: repeated, TopK: 5}); err == nil {
		t.Fatal("recall ran without the tripwire check")
	}
	if n := c.searches(); n != 0 {
		t.Fatalf("Search calls = %d, want 0", n)
	}
}

func TestRecallWithoutLedgerDoesNoTripwireEmbedding(t *testing.T) {
	e := &vectorEmbedder{}
	c := &recallConsole{}
	r := NewRecallService()
	r.Console = c
	r.Embedder = e
	if _, err := r.Handle(t.Context(), &domain.RecallArgs{Query: repeated, TopK: 5}); err != nil {
		t.Fatal(err)
	}
	if batches := e.batchCalls(); len(batches) != 0 {
		t.Fatalf("EmbedBatch calls without a ledger: %v", batches)
	}
}

func TestRecallTripwireEmbedsResultsRecordedWithoutVector(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"stored insight text": {0, 1, 0, 0}}}
	_, r, c := sessionPair(t, e, &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}})
	r.Ledger.Add(testPartition, ledger.Entry{ID: "hit-1", Kind: ledger.KindRecall, Insight: "stored insight text", At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: "stored insight text", TopK: 5})
	wantDedupRefusal(t, err, c, e, "stored insight text")
}

// A query at cosine exactly 0.95 of a session insight is refused.
func TestTripwireAtExactlyTheThreshold(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{repeated: {1, 0, 0, 0, 0}, "boundary": {19, 6, 1, 1, 1}}}
	s, r, c := sessionPair(t, e, &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}})
	capture(t, s, repeated)
	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: "boundary", TopK: 5})
	wantDedupRefusal(t, err, c, e, "boundary")
}

func TestTripwireSkippedForEmptyPartition(t *testing.T) {
	e := &vectorEmbedder{}
	r := NewRecallService()
	r.Console, r.Embedder = &recallConsole{}, e
	r.Now = func() time.Time { return recallNow }
	r.Ledger = ledger.New(4)
	r.Partition = func() string { return "" }
	if _, err := r.Handle(t.Context(), &domain.RecallArgs{Query: "q", TopK: 3}); err != nil {
		t.Fatal(err)
	}
	if n := len(e.batchCalls()); n != 0 {
		t.Fatalf("EmbedBatch calls = %d, want 0 while the ledger is disabled", n)
	}
}

func TestTripwireSkippedWithoutLedger(t *testing.T) {
	e := &vectorEmbedder{}
	r := NewRecallService()
	r.Console, r.Embedder = &recallConsole{}, e
	r.Now = func() time.Time { return recallNow }
	r.Partition = func() string { return "p" }
	if _, err := r.Handle(t.Context(), &domain.RecallArgs{Query: "q", TopK: 3}); err != nil {
		t.Fatal(err)
	}
	if n := len(e.batchCalls()); n != 0 {
		t.Fatalf("EmbedBatch calls = %d, want 0 without a ledger", n)
	}
}
