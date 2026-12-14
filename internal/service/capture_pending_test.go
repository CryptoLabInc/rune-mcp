package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CryptoLabInc/rune-mcp/internal/adapters/console"
	"github.com/CryptoLabInc/rune-mcp/internal/adapters/embedder"
	"github.com/CryptoLabInc/rune-mcp/internal/domain"
	"github.com/CryptoLabInc/rune-mcp/internal/ledger"
)

// parkOnce blocks its first wait() call until released; later calls pass.
type parkOnce struct {
	taken   atomic.Bool
	entered chan struct{}
	release chan struct{}
	rel     sync.Once
}

func newParkOnce(t *testing.T) *parkOnce {
	p := &parkOnce{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(p.open)
	return p
}

func (p *parkOnce) wait() {
	if p.taken.CompareAndSwap(false, true) {
		close(p.entered)
		<-p.release
	}
}

func (p *parkOnce) open() { p.rel.Do(func() { close(p.release) }) }

// parkingEncryptor parks the first EncryptFlat or EncryptClustered call.
type parkingEncryptor struct {
	noopEncryptor
	flat, clustered *parkOnce
}

func (e parkingEncryptor) EncryptFlat(v []float32) ([]byte, error) {
	if e.flat != nil {
		e.flat.wait()
	}
	return e.noopEncryptor.EncryptFlat(v)
}

func (e parkingEncryptor) EncryptClustered(v []float32) ([]byte, error) {
	if e.clustered != nil {
		e.clustered.wait()
	}
	return e.noopEncryptor.EncryptClustered(v)
}

// parkingEmbedder parks the first EmbedBatch call.
type parkingEmbedder struct {
	*vectorEmbedder
	batch *parkOnce
}

func (e *parkingEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	e.batch.wait()
	return e.vectorEmbedder.EmbedBatch(ctx, texts)
}

// parkedCapture starts a capture of repeated and returns once it is parked.
func parkedCapture(t *testing.T, s *CaptureService, p *parkOnce) func() error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := s.Handle(context.Background(), &domain.CaptureRequest{Insight: repeated})
		done <- err
	}()
	<-p.entered
	return func() error {
		p.open()
		return <-done
	}
}

func recallAgainst(t *testing.T, s *CaptureService, e embedder.Client) (*RecallService, *recallConsole) {
	t.Helper()
	c := &recallConsole{}
	r := NewRecallService()
	r.Console = c
	r.Embedder = e
	r.Now = func() time.Time { return recallNow }
	r.Ledger = s.Ledger
	r.Partition = s.LedgerPartition
	return r, c
}

func wantPendingInLedger(t *testing.T, s *CaptureService, vec []float32) {
	t.Helper()
	got, sim, ok := s.Ledger.Nearest(testPartition, vec)
	if !ok || sim < 0.999 || got.Kind != ledger.KindPending || got.Insight != repeated {
		t.Fatalf("ledger entry = %+v sim=%v ok=%v, want the capture pending", got, sim, ok)
	}
}

func TestRecallRefusesQueryWhileCaptureEncryptsFlat(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{repeated: {1, 0, 0, 0}}}
	cc := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, cc)
	park := newParkOnce(t)
	d := s.Dependencies()
	d.Encryptor = parkingEncryptor{flat: park}
	s.SetDependencies(d)
	r, c := recallAgainst(t, s, e)

	finish := parkedCapture(t, s, park)
	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: repeated, TopK: 5})
	wantDedupRefusal(t, err, c, e, repeated)
	wantPendingInLedger(t, s, []float32{1, 0, 0, 0})
	if cerr := finish(); cerr != nil {
		t.Fatalf("capture: %v", cerr)
	}
	if cc.searchCalls != 0 {
		t.Fatalf("capture searched %d times", cc.searchCalls)
	}
}

func TestRecallRefusesQueryWhileCaptureEncryptsClustered(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{repeated: {1, 0, 0, 0}}}
	cc := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, cc)
	park := newParkOnce(t)
	d := s.Dependencies()
	d.Encryptor = parkingEncryptor{clustered: park}
	s.SetDependencies(d)
	r, c := recallAgainst(t, s, e)

	finish := parkedCapture(t, s, park)
	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: repeated, TopK: 5})
	wantDedupRefusal(t, err, c, e, repeated)
	wantPendingInLedger(t, s, []float32{1, 0, 0, 0})
	if cerr := finish(); cerr != nil {
		t.Fatalf("capture: %v", cerr)
	}
}

func TestRecallRefusesQueryWhileCaptureFillsRelatedVectors(t *testing.T) {
	base := &vectorEmbedder{vectors: map[string][]float32{repeated: {1, 0, 0, 0}, "earlier result": {0, 1, 0, 0}}}
	park := newParkOnce(t)
	e := &parkingEmbedder{vectorEmbedder: base, batch: park}
	cc := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, cc)
	s.Ledger.Add(testPartition, ledger.Entry{ID: "hit-1", Kind: ledger.KindRecall, Insight: "earlier result", At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
	r, c := recallAgainst(t, s, e)

	finish := parkedCapture(t, s, park)
	_, err := r.Handle(t.Context(), &domain.RecallArgs{Query: repeated, TopK: 5})
	wantDedupRefusal(t, err, c, base, repeated)
	wantPendingInLedger(t, s, []float32{1, 0, 0, 0})
	if cerr := finish(); cerr != nil {
		t.Fatalf("capture: %v", cerr)
	}
}

func TestCaptureRelatedExcludesOwnPendingEntry(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"first": {1, 0, 0, 0}, "second": {1, 0, 0, 0}, "other": {0, 1, 0, 0}}}
	cc := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, cc)
	first := capture(t, s, "first")
	capture(t, s, "other")
	second := capture(t, s, "second")

	if got, want := relatedIDs(second.Related), []string{first.RecordID}; !slices.Equal(got, want) {
		t.Fatalf("related = %v, want %v", got, want)
	}
	if got, ok := s.Ledger.Get(testPartition, second.RecordID); !ok || got.Kind != ledger.KindCapture {
		t.Fatalf("confirmed capture entry = %+v, %v", got, ok)
	}
}

func TestCaptureWithFailedInsertStaysPendingAndUnrelated(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"lost": {1, 0, 0, 0}, "next": {1, 0, 0, 0}}}
	base := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	failing := &failingInsertConsole{privacyConsole: base, err: context.DeadlineExceeded}
	s := newLedgerCapture(t, e, failing)
	if _, err := s.Handle(t.Context(), &domain.CaptureRequest{Insight: "lost"}); err == nil {
		t.Fatal("failed insert reported success")
	}
	lostID := failing.items[len(failing.items)-1].ID
	if got, ok := s.Ledger.Get(testPartition, lostID); !ok || got.Kind != ledger.KindPending || got.Insight != "lost" {
		t.Fatalf("entry after failed insert = %+v, %v; want pending", got, ok)
	}

	d := s.Dependencies()
	d.Console = base
	s.SetDependencies(d)
	next := capture(t, s, "next")
	if slices.Contains(relatedIDs(next.Related), lostID) {
		t.Fatal("related lists a capture whose insert failed")
	}
}

// shiftedEmbedder routes to a different vector once the centroids were pushed.
type shiftedEmbedder struct{ *resyncEmbedder }

func (e shiftedEmbedder) EmbedRoute(ctx context.Context, text string) (embedder.Routed, error) {
	routed, err := e.resyncEmbedder.EmbedRoute(ctx, text)
	if err == nil && e.pushCalls > 0 {
		routed.Vector = []float32{0, 1}
	}
	return routed, err
}

type observingEncryptor struct {
	noopEncryptor
	observe func([]float32)
}

func (e observingEncryptor) EncryptFlat(v []float32) ([]byte, error) {
	e.observe(v)
	return e.noopEncryptor.EncryptFlat(v)
}

func TestCaptureRetryRegistersRebuiltVectorBeforeEncrypting(t *testing.T) {
	e := shiftedEmbedder{&resyncEmbedder{version: "v1"}}
	cc := &resyncConsole{engineVersion: "v2"}
	s := newResyncService(e, cc)
	s.Ledger = ledger.New(16)
	var seen []ledger.Entry
	d := s.Dependencies()
	d.Encryptor = observingEncryptor{observe: func(v []float32) {
		got, sim, ok := s.Ledger.Nearest(testPartition, v)
		if !ok || sim < 0.999 {
			t.Errorf("no ledger entry for the vector being encrypted: %+v sim=%v ok=%v", got, sim, ok)
		}
		seen = append(seen, got)
	}}
	s.SetDependencies(d)

	resp, err := s.Handle(t.Context(), &domain.CaptureRequest{Insight: "retried"})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0].Kind != ledger.KindPending || seen[1].Kind != ledger.KindPending || seen[0].ID != seen[1].ID || seen[1].ID != resp.RecordID {
		t.Fatalf("entries seen while encrypting = %+v", seen)
	}
	got, ok := s.Ledger.Get(testPartition, resp.RecordID)
	if !ok || got.Kind != ledger.KindCapture || !slices.Equal(got.Vec, []float32{0, 1}) {
		t.Fatalf("final entry = %+v, %v", got, ok)
	}
}

// A capture that needed a centroid resync and was stored on the retry is a
// confirmed capture, not a pending one.
func TestRetriedCaptureIsConfirmed(t *testing.T) {
	e := &resyncEmbedder{version: "v1"}
	c := &resyncConsole{engineVersion: "v2"}
	s := newCaptureWithLedger(t, e, c, ledger.New(8))
	resp, err := s.Handle(t.Context(), &domain.CaptureRequest{Insight: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if c.insertCalls != 2 {
		t.Fatalf("insert calls = %d, want 2 (rejected, then retried)", c.insertCalls)
	}
	if got, ok := s.Ledger.Get(testPartition, resp.RecordID); !ok || got.Kind != ledger.KindCapture {
		t.Fatalf("ledger entry = %+v, %v; want a confirmed capture", got, ok)
	}
}

// evictDuringResyncConsole floods the ledger while the centroid set is
// refetched, then fails the retried insert.
type evictDuringResyncConsole struct {
	*resyncConsole
	l       *ledger.Ledger
	inserts int
	lastID  string
}

func (c *evictDuringResyncConsole) Centroids(ctx context.Context) (*console.CentroidSet, error) {
	for i := range 5 {
		c.l.Add(testPartition, ledger.Entry{ID: fmt.Sprintf("noise-%d", i), Kind: ledger.KindRecall, Insight: "noise", At: time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC)})
	}
	return c.resyncConsole.Centroids(ctx)
}

func (c *evictDuringResyncConsole) Insert(ctx context.Context, item console.InsertItem) (string, error) {
	c.inserts++
	c.lastID = item.ID
	if c.inserts == 1 {
		return c.resyncConsole.Insert(ctx, item)
	}
	return "", errors.New("console unavailable")
}

// The retry after a centroid resync registers the capture as pending again, so a
// failed retry still guards the text even if the first pending entry was evicted.
func TestFailedRetryStaysPendingEvenAfterEviction(t *testing.T) {
	e := &resyncEmbedder{version: "v1"}
	l := ledger.New(4)
	c := &evictDuringResyncConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}, l: l}
	s := newCaptureWithLedger(t, e, c, l)
	if _, err := s.Handle(t.Context(), &domain.CaptureRequest{Insight: "x"}); err == nil {
		t.Fatal("capture unexpectedly succeeded")
	}
	if got, ok := l.Get(testPartition, c.lastID); !ok || got.Kind != ledger.KindPending {
		t.Fatalf("ledger entry after the failed retry = %+v, %v; want a pending entry", got, ok)
	}
}
