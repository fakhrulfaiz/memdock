package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
)

const maxFileBytes = 2 << 20 // 2 MiB per file

var allowedExts = map[string]string{
	".md":   "text/markdown",
	".txt":  "text/plain",
	".go":   "text/x-go",
	".ts":   "text/typescript",
	".tsx":  "text/typescript",
	".js":   "text/javascript",
	".py":   "text/x-python",
	".json": "application/json",
	".yaml": "application/yaml",
	".yml":  "application/yaml",
	".toml": "application/toml",
	".sql":  "application/sql",
	".html": "text/html",
	".htm":  "text/html",
	".pdf":  "application/pdf",
}

var skipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"bin":          true,
	"dist":         true,
	".next":        true,
	"__pycache__":  true,
}

// IndexStats summarizes a folder indexing pass.
type IndexStats struct {
	Indexed   int `json:"indexed"`
	Unchanged int `json:"unchanged"`
	Skipped   int `json:"skipped"`
	Chunks    int `json:"chunks"`
}

// Indexer indexes and watches local files into domain.Store's Knowledge Base tables.
type Indexer struct {
	store    domain.Store
	embedder embedder.Embedder
	reranker retrieval.Reranker
}

// NewIndexer creates a Knowledge Base Indexer.
func NewIndexer(store domain.Store) *Indexer {
	return &Indexer{store: store}
}

// WithEmbedder enables hybrid BM25 + semantic vector search on Knowledge Base chunks.
func (idx *Indexer) WithEmbedder(emb embedder.Embedder) *Indexer {
	idx.embedder = emb
	return idx
}

// WithReranker attaches an optional cross-encoder/HTTP reranker for KB search results.
func (idx *Indexer) WithReranker(r retrieval.Reranker) *Indexer {
	idx.reranker = r
	return idx
}

// IndexPath indexes a single file or recursively walks a directory into namespace.
func (idx *Indexer) IndexPath(ctx context.Context, namespace, root string) (IndexStats, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return IndexStats{}, fmt.Errorf("resolve path: %w", err)
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return IndexStats{}, err
	}

	var stats IndexStats
	if !info.IsDir() {
		return idx.indexOne(ctx, namespace, absRoot, stats)
	}

	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := d.Name()
		if d.IsDir() {
			if path != absRoot && (strings.HasPrefix(name, ".") || skipDirs[name]) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") {
			stats.Skipped++
			return nil
		}
		stats, _ = idx.indexOne(ctx, namespace, path, stats)
		return nil
	})
	return stats, err
}

// IsWithinRoots resolves symlinks and reports whether target lies inside at least one allowed root.
func IsWithinRoots(target string, roots []string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", false
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", false
	}
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		rr, err := filepath.EvalSymlinks(r)
		if err != nil {
			continue
		}
		rr, err = filepath.Abs(rr)
		if err != nil {
			continue
		}
		if resolved == rr || strings.HasPrefix(resolved, rr+string(filepath.Separator)) {
			return resolved, true
		}
	}
	return "", false
}

func (idx *Indexer) indexOne(ctx context.Context, namespace, path string, stats IndexStats) (IndexStats, error) {
	if strings.HasPrefix(filepath.Base(path), ".") {
		stats.Skipped++
		return stats, nil
	}
	ext := strings.ToLower(filepath.Ext(path))
	mime, ok := allowedExts[ext]
	if !ok {
		stats.Skipped++
		return stats, nil
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxFileBytes || fi.Size() == 0 {
		stats.Skipped++
		return stats, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		stats.Skipped++
		return stats, err
	}

	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])

	text := string(raw)
	mdHeadings := ext == ".md"
	switch ext {
	case ".html", ".htm":
		text = ExtractHTMLText(raw)
		mdHeadings = true
	case ".pdf":
		text = ExtractPDFText(raw)
	}
	chunks := ChunkDocument(text, defaultMaxChunkChars, mdHeadings)
	if len(chunks) == 0 {
		stats.Skipped++
		return stats, nil
	}

	doc, unchanged, err := idx.store.UpsertKBDocument(ctx, domain.KBDocument{
		Namespace:   namespace,
		SourcePath:  path,
		ContentHash: hash,
		MimeType:    mime,
	}, chunks)
	if err != nil {
		return stats, err
	}
	if unchanged {
		stats.Unchanged++
	} else {
		stats.Indexed++
		stats.Chunks += doc.ChunkCount
		if idx.embedder != nil {
			_ = idx.embedDocChunks(ctx, namespace, doc.ID)
		}
	}
	return stats, nil
}

func (idx *Indexer) embedDocChunks(ctx context.Context, namespace, docID string) error {
	chunks, err := idx.store.ListKBChunks(ctx, namespace)
	if err != nil {
		return err
	}
	var target []domain.KBChunk
	for _, c := range chunks {
		if docID == "" || c.DocID == docID {
			target = append(target, c)
		}
	}
	const batchSize = 32
	for start := 0; start < len(target); start += batchSize {
		end := start + batchSize
		if end > len(target) {
			end = len(target)
		}
		batch := target[start:end]
		texts := make([]string, len(batch))
		for i, c := range batch {
			if c.Heading != "" {
				texts[i] = c.Heading + "\n" + c.Text
			} else {
				texts[i] = c.Text
			}
		}
		vecs, err := idx.embedder.Embed(ctx, texts)
		if err != nil {
			return err
		}
		for i, c := range batch {
			if err := idx.store.UpsertKBEmbedding(ctx, c.ChunkID, c.DocID, namespace, vecs[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReindexKB embeds all Knowledge Base chunks in namespace using the configured Embedder.
func (idx *Indexer) ReindexKB(ctx context.Context, namespace string) (int, error) {
	if idx.embedder == nil {
		return 0, fmt.Errorf("kb reindex requires an embedder")
	}
	chunks, err := idx.store.ListKBChunks(ctx, namespace)
	if err != nil {
		return 0, err
	}
	if err := idx.embedDocChunks(ctx, namespace, ""); err != nil {
		return 0, err
	}
	return len(chunks), nil
}

// Search runs BM25 (and optional Vector RRF + Reranker) search strictly over the Knowledge Base.
func (idx *Indexer) Search(ctx context.Context, namespace, rawQuery string, limit int) ([]domain.KBSearchHit, error) {
	if limit <= 0 {
		limit = 10
	}
	candLimit := limit * 3
	if candLimit < 20 {
		candLimit = 20
	}

	var ftsHits []domain.KBSearchHit
	if fts := retrieval.SanitizeFTSQuery(rawQuery); fts != "" {
		var err error
		ftsHits, err = idx.store.SearchKB(ctx, namespace, fts, candLimit)
		if err != nil {
			return nil, err
		}
	}

	var vecHits []domain.KBSearchHit
	if idx.embedder != nil && strings.TrimSpace(rawQuery) != "" {
		if vecs, err := idx.embedder.Embed(ctx, []string{rawQuery}); err == nil && len(vecs) == 1 {
			if vh, err := idx.store.SearchKBVectors(ctx, namespace, vecs[0], candLimit); err == nil {
				vecHits = vh
			}
		}
	}

	// If no vector hits, return FTS directly; otherwise fuse via RRF (k=60).
	var merged []domain.KBSearchHit
	if len(vecHits) == 0 {
		merged = ftsHits
	} else {
		const rrfK = 60.0
		byID := make(map[int64]domain.KBSearchHit, len(ftsHits)+len(vecHits))
		scores := make(map[int64]float64, len(ftsHits)+len(vecHits))
		for i, h := range ftsHits {
			byID[h.ChunkID] = h
			scores[h.ChunkID] += 1.0 / (rrfK + float64(i+1))
		}
		for i, h := range vecHits {
			byID[h.ChunkID] = h
			scores[h.ChunkID] += 1.0 / (rrfK + float64(i+1))
		}
		for id, h := range byID {
			h.Score = scores[id]
			merged = append(merged, h)
		}
		sort.Slice(merged, func(i, j int) bool {
			if merged[i].Score != merged[j].Score {
				return merged[i].Score > merged[j].Score
			}
			return merged[i].ChunkID < merged[j].ChunkID
		})
	}

	if idx.reranker != nil && len(merged) > 1 {
		docs := make([]string, len(merged))
		for i, h := range merged {
			docs[i] = h.Text
		}
		if rScores, err := idx.reranker.Rerank(ctx, rawQuery, docs); err == nil && len(rScores) == len(merged) {
			for i := range merged {
				merged[i].Score = rScores[i]
			}
			sort.Slice(merged, func(i, j int) bool { return merged[i].Score > merged[j].Score })
		}
	}

	if len(merged) > limit {
		merged = merged[:limit]
	}
	if merged == nil {
		merged = []domain.KBSearchHit{}
	}
	return merged, nil
}

// Watch indexes root once and watches for Create/Write/Remove/Rename events with 300ms per-path debouncing.
func (idx *Indexer) Watch(ctx context.Context, namespace, root string) error {
	if _, err := idx.IndexPath(ctx, namespace, root); err != nil {
		return err
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create fsnotify watcher: %w", err)
	}
	defer watcher.Close()

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	fi, err := os.Stat(absRoot)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		if err := watcher.Add(filepath.Dir(absRoot)); err != nil {
			return err
		}
	} else {
		_ = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || !d.IsDir() {
				return nil
			}
			if path != absRoot && (strings.HasPrefix(d.Name(), ".") || skipDirs[d.Name()]) {
				return filepath.SkipDir
			}
			return watcher.Add(path)
		})
	}

	var mu sync.Mutex
	timers := make(map[string]*time.Timer)
	schedule := func(path string, fn func()) {
		mu.Lock()
		defer mu.Unlock()
		if t, ok := timers[path]; ok {
			t.Stop()
		}
		timers[path] = time.AfterFunc(200*time.Millisecond, func() {
			mu.Lock()
			delete(timers, path)
			mu.Unlock()
			fn()
		})
	}
	defer func() {
		mu.Lock()
		for _, t := range timers {
			t.Stop()
		}
		mu.Unlock()
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if !fi.IsDir() && ev.Name != absRoot {
				continue
			}
			if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
				p := ev.Name
				schedule(p, func() {
					_ = idx.store.DeleteKBDocumentByPath(ctx, namespace, p)
				})
				continue
			}
			if ev.Has(fsnotify.Write) || ev.Has(fsnotify.Create) {
				p := ev.Name
				if st, err := os.Stat(p); err == nil && st.IsDir() {
					base := filepath.Base(p)
					if !strings.HasPrefix(base, ".") && !skipDirs[base] {
						_ = watcher.Add(p)
						_, _ = idx.IndexPath(ctx, namespace, p)
					}
					continue
				}
				schedule(p, func() {
					if _, err := idx.indexOne(ctx, namespace, p, IndexStats{}); err != nil {
						slog.Warn("kb watch reindex failed", "path", p, "err", err)
					}
				})
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
			slog.Warn("kb watcher error", "err", err)
		}
	}
}
