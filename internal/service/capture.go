// Package service holds the orchestration layer — flows that coordinate adapters
// + policy. MCP tool handlers (internal/mcp/tools.go) delegate to these services;
// business logic lives here, not in handlers.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/CryptoLabInc/rune-mcp/internal/adapters/console"
	"github.com/CryptoLabInc/rune-mcp/internal/adapters/embedder"
	"github.com/CryptoLabInc/rune-mcp/internal/adapters/seal"
	"github.com/CryptoLabInc/rune-mcp/internal/domain"
	"github.com/CryptoLabInc/rune-mcp/internal/ledger"
	"github.com/CryptoLabInc/rune-mcp/internal/lifecycle"
	"github.com/CryptoLabInc/rune-mcp/internal/policy"
)

// CaptureDependencies is one boot generation. SetDependencies owns copies of
// key/capability slices; a running capture never observes partially replaced fields.
type CaptureDependencies struct {
	Console      console.Client
	Embedder     embedder.Client
	Encryptor    Encryptor
	Capabilities []string
	AgentID      string
	AgentDEK     []byte
	Author       string
}

// CaptureService orchestrates capture using one immutable boot snapshot.
type CaptureService struct {
	dependencies        atomic.Pointer[captureGeneration]
	generationMu        sync.Mutex
	resources           map[io.Closer]*captureResource
	stopped             bool
	lastManifestRefresh atomic.Int64
	State               *lifecycle.Manager
	Now                 func() time.Time
	// Ledger is shared with recall for the life of the process.
	Ledger *ledger.Ledger
}

const manifestRefreshInterval = time.Minute

// partitionFor keys the session ledger by agent and Console endpoint, so a
// change of agent or endpoint drops every entry. A workspace replaced behind
// the same endpoint keeps the key: the manifest carries no workspace
// identifier yet. "" disables the ledger.
func (s *CaptureService) partitionFor(d *CaptureDependencies) string {
	if s.Ledger == nil || d == nil || d.Console == nil || d.AgentID == "" {
		return ""
	}
	return d.AgentID + "|" + d.Console.Endpoint()
}

// LedgerPartition returns the ledger partition of the published generation.
func (s *CaptureService) LedgerPartition() string {
	s.generationMu.Lock()
	defer s.generationMu.Unlock()
	if generation := s.dependencies.Load(); generation != nil {
		return s.partitionFor(&generation.dependencies)
	}
	return ""
}

func (s *CaptureService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *CaptureService) requireCapability(d *CaptureDependencies) error {
	if slices.Contains(d.Capabilities, "metadata_envelope_v2") {
		return nil
	}
	s.refreshManifest()
	return domain.ErrConsoleUpgradeRequired
}

// Refresh through the normal boot loop, at most once per minute. The failed
// capture is never resubmitted: its caller receives an actionable permanent error.
func (s *CaptureService) refreshManifest() {
	if s.State == nil || s.State.Current() != lifecycle.StateActive {
		return
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	last := s.lastManifestRefresh.Load()
	if last != 0 && now.UnixNano()-last < int64(manifestRefreshInterval) {
		return
	}
	if s.lastManifestRefresh.CompareAndSwap(last, now.UnixNano()) {
		s.State.Retrigger()
	}
}

func (s *CaptureService) captureError(err error) error {
	var ce *console.Error
	if errors.As(err, &ce) && ce.Code == console.ErrConsoleUpgradeRequired.Code {
		s.refreshManifest()
		return domain.ErrConsoleUpgradeRequired
	}
	return err
}

// Encryptor is the client-side FHE encrypt surface (runespacecrypto). Kept as
// an interface so capture tests need no cgo. EncryptFlat/EncryptClustered take
// an l2-normalized vector and return the tier ciphertexts.
type Encryptor interface {
	EncryptFlat(vec []float32) ([]byte, error)
	EncryptClustered(vec []float32) ([]byte, error)
}

// NewCaptureService constructs with default clock.
func NewCaptureService() *CaptureService {
	return &CaptureService{Now: time.Now}
}

// EncryptSealInsert embeds+routes text, encrypts the vector (EncKey), seals
// metadataJSON (agent_dek), and forwards the ciphertext item to the console
// under a fresh idempotent id. Returns the plaintext insert id.
//
// Centroid desync self-heals here: buildInsertItem covers C4 (runed has
// no set), and a WRONG_CENTROID_VERSION rejection covers C3 — resync, rebuild
// the item under the new set (fresh cluster_id + version, same id), and retry
// exactly once.
func (s *CaptureService) EncryptSealInsert(ctx context.Context, text, metadataJSON string) (string, error) {
	d, release := s.acquireGeneration()
	defer release()
	result, err := s.encryptSealInsert(ctx, d, text, s.now(), func(*CaptureDependencies) (string, error) { return metadataJSON, nil })
	return result.id, err
}

type insertResult struct {
	id      string
	related []ledger.Related
}

func (s *CaptureService) encryptSealInsert(ctx context.Context, d *CaptureDependencies, text string, at time.Time, metadata func(*CaptureDependencies) (string, error)) (insertResult, error) {
	if err := s.requireCapability(d); err != nil {
		return insertResult{}, err
	}
	id := uuid.NewString()
	partition := s.partitionFor(d)
	record := func(kind ledger.Kind, v []float32) {
		s.Ledger.Add(partition, ledger.Entry{ID: id, Kind: kind, Insight: text, At: at, Vec: v})
	}
	// Pending as soon as the vector exists, until the Insert is confirmed, and
	// still pending if it fails, so recall refuses a query that repeats this text.
	pending := func(v []float32) { record(ledger.KindPending, v) }
	item, vec, err := s.buildInsertItem(ctx, d, id, text, metadata, pending)
	if err != nil {
		return insertResult{}, err
	}
	result := insertResult{related: s.related(ctx, d, partition, id, vec)}
	result.id, err = insertWithRecovery(ctx, s.State, d.Console, item)
	if err == nil {
		record(ledger.KindCapture, vec)
		return result, nil
	}
	if !isWrongCentroidVersion(err) {
		return result, s.captureError(err)
	}
	// A C3 rejection permits rebuilding only for this original boot generation.
	// A later boot may belong to a different workspace even at the same URL.
	// Never move the caller's private content to that replacement destination.
	current, release := s.acquireGeneration()
	defer release()
	if cerr := s.requireCapability(current); cerr != nil {
		return insertResult{}, cerr
	}
	if current != d {
		return insertResult{}, &domain.RuneError{Code: domain.CodePipelineNotReady, Message: "Capture stopped because the Console connection changed", RecoveryHint: "Check /rune:status and confirm the intended workspace before submitting this capture again."}
	}

	slog.Warn("capture: insert rejected for stale centroid version; resyncing and retrying once", "id", id)
	if rerr := resyncCentroids(ctx, d); rerr != nil {
		return insertResult{}, fmt.Errorf("insert rejected (%w) and centroid resync failed: %w", err, rerr)
	}
	item, vec, err = s.buildInsertItem(ctx, d, id, text, metadata, pending)
	if err != nil {
		return insertResult{}, err
	}
	result.id, err = insertWithRecovery(ctx, s.State, d.Console, item)
	if err == nil {
		record(ledger.KindCapture, vec)
	}
	return result, s.captureError(err)
}

// related lists similar session entries for a capture, before its Insert.
func (s *CaptureService) related(ctx context.Context, d *CaptureDependencies, partition, id string, vec []float32) []ledger.Related {
	if partition == "" {
		return nil
	}
	fillMissingVectors(ctx, d.Embedder, s.Ledger, partition)
	related := s.Ledger.Related(partition, vec, relatedMax, policy.TauAssoc, map[string]bool{id: true})
	for i := range related {
		related[i].Similarity = math.Round(related[i].Similarity*1000) / 1000
	}
	return related
}

// buildInsertItem runs the client-side crypto pipeline — embed+route (runed) →
// encrypt (EncKey) → seal (agent_dek) — and assembles the console item under the
// given idempotent id. On runed FAILED_PRECONDITION (no centroid set — C4,
// e.g. the best-effort boot relay failed or runed restarted with a cold cache)
// it pushes the set once and retries the route. The plaintext routed vector is
// returned separately and never travels on the item. onVector is called with it
// as soon as it is routed, before encryption.
func (s *CaptureService) buildInsertItem(ctx context.Context, d *CaptureDependencies, id, text string, metadata func(*CaptureDependencies) (string, error), onVector func([]float32)) (console.InsertItem, []float32, error) {
	if d.Encryptor == nil || d.Embedder == nil || d.Console == nil {
		return console.InsertItem{}, nil, fmt.Errorf("capture: dependencies not initialized")
	}
	metadataJSON, err := metadata(d)
	if err != nil {
		return console.InsertItem{}, nil, err
	}
	routed, err := d.Embedder.EmbedRoute(ctx, text)
	if isNoCentroids(err) {
		slog.Warn("capture: runed has no centroid set; resyncing and retrying once")
		if rerr := resyncCentroids(ctx, d); rerr != nil {
			return console.InsertItem{}, nil, fmt.Errorf("embed route: %w (centroid resync failed: %w)", err, rerr)
		}
		routed, err = d.Embedder.EmbedRoute(ctx, text)
	}
	if err != nil {
		return console.InsertItem{}, nil, fmt.Errorf("embed route: %w", err)
	}
	onVector(routed.Vector)
	rmp, err := d.Encryptor.EncryptFlat(routed.Vector)
	if err != nil {
		return console.InsertItem{}, nil, fmt.Errorf("encrypt flat: %w", err)
	}
	mm, err := d.Encryptor.EncryptClustered(routed.Vector)
	if err != nil {
		return console.InsertItem{}, nil, fmt.Errorf("encrypt clustered: %w", err)
	}
	sealed, err := seal.SealV2(d.AgentDEK, d.AgentID, id, []byte(metadataJSON))
	if err != nil {
		return console.InsertItem{}, nil, fmt.Errorf("seal metadata: %w", err)
	}
	return console.InsertItem{
		ID:                 id,
		RMPItem:            rmp,
		MMItem:             mm,
		ClusterID:          routed.ClusterID,
		CentroidSetVersion: routed.CentroidSetVersion,
		SealedMetadata:     sealed,
	}, routed.Vector, nil
}

// Handle captures one record. Called by internal/mcp/tools.go handleCapture.
//
// Flow: build the record → embed and route the insight locally → encrypt the
// vector and seal the record JSON → insert the encrypted item → respond.
// Every call stores a separate record; nothing is filtered.
func (s *CaptureService) Handle(ctx context.Context, req *domain.CaptureRequest) (*domain.CaptureResponse, error) {
	d, release := s.acquireGeneration()
	defer release()
	if err := s.requireCapability(d); err != nil {
		return nil, err
	}
	now := s.now()
	result, err := s.encryptSealInsert(ctx, d, req.Insight, now.UTC(), func(current *CaptureDependencies) (string, error) {
		if err := domain.ValidateCaptureContent(req.Insight, req.Context, current.Author); err != nil {
			return "", err
		}
		body, err := json.Marshal(domain.Record{Timestamp: now.UTC(), Author: current.Author, Insight: req.Insight, Context: req.Context})
		if err != nil {
			return "", fmt.Errorf("marshal record: %w", err)
		}
		return string(body), nil
	})
	if err != nil {
		return nil, fmt.Errorf("console insert: %w", err)
	}
	return &domain.CaptureResponse{OK: true, Captured: true, RecordID: result.id, Related: result.related}, nil
}
