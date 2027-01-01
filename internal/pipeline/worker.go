// Package pipeline runs async background workers (embedding, deletion, and batch reindexing) using goroutines and channels.
package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/embedder"
	"github.com/fakhrulfaiz/agent-memory/internal/vector"
)

type jobKind int

const (
	jobEmbed jobKind = iota + 1
	jobDelete
)

type job struct {
	kind   jobKind
	memory domain.Memory
	id     string
}

// Worker asynchronously embeds newly added memories and removes vectors for forgotten memories.
type Worker struct {
	store    domain.Store
	embedder embedder.Embedder
	vectors  vector.Store

	ch     chan job
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewWorker creates an async embedding worker. Call Start(ctx) to spawn its goroutine and Stop() to drain cleanly.
func NewWorker(store domain.Store, emb embedder.Embedder, vs vector.Store) *Worker {
	return &Worker{
		store:    store,
		embedder: emb,
		vectors:  vs,
		ch:       make(chan job, 256),
	}
}

// Enabled reports whether both an Embedder and VectorStore are configured.
func (w *Worker) Enabled() bool {
	return w != nil && w.embedder != nil && w.vectors != nil
}

// Start launches the background goroutine loop. Safe to call even when disabled (no-op).
func (w *Worker) Start(parent context.Context) {
	if !w.Enabled() {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	w.cancel = cancel
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case j, ok := <-w.ch:
				if !ok {
					return
				}
				w.handle(ctx, j)
			}
		}
	}()
}

// Stop stops accepting new jobs and waits for in-flight work to finish.
func (w *Worker) Stop() {
	if w == nil || w.cancel == nil {
		return
	}
	w.cancel()
	w.wg.Wait()
}

// EnqueueEmbed schedules a memory for async embedding without blocking the caller.
func (w *Worker) EnqueueEmbed(m domain.Memory) {
	if !w.Enabled() {
		return
	}
	select {
	case w.ch <- job{kind: jobEmbed, memory: m}:
	default:
		slog.Warn("embed queue full, dropping async embed job", "memory_id", m.ID)
	}
}

// EnqueueDelete schedules removal of a forgotten memory's vector.
func (w *Worker) EnqueueDelete(id string) {
	if !w.Enabled() {
		return
	}
	select {
	case w.ch <- job{kind: jobDelete, id: id}:
	default:
		slog.Warn("embed queue full, dropping async delete job", "memory_id", id)
	}
}

func (w *Worker) handle(ctx context.Context, j job) {
	switch j.kind {
	case jobEmbed:
		vecs, err := w.embedder.Embed(ctx, []string{j.memory.Content})
		if err != nil || len(vecs) != 1 {
			slog.Warn("async embed failed", "memory_id", j.memory.ID, "err", err)
			return
		}
		if err := w.vectors.EnsureModel(ctx, w.embedder.Info()); err != nil {
			slog.Warn("vector model check failed", "err", err)
			return
		}
		if err := w.vectors.Upsert(ctx, j.memory.ID, vecs[0], vector.Metadata{Scope: j.memory.Scope}); err != nil {
			slog.Warn("vector upsert failed", "memory_id", j.memory.ID, "err", err)
		}
	case jobDelete:
		if err := w.vectors.Delete(ctx, j.id); err != nil {
			slog.Warn("vector delete failed", "memory_id", j.id, "err", err)
		}
	}
}

// ReindexAll resets the VectorStore to the current Embedder's (provider, model, dim)
// and re-embeds all active memories in batches of 32.
func (w *Worker) ReindexAll(ctx context.Context) (int, error) {
	if !w.Enabled() {
		return 0, fmt.Errorf("reindex requires an embedder and vector store")
	}
	mems, err := w.store.ListAllActiveMemories(ctx)
	if err != nil {
		return 0, err
	}
	if len(mems) == 0 {
		return 0, nil
	}

	const batchSize = 32
	resetDone := false
	indexed := 0

	for start := 0; start < len(mems); start += batchSize {
		end := start + batchSize
		if end > len(mems) {
			end = len(mems)
		}
		batch := mems[start:end]
		texts := make([]string, len(batch))
		for i, m := range batch {
			texts[i] = m.Content
		}
		vecs, err := w.embedder.Embed(ctx, texts)
		if err != nil {
			return indexed, fmt.Errorf("embed batch %d..%d: %w", start, end, err)
		}
		if !resetDone {
			info := w.embedder.Info()
			if info.Dim == 0 && len(vecs) > 0 {
				info.Dim = len(vecs[0])
			}
			if err := w.vectors.Reset(ctx, info); err != nil {
				return indexed, fmt.Errorf("reset vector store: %w", err)
			}
			resetDone = true
		}
		for i, m := range batch {
			if err := w.vectors.Upsert(ctx, m.ID, vecs[i], vector.Metadata{Scope: m.Scope}); err != nil {
				return indexed, fmt.Errorf("upsert %s: %w", m.ID, err)
			}
			indexed++
		}
	}
	return indexed, nil
}
