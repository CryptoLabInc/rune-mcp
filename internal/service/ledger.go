package service

import (
	"context"
	"fmt"

	"github.com/CryptoLabInc/rune-mcp/internal/adapters/embedder"
	"github.com/CryptoLabInc/rune-mcp/internal/ledger"
)

const (
	// relatedMax bounds the related entries returned by one capture.
	relatedMax = 3
	// lazyEmbedMax bounds one catch-up embedding of recall results.
	lazyEmbedMax = 32
)

// embedBare embeds texts as documents, with no query instruction, so the
// vectors are comparable with capture vectors.
func embedBare(ctx context.Context, e embedder.Client, texts []string) ([][]float32, error) {
	if e == nil {
		return nil, fmt.Errorf("embedder not ready")
	}
	embedCtx, cancel := context.WithTimeout(ctx, embedderCallTimeout)
	defer cancel()
	vecs, err := e.EmbedBatch(embedCtx, texts)
	if err != nil {
		return nil, err
	}
	if len(vecs) != len(texts) {
		return nil, fmt.Errorf("embedder returned %d vectors for %d texts", len(vecs), len(texts))
	}
	for _, v := range vecs {
		if len(v) == 0 {
			return nil, fmt.Errorf("embedder returned an empty vector")
		}
	}
	return vecs, nil
}

// fillMissingVectors embeds recall results recorded without a vector. Best
// effort: on failure they stay without one.
func fillMissingVectors(ctx context.Context, e embedder.Client, l *ledger.Ledger, partition string) {
	missing := l.Missing(partition)
	if len(missing) == 0 {
		return
	}
	if len(missing) > lazyEmbedMax {
		missing = missing[:lazyEmbedMax]
	}
	texts := make([]string, len(missing))
	for i, m := range missing {
		texts[i] = m.Insight
	}
	vecs, err := embedBare(ctx, e, texts)
	if err != nil {
		return
	}
	for i, m := range missing {
		l.SetVector(partition, m.ID, vecs[i])
	}
}
