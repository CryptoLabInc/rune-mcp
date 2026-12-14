package service

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/CryptoLabInc/rune-mcp/internal/adapters/console"
	"github.com/CryptoLabInc/rune-mcp/internal/adapters/embedder"
	"github.com/CryptoLabInc/rune-mcp/internal/ledger"
)

// newCaptureWithLedger is newLedgerCapture with a caller-supplied ledger.
func newCaptureWithLedger(t *testing.T, e embedder.Client, c console.Client, l *ledger.Ledger) *CaptureService {
	t.Helper()
	s := NewCaptureService()
	s.Ledger = l
	s.SetDependencies(CaptureDependencies{
		Console:      c,
		Embedder:     e,
		Encryptor:    noopEncryptor{},
		Capabilities: []string{"metadata_envelope_v2"},
		AgentID:      "agent-test",
		AgentDEK:     bytes.Repeat([]byte{7}, 32),
	})
	clock := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time {
		clock = clock.Add(time.Minute)
		return clock
	}
	return s
}

// One catch-up embedding covers at most lazyEmbedMax (32) entries, newest first.
func TestLazyEmbedBoundsOneBatch(t *testing.T) {
	if lazyEmbedMax != 32 {
		t.Fatalf("lazyEmbedMax = %d, want 32", lazyEmbedMax)
	}
	e := &vectorEmbedder{}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newCaptureWithLedger(t, e, c, ledger.New(100))
	for i := range 40 {
		s.Ledger.Add(testPartition, ledger.Entry{ID: fmt.Sprintf("hit-%02d", i), Kind: ledger.KindRecall, Insight: fmt.Sprintf("insight %02d", i), At: time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC)})
	}
	capture(t, s, "new insight")
	b := e.batchCalls()
	if len(b) == 0 || len(b) > 1 || len(b[0]) != 32 {
		t.Fatalf("EmbedBatch calls = %v; want one batch of 32", b)
	}
	if got := len(s.Ledger.Missing(testPartition)); got != 8 {
		t.Fatalf("%d entries still without a vector, want the 8 oldest", got)
	}
}

type fixedEmbedder struct {
	stubEmbedder
	out [][]float32
}

func (e *fixedEmbedder) EmbedBatch(context.Context, []string) ([][]float32, error) { return e.out, nil }

func TestEmbedBareValidatesTheEmbedder(t *testing.T) {
	ctx := t.Context()
	if _, err := embedBare(ctx, nil, []string{"a"}); err == nil {
		t.Fatal("nil embedder accepted")
	}
	if _, err := embedBare(ctx, &fixedEmbedder{out: nil}, []string{"a"}); err == nil {
		t.Fatal("vector-count mismatch accepted")
	}
	if _, err := embedBare(ctx, &fixedEmbedder{out: [][]float32{{}}}, []string{"a"}); err == nil {
		t.Fatal("empty vector accepted")
	}
}

type hangingEmbedder struct{ stubEmbedder }

func (*hangingEmbedder) EmbedBatch(ctx context.Context, _ []string) ([][]float32, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A hung embedder is cut off at embedderCallTimeout, not at the caller's deadline.
func TestEmbedBareIsBounded(t *testing.T) {
	prev := embedderCallTimeout
	embedderCallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { embedderCallTimeout = prev })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := embedBare(ctx, &hangingEmbedder{}, []string{"a"}); err == nil {
		t.Fatal("hung embedder returned no error")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("embedBare waited %v for a hung embedder; want about %v", took, embedderCallTimeout)
	}
}

func TestFillMissingVectorsUsesEachEntrysOwnVector(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"older": {1, 0, 0, 0}, "newer": {0, 1, 0, 0}, "new insight": {0, 1, 0, 0}}}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, c)
	s.Ledger.Add(testPartition, ledger.Entry{ID: "e1", Kind: ledger.KindRecall, Insight: "older", At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
	s.Ledger.Add(testPartition, ledger.Entry{ID: "e2", Kind: ledger.KindRecall, Insight: "newer", At: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)})
	resp := capture(t, s, "new insight")
	if got := relatedIDs(resp.Related); len(got) != 1 || got[0] != "e2" {
		t.Fatalf("related = %v, want only e2", got)
	}
}

func TestFailedCatchUpEmbeddingLogsNoContent(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	e := &vectorEmbedder{batchErr: fmt.Errorf("runed unavailable")}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, c)
	s.Ledger.Add(testPartition, ledger.Entry{ID: "e1", Kind: ledger.KindRecall, Insight: "very private recalled text", At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
	capture(t, s, "new insight")
	if strings.Contains(buf.String(), "very private recalled text") {
		t.Fatalf("log output contains ledger content:\n%s", buf.String())
	}
}
