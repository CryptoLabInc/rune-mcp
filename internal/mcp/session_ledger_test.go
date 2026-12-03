package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/CryptoLabInc/rune-mcp/internal/adapters/console"
	"github.com/CryptoLabInc/rune-mcp/internal/adapters/embedder"
	"github.com/CryptoLabInc/rune-mcp/internal/ledger"
	"github.com/CryptoLabInc/rune-mcp/internal/lifecycle"
	"github.com/CryptoLabInc/rune-mcp/internal/mcp"
	"github.com/CryptoLabInc/rune-mcp/internal/service"
)

type ledgerConsole struct {
	console.Client
	mu       sync.Mutex
	searches int
	hits     []console.Hit
}

func (c *ledgerConsole) Insert(_ context.Context, item console.InsertItem) (string, error) {
	return item.ID, nil
}

func (c *ledgerConsole) Search(context.Context, []float32, int) ([]console.Hit, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.searches++
	return c.hits, nil
}

func (c *ledgerConsole) searchCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.searches
}

func (*ledgerConsole) Endpoint() string { return "console.test:443" }
func (*ledgerConsole) Close() error     { return nil }

// ledgerEmbedder gives every text the same direction, so every pair is similar.
type ledgerEmbedder struct{ embedder.Client }

func (ledgerEmbedder) EmbedRoute(context.Context, string) (embedder.Routed, error) {
	return embedder.Routed{Vector: []float32{1, 0}, ClusterID: 1, CentroidSetVersion: "v1"}, nil
}

func (ledgerEmbedder) EmbedSingle(context.Context, string) ([]float32, error) {
	return []float32{0, 1}, nil
}

func (ledgerEmbedder) EmbedBatch(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{1, 0}
	}
	return out, nil
}

func (ledgerEmbedder) Close() error { return nil }

type ledgerEncryptor struct{}

func (ledgerEncryptor) EncryptFlat([]float32) ([]byte, error)      { return []byte{1}, nil }
func (ledgerEncryptor) EncryptClustered([]float32) ([]byte, error) { return []byte{2}, nil }

func ledgerSession(t *testing.T) (*sdkmcp.ClientSession, *ledgerConsole) {
	t.Helper()
	state := lifecycle.NewManager()
	state.SetState(lifecycle.StateActive)
	c := &ledgerConsole{}
	l := ledger.New(ledger.DefaultMax)
	capture := service.NewCaptureService()
	capture.State = state
	capture.Ledger = l
	capture.SetDependencies(service.CaptureDependencies{
		Console:      c,
		Embedder:     ledgerEmbedder{},
		Encryptor:    ledgerEncryptor{},
		Capabilities: []string{"metadata_envelope_v2"},
		AgentID:      "agent",
		AgentDEK:     bytes.Repeat([]byte{7}, 32),
	})
	recall := service.NewRecallService()
	recall.State = state
	recall.Console = c
	recall.Embedder = ledgerEmbedder{}
	recall.Ledger = l
	recall.Partition = capture.LedgerPartition
	return sessionWithDeps(t, &mcp.Deps{State: state, Capture: capture, Recall: recall, Lifecycle: service.NewLifecycleService()}), c
}

func callJSON(t *testing.T, cs *sdkmcp.ClientSession, name string, args map[string]any, out any) *sdkmcp.CallToolResult {
	t.Helper()
	result, err := cs.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(result.Content[0].(*sdkmcp.TextContent).Text), out); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCaptureRelatedAtMCPBoundary(t *testing.T) {
	cs, c := ledgerSession(t)
	var first, second struct {
		OK       bool   `json:"ok"`
		RecordID string `json:"record_id"`
		Related  []struct {
			RecordID   string  `json:"record_id"`
			Insight    string  `json:"insight"`
			Similarity float64 `json:"similarity"`
		} `json:"related"`
	}
	callJSON(t, cs, "capture", map[string]any{"insight": "use sqlite for the console store"}, &first)
	result := callJSON(t, cs, "capture", map[string]any{"insight": "keep sqlite for the console store"}, &second)
	if result.IsError || !second.OK || len(second.Related) != 1 {
		t.Fatalf("second capture = %+v", second)
	}
	if got := second.Related[0]; got.RecordID != first.RecordID || got.Insight != "use sqlite for the console store" || got.Similarity != 1 {
		t.Fatalf("related = %+v, want the first capture", got)
	}
	if result.StructuredContent == nil {
		t.Fatal("structured content missing")
	}
	if n := c.searchCount(); n != 0 {
		t.Fatalf("capture called Console Search %d times", n)
	}

	tools, err := cs.ListTools(t.Context(), &sdkmcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "capture" {
			continue
		}
		raw, _ := json.Marshal(tool.OutputSchema)
		var schema struct {
			Properties map[string]struct {
				Items struct {
					Properties map[string]any `json:"properties"`
				} `json:"items"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		related, ok := schema.Properties["related"]
		if !ok {
			t.Fatalf("output schema lacks related: %s", raw)
		}
		for _, key := range []string{"record_id", "memory_id", "insight", "similarity"} {
			if _, ok := related.Items.Properties[key]; !ok {
				t.Errorf("related items lack %q: %s", key, raw)
			}
		}
	}
}

func TestRecallGroupsAtMCPBoundary(t *testing.T) {
	cs, c := ledgerSession(t)
	c.hits = []console.Hit{
		{ID: "old", Score: 0.9, Metadata: `{"timestamp":"2026-11-01T00:00:00Z","insight":"we chose sqlite"}`},
		{ID: "new", Score: 0.5, Metadata: `{"timestamp":"2026-11-07T00:00:00Z","insight":"we moved off sqlite"}`},
	}
	var out struct {
		OK      bool `json:"ok"`
		Found   int  `json:"found"`
		Results []struct {
			RecordID   string `json:"record_id"`
			Timestamp  string `json:"timestamp"`
			Group      int    `json:"group"`
			GroupLabel string `json:"group_label"`
		} `json:"results"`
	}
	result := callJSON(t, cs, "recall", map[string]any{"query": "which database", "topk": 2}, &out)
	if result.IsError || !out.OK || out.Found != 2 {
		t.Fatalf("recall = %+v", out)
	}
	first, second := out.Results[0], out.Results[1]
	if first.RecordID != "new" || first.Group != 1 || first.GroupLabel != "possibly same matter, newer" || first.Timestamp != "2026-11-07T00:00:00Z" {
		t.Fatalf("first = %+v", first)
	}
	if second.RecordID != "old" || second.Group != 1 || second.GroupLabel != "possibly same matter, older" {
		t.Fatalf("second = %+v", second)
	}
}

func TestRecallRefusedAtMCPBoundary(t *testing.T) {
	cs, c := ledgerSession(t)
	var captured struct {
		OK bool `json:"ok"`
	}
	callJSON(t, cs, "capture", map[string]any{"insight": "we pin the console to sqlite"}, &captured)
	var refused struct {
		OK    bool `json:"ok"`
		Error struct {
			Code         string `json:"code"`
			Retryable    bool   `json:"retryable"`
			RecoveryHint string `json:"recovery_hint"`
		} `json:"error"`
	}
	result := callJSON(t, cs, "recall", map[string]any{"query": "we pin the console to sqlite"}, &refused)
	if !captured.OK || !result.IsError || refused.OK || refused.Error.Code != "RECALL_LOOKS_LIKE_DEDUP" || refused.Error.Retryable || refused.Error.RecoveryHint == "" {
		t.Fatalf("recall = %+v", refused)
	}
	if n := c.searchCount(); n != 0 {
		t.Fatalf("refused recall reached Console Search %d times", n)
	}
}
