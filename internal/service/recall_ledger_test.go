package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

var recallNow = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

type recallConsole struct {
	console.Client
	mu    sync.Mutex
	hits  []console.Hit
	topKs []int
}

func (c *recallConsole) Search(_ context.Context, _ []float32, topK int) ([]console.Hit, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.topKs = append(c.topKs, topK)
	return c.hits, nil
}

func (c *recallConsole) searches() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.topKs)
}

func recordJSON(t *testing.T, insight string, timestamp any) string {
	t.Helper()
	m := map[string]any{"insight": insight}
	if timestamp != nil {
		m["timestamp"] = timestamp
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func at(hour int) string {
	return time.Date(2026, 11, 8, hour, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
}

func newLedgerRecall(e *vectorEmbedder, c console.Client) *RecallService {
	s := NewRecallService()
	s.Console = c
	s.Embedder = e
	s.Now = func() time.Time { return recallNow }
	s.Ledger = ledger.New(16)
	s.Ledger.Partition(testPartition)
	s.Partition = func() string { return testPartition }
	return s
}

func sameMatterFixture(t *testing.T) (*vectorEmbedder, *recallConsole) {
	e := &vectorEmbedder{vectors: map[string][]float32{
		"old decision":  {1, 0, 0, 0},
		"other topic":   {0, 1, 0, 0},
		"new decision":  {0.95, 0.31225, 0, 0},
		"another topic": {0, 0, 1, 0},
	}}
	c := &recallConsole{hits: []console.Hit{
		{ID: "A", Score: 0.9, Metadata: recordJSON(t, "old decision", at(1))},
		{ID: "B", Score: 0.8, Metadata: recordJSON(t, "other topic", at(5))},
		{ID: "C", Score: 0.7, Metadata: recordJSON(t, "new decision", at(9))},
		{ID: "D", Score: 0.6, Metadata: recordJSON(t, "another topic", at(3))},
	}}
	return e, c
}

func resultIDs(r *domain.RecallResult) []string {
	out := make([]string, len(r.Results))
	for i, e := range r.Results {
		out[i] = e.RecordID
	}
	return out
}

func hitBatches(e *vectorEmbedder, insights ...string) int {
	n := 0
	for _, batch := range e.batchCalls() {
		for _, text := range batch {
			if slices.Contains(insights, text) {
				n++
				break
			}
		}
	}
	return n
}

func TestRecallReturnsSealedTimestamp(t *testing.T) {
	e := &vectorEmbedder{}
	c := &recallConsole{hits: []console.Hit{
		{ID: "nano", Score: 0.9, Metadata: recordJSON(t, "a", "2026-11-08T01:02:03.456789Z")},
		{ID: "unix", Score: 0.8, Metadata: recordJSON(t, "b", float64(time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC).Unix()))},
		{ID: "none", Score: 0.7, Metadata: recordJSON(t, "c", nil)},
	}}
	s := newLedgerRecall(e, c)
	got, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "when", TopK: 3})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"nano": "2026-11-08T01:02:03Z", "unix": "2026-11-07T00:00:00Z", "none": ""}
	for _, entry := range got.Results {
		if entry.Timestamp != want[entry.RecordID] {
			t.Errorf("%s timestamp = %q, want %q", entry.RecordID, entry.Timestamp, want[entry.RecordID])
		}
	}
}

func TestRecallGroupsSameMatterNewestFirst(t *testing.T) {
	e, c := sameMatterFixture(t)
	s := newLedgerRecall(e, c)
	got, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "what did we decide", TopK: 4})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"C", "B", "A", "D"}; !slices.Equal(resultIDs(got), want) {
		t.Fatalf("order = %v, want %v", resultIDs(got), want)
	}
	if got.Found != 4 || len(got.Results) != 4 {
		t.Fatalf("found=%d results=%d; grouping must not drop entries", got.Found, len(got.Results))
	}
	labels := map[string][2]any{"C": {1, policy.GroupLabelNewer}, "A": {1, policy.GroupLabelOlder}, "B": {0, ""}, "D": {0, ""}}
	for _, entry := range got.Results {
		if want := labels[entry.RecordID]; entry.Group != want[0] || entry.GroupLabel != want[1] {
			t.Errorf("%s: group=%d label=%q, want %v", entry.RecordID, entry.Group, entry.GroupLabel, want)
		}
	}
	if !slices.Equal(c.topKs, []int{4}) {
		t.Fatalf("Search topK = %v, want exactly [4]", c.topKs)
	}
	for _, id := range []string{"A", "B", "C", "D"} {
		entry, ok := s.Ledger.Get(testPartition, id)
		if !ok || entry.Kind != ledger.KindRecall || len(entry.Vec) == 0 || entry.At.IsZero() {
			t.Errorf("ledger entry %s = %+v, %v", id, entry, ok)
		}
	}
}

func TestRecallEmbedsAtMostKAndReusesCache(t *testing.T) {
	e, c := sameMatterFixture(t)
	s := newLedgerRecall(e, c)
	insights := []string{"old decision", "other topic", "new decision", "another topic"}
	for range 2 {
		if _, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "what did we decide", TopK: 4}); err != nil {
			t.Fatal(err)
		}
	}
	if n := hitBatches(e, insights...); n != 1 {
		t.Fatalf("result embeddings ran %d times, want once (cached by record id)", n)
	}
	for _, batch := range e.batchCalls() {
		if len(batch) > 4 {
			t.Fatalf("embedded %d texts for 4 results", len(batch))
		}
	}
}

func TestRecallKeepsEveryResultWhenEmbeddingFails(t *testing.T) {
	e, c := sameMatterFixture(t)
	e.batchErr = errors.New("runed unavailable")
	s := newLedgerRecall(e, c)
	s.Ledger = nil
	got, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "what did we decide", TopK: 4})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"A", "B", "C", "D"}; !slices.Equal(resultIDs(got), want) {
		t.Fatalf("order = %v, want rerank order %v", resultIDs(got), want)
	}
	for _, entry := range got.Results {
		if entry.Group != 0 {
			t.Fatalf("grouped without vectors: %+v", entry)
		}
	}
}

func TestRecallTelemetryLogsCountsOnly(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	e, c := sameMatterFixture(t)
	c.hits = append(c.hits, console.Hit{ID: "E", Score: 0.5, Metadata: recordJSON(t, "", at(2))})
	s := newLedgerRecall(e, c)
	if _, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "what did we decide", TopK: 5}); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, "top-k duplicate occupancy") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("telemetry lines = %d, want 1:\n%s", len(lines), buf.String())
	}
	if want := `msg="recall: top-k duplicate occupancy" results=5 groups=1 grouped=2 duplicates=1 unembedded=1`; !strings.HasSuffix(lines[0], want) {
		t.Errorf("telemetry %q, want counts only: %s", lines[0], want)
	}
	for _, secret := range []string{"decision", "topic", "what did we decide"} {
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("log output contains content %q:\n%s", secret, buf.String())
		}
	}
	if _, ok := s.Ledger.Get(testPartition, "E"); ok {
		t.Fatal("a result without an insight was recorded")
	}
}

func TestWhitespaceInsightIsNotRecorded(t *testing.T) {
	e := &vectorEmbedder{}
	c := &recallConsole{hits: []console.Hit{{ID: "W", Score: 0.9, Metadata: recordJSON(t, "   ", at(1))}}}
	s := newLedgerRecall(e, c)
	if _, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "q", TopK: 3}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Ledger.Get(testPartition, "W"); ok {
		t.Fatal("a whitespace-only result was recorded")
	}
}

func TestEmptyRecallLogsNoOccupancy(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	s := newLedgerRecall(&vectorEmbedder{}, &recallConsole{})
	if _, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "q", TopK: 3}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "top-k duplicate occupancy") {
		t.Fatalf("telemetry for an empty result:\n%s", buf.String())
	}
}

func TestRecallTimestampNormalisedToUTC(t *testing.T) {
	c := &recallConsole{hits: []console.Hit{{ID: "tz", Score: 0.9, Metadata: recordJSON(t, "an insight", "2026-11-08T09:00:00+09:00")}}}
	s := newLedgerRecall(&vectorEmbedder{}, c)
	got, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "q", TopK: 3})
	if err != nil {
		t.Fatal(err)
	}
	if got.Results[0].Timestamp != "2026-11-08T00:00:00Z" {
		t.Fatalf("timestamp = %q, want 2026-11-08T00:00:00Z", got.Results[0].Timestamp)
	}
}

// Only the top-k results are recorded, embedded and grouped.
func TestRecallRecordsOnlyTheTopK(t *testing.T) {
	c := &recallConsole{}
	for i := range 6 {
		c.hits = append(c.hits, console.Hit{ID: fmt.Sprintf("h%d", i), Score: 0.9 - float64(i)/10, Metadata: recordJSON(t, fmt.Sprintf("insight %d", i), at(i+1))})
	}
	s := newLedgerRecall(&vectorEmbedder{}, c)
	got, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "q", TopK: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Results) != 3 {
		t.Fatalf("results = %d, want 3", len(got.Results))
	}
	n := 0
	for i := range 6 {
		if _, ok := s.Ledger.Get(testPartition, fmt.Sprintf("h%d", i)); ok {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d results recorded in the ledger, want 3", n)
	}
}

// With some results cached and some freshly embedded, each fresh vector lands on
// its own result.
func TestRecallMixedCachedAndFreshVectors(t *testing.T) {
	e := &vectorEmbedder{vectors: map[string][]float32{
		"old decision":      {1, 0, 0, 0},
		"same matter again": {1, 0, 0, 0},
		"unrelated topic":   {0, 1, 0, 0},
	}}
	c := &recallConsole{hits: []console.Hit{
		{ID: "A", Score: 0.9, Metadata: recordJSON(t, "old decision", at(1))},
		{ID: "B", Score: 0.8, Metadata: recordJSON(t, "same matter again", at(2))},
		{ID: "C", Score: 0.7, Metadata: recordJSON(t, "unrelated topic", at(3))},
	}}
	s := newLedgerRecall(e, c)
	s.Ledger.Add(testPartition, ledger.Entry{ID: "A", Kind: ledger.KindRecall, Insight: "old decision", At: time.Date(2026, 11, 8, 1, 0, 0, 0, time.UTC), Vec: []float32{1, 0, 0, 0}})
	got, err := s.Handle(t.Context(), &domain.RecallArgs{Query: "q", TopK: 3})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]int{}
	for _, r := range got.Results {
		byID[r.RecordID] = r.Group
	}
	if byID["A"] == 0 || byID["A"] != byID["B"] || byID["C"] != 0 {
		t.Fatalf("groups = %v, want A and B together and C alone", byID)
	}
}

type switchOnSearchConsole struct {
	*recallConsole
	onSearch func()
}

func (c *switchOnSearchConsole) Search(ctx context.Context, vec []float32, topK int) ([]console.Hit, error) {
	if c.onSearch != nil {
		c.onSearch()
	}
	return c.recallConsole.Search(ctx, vec, topK)
}

// Results of a recall that started in one workspace never enter another
// workspace's ledger.
func TestRecallFinishingAfterWorkspaceChangeStaysOut(t *testing.T) {
	e := &vectorEmbedder{}
	s, r, c := sessionPair(t, e, &privacyConsole{resyncConsole: &resyncConsole{engineVersion: "v2"}})
	c.hits = []console.Hit{{ID: "hit-1", Score: 0.9, Metadata: recordJSON(t, "an insight", at(1))}}
	r.Console = &switchOnSearchConsole{recallConsole: c, onSearch: func() {
		d := s.Dependencies()
		d.AgentID = "agent-next"
		s.SetDependencies(d)
	}}
	if _, err := r.Handle(t.Context(), &domain.RecallArgs{Query: "q", TopK: 3}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{testPartition, "agent-next|fake"} {
		if _, ok := s.Ledger.Get(p, "hit-1"); ok {
			t.Fatalf("a result from the old workspace was recorded in %s", p)
		}
	}
}
