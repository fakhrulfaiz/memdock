package pipeline

import (
	"context"
	"log/slog"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/vector"
)

// FindNearDuplicate checks if an existing active memory in the exact same scope has cosine similarity >= threshold.
// Returns (existingID, score, nil) when a near-duplicate is found, or ("", 0, nil) when unique or Tier-1 is disabled.
func (w *Worker) FindNearDuplicate(ctx context.Context, scope domain.Scope, content string, threshold float64) (string, float64, error) {
	if !w.Enabled() || threshold <= 0 || threshold > 1 {
		return "", 0, nil
	}
	vecs, err := w.embedder.Embed(ctx, []string{content})
	if err != nil || len(vecs) != 1 {
		return "", 0, err
	}
	hits, err := w.vectors.Search(ctx, vecs[0], vector.Filter{Scope: scope.Normalize()}, 1)
	if err != nil || len(hits) == 0 {
		return "", 0, err
	}
	if hits[0].Score >= threshold {
		return hits[0].ID, hits[0].Score, nil
	}
	return "", hits[0].Score, nil
}

// StartReflectScheduler runs periodic Hindsight reflection across namespaces on a time.Ticker until ctx is canceled.
func (w *Worker) StartReflectScheduler(ctx context.Context, interval time.Duration, namespaces []string) {
	if !w.LLMEnabled() || interval <= 0 {
		return
	}
	if len(namespaces) == 0 {
		namespaces = []string{"default"}
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				for _, ns := range namespaces {
					rCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
					if _, err := w.Reflect(rCtx, domain.Scope{Namespace: ns}, 30); err != nil && ctx.Err() == nil {
						slog.Warn("scheduled reflect failed", "namespace", ns, "err", err)
					}
					cancel()
				}
			}
		}
	}()
}
