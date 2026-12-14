package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CryptoLabInc/rune-mcp/internal/adapters/console"
	"github.com/CryptoLabInc/rune-mcp/internal/adapters/embedder"
	"github.com/CryptoLabInc/rune-mcp/internal/domain"
	"github.com/CryptoLabInc/rune-mcp/internal/ledger"
)

const testPartition = "agent-test|fake"

// vectorEmbedder returns a fixed vector per text, so similarity is under test control.
type vectorEmbedder struct {
	stubEmbedder
	vectors map[string][]float32

	mu          sync.Mutex
	batches     [][]string
	singleTexts []string
	batchErr    error
}

func (e *vectorEmbedder) vector(text string) []float32 {
	if v, ok := e.vectors[text]; ok {
		return slices.Clone(v)
	}
	return []float32{0, 0, 0, 1}
}

func (e *vectorEmbedder) EmbedRoute(_ context.Context, text string) (embedder.Routed, error) {
	return embedder.Routed{Vector: e.vector(text), ClusterID: 3, CentroidSetVersion: "v2"}, nil
}

func (e *vectorEmbedder) EmbedBatch(_ context.Context, texts []string) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.batches = append(e.batches, slices.Clone(texts))
	if e.batchErr != nil {
		return nil, e.batchErr
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		out[i] = e.vector(text)
	}
	return out, nil
}

func (e *vectorEmbedder) EmbedSingle(_ context.Context, text string) ([]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.singleTexts = append(e.singleTexts, text)
	return []float32{0, 0, 1, 0}, nil
}

func (e *vectorEmbedder) batchCalls() [][]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.batches)
}

type failingInsertConsole struct {
	*privacyConsole
	err error
}

func (c *failingInsertConsole) Insert(ctx context.Context, item console.InsertItem) (string, error) {
	c.items = append(c.items, item)
	return "", c.err
}

func newLedgerCapture(t *testing.T, e embedder.Client, c console.Client) *CaptureService {
	t.Helper()
	s := NewCaptureService()
	s.Ledger = ledger.New(16)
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

func capture(t *testing.T, s *CaptureService, insight string) *domain.CaptureResponse {
	t.Helper()
	resp, err := s.Handle(t.Context(), &domain.CaptureRequest{Insight: insight})
	if err != nil {
		t.Fatalf("capture %q: %v", insight, err)
	}
	return resp
}

func relatedIDs(rs []ledger.Related) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}

func TestCaptureReturnsRelatedFromSessionLedger(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	t.Cleanup(func() {
		if strings.Contains(logs.String(), "sqlite") || strings.Contains(logs.String(), "team secret") {
			t.Errorf("capture logged ledger content:\n%s", logs.String())
		}
	})
	e := &vectorEmbedder{vectors: map[string][]float32{
		"use sqlite for the console store":      {1, 0, 0, 0},
		"keep sqlite but add a downgrade guard": {0.9, 0.43589, 0, 0},
		"rotate the team secret quarterly":      {0, 1, 0, 0},
	}}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, c)

	first := capture(t, s, "use sqlite for the console store")
	if len(first.Related) != 0 {
		t.Fatalf("first capture has related %+v", first.Related)
	}
	second := capture(t, s, "keep sqlite but add a downgrade guard")
	want := []ledger.Related{{ID: first.RecordID, Insight: "use sqlite for the console store", Similarity: 0.9}}
	if !slices.Equal(second.Related, want) {
		t.Fatalf("related = %+v, want %+v", second.Related, want)
	}
	third := capture(t, s, "rotate the team secret quarterly")
	if len(third.Related) != 0 {
		t.Fatalf("unrelated capture has related %+v", third.Related)
	}

	var shape map[string]json.RawMessage
	raw, _ := json.Marshal(second)
	if err := json.Unmarshal(raw, &shape); err != nil {
		t.Fatal(err)
	}
	if _, ok := shape["novelty"]; ok {
		t.Fatal("capture response names novelty")
	}
	var related []map[string]json.RawMessage
	if err := json.Unmarshal(shape["related"], &related); err != nil || len(related) != 1 {
		t.Fatalf("related JSON = %s (%v)", shape["related"], err)
	}
	for _, key := range []string{"record_id", "insight", "similarity"} {
		if _, ok := related[0][key]; !ok {
			t.Errorf("related entry lacks %q: %s", key, shape["related"])
		}
	}
	if _, ok := related[0]["memory_id"]; ok {
		t.Error("related entry carries an empty memory_id")
	}
	raw, _ = json.Marshal(third)
	if bytes.Contains(raw, []byte(`"related"`)) {
		t.Fatalf("empty related serialized: %s", raw)
	}

	if c.searchCalls != 0 || len(e.singleTexts) != 0 {
		t.Fatalf("capture used the plaintext search path: Search=%d EmbedSingle=%d", c.searchCalls, len(e.singleTexts))
	}
	if len(c.items) != 3 {
		t.Fatalf("inserts = %d, want 3: nothing is filtered", len(c.items))
	}
}

func TestCaptureRelatedIsComputedBeforeInsert(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"a": {1, 0, 0, 0}, "b": {1, 0, 0, 0}}}
	c := &switchingConsole{privacyConsole: &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}}
	s := newLedgerCapture(t, e, c)
	c.afterInsert = func() {
		s.Ledger.Add(testPartition, ledger.Entry{ID: "seen-during-insert", Kind: ledger.KindRecall, Insight: "a", At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Vec: []float32{1, 0, 0, 0}})
	}
	first := capture(t, s, "a")
	if len(first.Related) != 0 {
		t.Fatalf("related includes entries added during Insert: %+v", first.Related)
	}
	second := capture(t, s, "b")
	if got, want := relatedIDs(second.Related), []string{first.RecordID, "seen-during-insert"}; !slices.Equal(got, want) {
		t.Fatalf("related = %v, want %v", got, want)
	}
	for _, resp := range []*domain.CaptureResponse{first, second} {
		if slices.Contains(relatedIDs(resp.Related), resp.RecordID) {
			t.Fatal("capture is related to itself")
		}
	}
}

func TestCaptureRelatedTopThreeNewestFirst(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"same decision": {1, 0, 0, 0}}}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, c)
	var ids []string
	for range 4 {
		ids = append(ids, capture(t, s, "same decision").RecordID)
	}
	last := capture(t, s, "same decision")
	if got, want := relatedIDs(last.Related), []string{ids[3], ids[2], ids[1]}; !slices.Equal(got, want) {
		t.Fatalf("related = %v, want newest three %v", got, want)
	}
	if len(c.items) != 5 {
		t.Fatalf("inserts = %d, want 5: repeated captures are each stored", len(c.items))
	}
}

func TestCaptureRecordsEntryOnlyAfterInsert(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"stored": {1, 0, 0, 0}, "rejected": {1, 0, 0, 0}, "next": {1, 0, 0, 0}}}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, c)
	stored := capture(t, s, "stored")
	got, ok := s.Ledger.Get(testPartition, stored.RecordID)
	if !ok || got.Kind != ledger.KindCapture || got.Insight != "stored" || !slices.Equal(got.Vec, []float32{1, 0, 0, 0}) || got.At.IsZero() {
		t.Fatalf("ledger entry = %+v, %v", got, ok)
	}

	failing := &failingInsertConsole{privacyConsole: c, err: &console.Error{Code: console.ErrConsolePermissionDenied.Code}}
	d := s.Dependencies()
	d.Console = failing
	s.SetDependencies(d)
	if _, err := s.Handle(t.Context(), &domain.CaptureRequest{Insight: "rejected"}); err == nil {
		t.Fatal("rejected insert reported success")
	}
	rejectedID := failing.items[len(failing.items)-1].ID
	if got, ok := s.Ledger.Get(testPartition, rejectedID); ok && got.Kind == ledger.KindCapture {
		t.Fatal("failed insert recorded as a capture")
	}

	d.Console = c
	s.SetDependencies(d)
	next := capture(t, s, "next")
	if slices.Contains(relatedIDs(next.Related), rejectedID) {
		t.Fatal("related lists a capture whose insert failed")
	}
	if !slices.Contains(relatedIDs(next.Related), stored.RecordID) {
		t.Fatalf("related = %v, want %s", relatedIDs(next.Related), stored.RecordID)
	}
}

func TestCaptureLedgerFollowsGeneration(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"a": {1, 0, 0, 0}}}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, c)
	if got := s.LedgerPartition(); got != testPartition {
		t.Fatalf("LedgerPartition = %q", got)
	}
	first := capture(t, s, "a")

	d := s.Dependencies()
	s.SetDependencies(d)
	if again := capture(t, s, "a"); !slices.Contains(relatedIDs(again.Related), first.RecordID) {
		t.Fatal("a reboot with the same agent and Console dropped the session ledger")
	}

	d.AgentID = "agent-next"
	s.SetDependencies(d)
	if got := s.LedgerPartition(); got != "agent-next|fake" {
		t.Fatalf("LedgerPartition after switch = %q", got)
	}
	if _, ok := s.Ledger.Get(testPartition, first.RecordID); ok {
		t.Fatal("entries survived a workspace change")
	}
	if fresh := capture(t, s, "a"); len(fresh.Related) != 0 {
		t.Fatalf("new workspace sees old entries: %+v", fresh.Related)
	}
}

func TestCaptureFinishingAfterWorkspaceChangeStaysOut(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"a": {1, 0, 0, 0}}}
	c := &switchingConsole{privacyConsole: &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}}
	s := newLedgerCapture(t, e, c)
	c.afterInsert = func() {
		c.afterInsert = nil
		d := s.Dependencies()
		d.AgentID = "agent-next"
		s.SetDependencies(d)
	}
	resp := capture(t, s, "a")
	for _, p := range []string{testPartition, "agent-next|fake"} {
		if _, ok := s.Ledger.Get(p, resp.RecordID); ok {
			t.Fatalf("capture from the old workspace recorded in %s", p)
		}
	}
}

func TestCaptureEmbedsRecallResultsMissingVectors(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"recalled insight": {1, 0, 0, 0}, "new insight": {1, 0, 0, 0}}}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, c)
	s.Ledger.Add(testPartition, ledger.Entry{ID: "hit-1", Kind: ledger.KindRecall, Insight: "recalled insight", At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})

	resp := capture(t, s, "new insight")
	if got := relatedIDs(resp.Related); !slices.Equal(got, []string{"hit-1"}) {
		t.Fatalf("related = %v, want hit-1", got)
	}
	if batches := e.batchCalls(); len(batches) != 1 || !slices.Equal(batches[0], []string{"recalled insight"}) {
		t.Fatalf("EmbedBatch calls = %v", batches)
	}

	e.batchErr = errors.New("runed unavailable")
	s.Ledger.Add(testPartition, ledger.Entry{ID: "hit-2", Kind: ledger.KindRecall, Insight: "recalled insight", At: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)})
	resp = capture(t, s, "new insight")
	if slices.Contains(relatedIDs(resp.Related), "hit-2") {
		t.Fatal("related used a vector that was never computed")
	}
}

func TestRelatedExcludesOwnID(t *testing.T) {
	e := &vectorEmbedder{}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, c)
	s.Ledger.Add(testPartition, ledger.Entry{ID: "same", Kind: ledger.KindCapture, Insight: "x", At: time.Now(), Vec: []float32{1, 0, 0, 0}})
	d := s.Dependencies()
	if got := s.related(t.Context(), &d, testPartition, "same", []float32{1, 0, 0, 0}); len(got) != 0 {
		t.Fatalf("related listed the capture itself: %+v", got)
	}
}

func TestRelatedSimilarityIsThreeDecimals(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{"first": {1, 0, 0, 0}, "second": {0.8567, 0.51576, 0, 0}}}
	c := &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}}
	s := newLedgerCapture(t, e, c)
	capture(t, s, "first")
	second := capture(t, s, "second")
	if len(second.Related) != 1 || second.Related[0].Similarity != 0.857 {
		t.Fatalf("related = %+v, want similarity 0.857", second.Related)
	}
}

func TestLedgerPartitionNeedsAgentAndConsole(t *testing.T) {
	s := NewCaptureService()
	s.Ledger = ledger.New(4)
	s.SetDependencies(CaptureDependencies{Console: &resyncConsole{engineVersion: "v2"}, AgentID: ""})
	if got := s.LedgerPartition(); got != "" {
		t.Fatalf("empty agent id gave partition %q", got)
	}
	s.SetDependencies(CaptureDependencies{AgentID: "agent"})
	if got := s.LedgerPartition(); got != "" {
		t.Fatalf("nil Console gave partition %q", got)
	}
}
