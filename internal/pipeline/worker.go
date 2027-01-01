// Package pipeline runs async background workers (embedding, deletion, and batch reindexing) using goroutines and channels.
package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/llm"
	"github.com/fakhrulfaiz/memdock/internal/vector"
)

type jobKind int

const (
	jobEmbed jobKind = iota + 1
	jobDelete
	jobExtract
)

type job struct {
	kind        jobKind
	memory      domain.Memory
	id          string
	extractOpts ExtractOptions
}

// Worker asynchronously embeds newly added memories, removes vectors for forgotten memories,
// and (when an LLM client is attached) extracts facts/entities/contradictions from episodes.
type Worker struct {
	store    domain.Store
	embedder embedder.Embedder
	vectors  vector.Store
	llm      llm.Client

	mu      sync.Mutex
	started bool
	stopped bool
	ch      chan job
	wg      sync.WaitGroup
}

// NewWorker creates an async embedding/extraction worker. Call Start(ctx) to spawn its goroutine and Stop() to drain cleanly.
func NewWorker(store domain.Store, emb embedder.Embedder, vs vector.Store) *Worker {
	return &Worker{
		store:    store,
		embedder: emb,
		vectors:  vs,
		ch:       make(chan job, 256),
	}
}

// WithLLM attaches an optional LLM client to unlock Tier-2 extraction, contradiction superseding, and reflection.
func (w *Worker) WithLLM(c llm.Client) *Worker {
	w.llm = c
	return w
}

// Enabled reports whether vector embedding is active.
func (w *Worker) Enabled() bool {
	return w != nil && w.embedder != nil && w.vectors != nil
}

// LLMEnabled reports whether Tier-2 LLM extraction and reflection are active.
func (w *Worker) LLMEnabled() bool {
	return w != nil && w.llm != nil
}

// Start launches the background goroutine loop. Safe to call even when disabled (no-op).
func (w *Worker) Start(_ context.Context) {
	if !w.Enabled() && !w.LLMEnabled() {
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
			timeout := 30 * time.Second
			if j.kind == jobExtract {
				timeout = 95 * time.Second // accommodates local Ollama 90s client timeout
			}
			jobCtx, cancel := context.WithTimeout(context.Background(), timeout)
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

// EnqueueExtract schedules an episode for async Tier-2 LLM fact/entity extraction and contradiction resolution.
func (w *Worker) EnqueueExtract(episode domain.Memory) {
	w.EnqueueExtractWithOptions(episode, ExtractOptions{
		Metadata:   episode.Metadata,
		Categories: episode.Categories,
		Immutable:  episode.Immutable,
		ExpiresAt:  episode.ExpiresAt,
	})
}

// EnqueueExtractWithOptions schedules an episode for async Tier-2 extraction with custom prompt/metadata options.
func (w *Worker) EnqueueExtractWithOptions(episode domain.Memory, opts ExtractOptions) {
	if !w.LLMEnabled() {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	select {
	case w.ch <- job{kind: jobExtract, memory: episode, extractOpts: opts}:
	default:
		slog.Warn("worker queue full, dropping async extract job", "memory_id", episode.ID)
	}
}

func (w *Worker) handle(ctx context.Context, j job) {
	switch j.kind {
	case jobEmbed:
		docText := embedder.FormatDocumentFor(w.embedder.Info(), j.memory.Content)
		vecs, err := w.embedder.Embed(ctx, []string{docText})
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
	case jobExtract:
		if _, err := w.ExtractEpisodeWithOptions(ctx, j.memory, j.extractOpts); err != nil {
			slog.Warn("async llm extract failed", "memory_id", j.memory.ID, "err", err)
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
		embInfo := w.embedder.Info()
		texts := make([]string, len(batch))
		for i, m := range batch {
			texts[i] = embedder.FormatDocumentFor(embInfo, m.Content)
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
