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
	"strings"

	"github.com/fsnotify/fsnotify"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/retrieval"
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
	store domain.Store
}

// NewIndexer creates a Knowledge Base Indexer.
func NewIndexer(store domain.Store) *Indexer {
	return &Indexer{store: store}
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
	chunks := ChunkDocument(string(raw), defaultMaxChunkChars, ext == ".md")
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
	}
	return stats, nil
}

// Search sanitizes rawQuery and runs BM25 search strictly over the Knowledge Base.
func (idx *Indexer) Search(ctx context.Context, namespace, rawQuery string, limit int) ([]domain.KBSearchHit, error) {
	fts := retrieval.SanitizeFTSQuery(rawQuery)
	if fts == "" {
		return []domain.KBSearchHit{}, nil
	}
	hits, err := idx.store.SearchKB(ctx, namespace, fts, limit)
	if err != nil {
		return nil, err
	}
	if hits == nil {
		hits = []domain.KBSearchHit{}
	}
	return hits, nil
}

// Watch indexes root once and then watches subdirectories with fsnotify until ctx is canceled.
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
	_ = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || !d.IsDir() {
			return nil
		}
		if path != absRoot && (strings.HasPrefix(d.Name(), ".") || skipDirs[d.Name()]) {
			return filepath.SkipDir
		}
		return watcher.Add(path)
	})

	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if ev.Has(fsnotify.Write) || ev.Has(fsnotify.Create) {
				if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
					if !strings.HasPrefix(filepath.Base(ev.Name), ".") && !skipDirs[filepath.Base(ev.Name)] {
						_ = watcher.Add(ev.Name)
					}
					continue
				}
				if _, err := idx.indexOne(ctx, namespace, ev.Name, IndexStats{}); err != nil {
					slog.Warn("kb watch reindex failed", "path", ev.Name, "err", err)
				}
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
			slog.Warn("kb watcher error", "err", err)
		}
	}
}
