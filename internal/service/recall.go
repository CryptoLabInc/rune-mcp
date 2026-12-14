package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/CryptoLabInc/rune-mcp/internal/adapters/console"
	"github.com/CryptoLabInc/rune-mcp/internal/adapters/embedder"
	"github.com/CryptoLabInc/rune-mcp/internal/domain"
	"github.com/CryptoLabInc/rune-mcp/internal/ledger"
	"github.com/CryptoLabInc/rune-mcp/internal/lifecycle"
	"github.com/CryptoLabInc/rune-mcp/internal/policy"
)

// RecallService orchestrates the recall flow.
type RecallService struct {
	Console  console.Client
	Embedder embedder.Client
	State    *lifecycle.Manager
	Now      func() time.Time
	// Ledger is the session ledger shared with capture; Partition names the
	// partition of the current capture generation.
	Ledger    *ledger.Ledger
	Partition func() string
}

// NewRecallService constructs with default clock.
func NewRecallService() *RecallService {
	return &RecallService{Now: time.Now}
}

// External-IO call deadlines (per call, not aggregate).
//   - embedder: runed <100ms warm; 10s tolerates ggml cold start.
//   - console Search: the console runs the blind search + FHE decrypt against
//     runespace, the heaviest hop; 30s upper bound.
//
// var, not const, so tests can shrink the embedder bound.
var (
	embedderCallTimeout  = 10 * time.Second
	consoleSearchTimeout = 30 * time.Second
)

// Handle runs the recall flow: refuse a query that repeats a session insight,
// embed the query (with the model's query-side instruction prefix, see
// policy.QueryText), search once, recency-weight the hits, truncate to topK,
// then record and group the results locally.
func (s *RecallService) Handle(ctx context.Context, args *domain.RecallArgs) (*domain.RecallResult, error) {
	partition := s.partition()
	if err := s.checkTripwire(ctx, partition, args.Query); err != nil {
		return nil, err
	}
	embedCtx, cancel := context.WithTimeout(ctx, embedderCallTimeout)
	vec, err := s.Embedder.EmbedSingle(embedCtx, policy.QueryText(args.Query))
	cancel()
	if err != nil {
		return nil, fmt.Errorf("embed query: %w", err)
	}

	topK := args.TopK
	if topK <= 0 {
		topK = 5
	}

	hits, err := s.search(ctx, vec, topK)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}

	hits = policy.ApplyRecencyWeighting(hits, s.Now())
	if len(hits) > topK {
		hits = hits[:topK]
	}
	hits = s.recordAndGroup(ctx, partition, hits)

	return buildResult(hits), nil
}

func (s *RecallService) partition() string {
	if s.Partition == nil {
		return ""
	}
	return s.Partition()
}

// checkTripwire refuses, before anything reaches the Console, a query whose
// bare embedding nearly matches an insight captured (or being captured) or
// recalled in this session.
func (s *RecallService) checkTripwire(ctx context.Context, partition, query string) error {
	if s.Ledger == nil || partition == "" {
		return nil
	}
	fillMissingVectors(ctx, s.Embedder, s.Ledger, partition)
	vecs, err := embedBare(ctx, s.Embedder, []string{query})
	if err != nil {
		return fmt.Errorf("embed query: %w", err)
	}
	if _, sim, ok := s.Ledger.Nearest(partition, vecs[0]); ok && sim >= policy.RecallTripwireCos {
		return domain.ErrRecallLooksLikeDedup
	}
	return nil
}

// recordAndGroup records the results in the session ledger and groups those
// that look like the same matter. It never adds or drops a result, and logs
// counts only.
func (s *RecallService) recordAndGroup(ctx context.Context, partition string, hits []domain.SearchHit) []domain.SearchHit {
	if len(hits) == 0 {
		return hits
	}
	vecs := make([][]float32, len(hits))
	var texts []string
	var pending []int
	for i, h := range hits {
		if strings.TrimSpace(h.Insight) == "" {
			continue
		}
		s.Ledger.Add(partition, ledger.Entry{ID: h.RecordID, Kind: ledger.KindRecall, Insight: h.Insight, At: h.Timestamp})
		if e, ok := s.Ledger.Get(partition, h.RecordID); ok && len(e.Vec) > 0 {
			vecs[i] = e.Vec
			continue
		}
		texts = append(texts, h.Insight)
		pending = append(pending, i)
	}
	if len(texts) > 0 {
		if out, err := embedBare(ctx, s.Embedder, texts); err == nil {
			for j, i := range pending {
				vecs[i] = out[j]
				s.Ledger.SetVector(partition, hits[i].RecordID, out[j])
			}
		}
	}
	unembedded := 0
	for _, v := range vecs {
		if len(v) == 0 {
			unembedded++
		}
	}
	hits, groups := policy.GroupSameMatter(hits, vecs, policy.TauAssoc, s.Now())
	grouped := 0
	for _, h := range hits {
		if h.Group > 0 {
			grouped++
		}
	}
	slog.Info("recall: top-k duplicate occupancy", "results", len(hits), "groups", groups, "grouped", grouped, "duplicates", grouped-groups, "unembedded", unembedded)
	return hits
}

// topKLimitErr returns a domain TOPK_LIMIT error if err wraps a console top_k
// limit rejection, else nil. A top_k over the token's role limit is
// deterministic, so recall aborts and surfaces a distinct, actionable error
// instead of a generic INVALID_INPUT.
func topKLimitErr(err error) *domain.RuneError {
	var ve *console.Error
	if errors.As(err, &ve) && ve.Code == console.ErrConsoleTopKExceeded.Code {
		return &domain.RuneError{
			Code:      domain.CodeTopKLimit,
			Message:   ve.Message,
			Retryable: false,
		}
	}
	return nil
}

// search runs one console Search and resolves each hit's (already plaintext)
// metadata into a SearchHit. The console does the whole blind search + FHE
// decrypt + metadata open internally.
func (s *RecallService) search(ctx context.Context, vec []float32, topk int) ([]domain.SearchHit, error) {
	searchCtx, cancel := context.WithTimeout(ctx, consoleSearchTimeout)
	hits, err := searchWithRecovery(searchCtx, s.State, s.Console, vec, topk)
	cancel()
	if err != nil {
		if te := topKLimitErr(err); te != nil {
			return nil, te
		}
		var ce *console.Error
		if errors.As(err, &ce) && ce.Code == console.ErrConsoleDecryption.Code {
			return nil, &domain.RuneError{
				Code:      domain.CodeConsoleDecryption,
				Message:   "metadata integrity check failed",
				Retryable: false,
			}
		}
		slog.Warn("recall: console search failed", "err", err)
		return nil, fmt.Errorf("console search: %w", err)
	}
	slog.Info("recall: console search returned", "hits", len(hits), "topk", topk)
	return resolveHits(hits), nil
}

// resolveHits converts console hits into SearchHits. The console already decrypted
// the FHE scores and opened the metadata envelope, so Hit.Metadata is plaintext
// JSON — we just parse it. The record_id is the plaintext hit id, not a metadata
// field.
func resolveHits(hits []console.Hit) []domain.SearchHit {
	out := make([]domain.SearchHit, 0, len(hits))
	for _, h := range hits {
		if h.Metadata == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(h.Metadata), &m); err != nil {
			continue
		}
		out = append(out, toSearchHit(h.ID, m, h.Score))
	}
	return out
}

// toSearchHit maps a hit id + decrypted metadata + score into a domain.SearchHit.
func toSearchHit(id string, metadata map[string]any, score float64) domain.SearchHit {
	ts, _ := policy.RecordTime(metadata)
	return domain.SearchHit{
		RecordID:  id,
		Author:    strFromMap(metadata, "author", ""),
		Insight:   strFromMap(metadata, "insight", ""),
		Context:   strFromMap(metadata, "context", ""),
		Score:     score,
		Metadata:  metadata,
		Timestamp: ts,
	}
}

func strFromMap(m map[string]any, key, def string) string {
	if v, ok := m[key].(string); ok && v != "" {
		return v
	}
	return def
}

// buildResult assembles the final recall response.
func buildResult(results []domain.SearchHit) *domain.RecallResult {
	entries := make([]domain.RecallEntry, len(results))
	for i, h := range results {
		entries[i] = domain.RecallEntry{
			RecordID:      h.RecordID,
			Author:        h.Author,
			Insight:       h.Insight,
			Context:       h.Context,
			Score:         h.Score,
			AdjustedScore: h.AdjustedScore,
			Group:         h.Group,
			GroupLabel:    h.GroupLabel,
		}
		if !h.Timestamp.IsZero() {
			entries[i].Timestamp = h.Timestamp.UTC().Format(time.RFC3339)
		}
	}

	return &domain.RecallResult{
		OK:      true,
		Found:   len(results),
		Results: entries,
	}
}
