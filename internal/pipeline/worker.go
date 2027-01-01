// Package pipeline runs async background workers (embedding, deletion, and batch reindexing) using goroutines and channels.
package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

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

	mu      sync.Mutex
	started bool
	stopped bool
	ch      chan job
	wg      sync.WaitGroup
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
func (w *Worker) Start(_ context.Context) {
	if !w.Enabled() {
		return
	}
	w.mu.Lock()
	if w.started || w.stopped {
		w.mu.Unlock()
		return
	}
	w.started = true
	w.mu.Unlock()

	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		for j := range w.ch {
			jobCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			w.handle(jobCtx, j)
			cancel()
		}
	}()
}

// Stop stops accepting new jobs and drains already-queued work cleanly before returning.
func (w *Worker) Stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if !w.started || w.stopped {
		w.stopped = true
		w.mu.Unlock()
		return
	}
	w.stopped = true
	close(w.ch)
	w.mu.Unlock()
	w.wg.Wait()
}

// EnqueueEmbed schedules a memory for async embedding without blocking the caller.
func (w *Worker) EnqueueEmbed(m domain.Memory) {
	if !w.Enabled() {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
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
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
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
		info := w.embedder.Info()
		if err := w.vectors.Reset(ctx, info); err != nil {
			return 0, fmt.Errorf("reset empty vector store: %w", err)
		}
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
