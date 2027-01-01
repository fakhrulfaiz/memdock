package kb_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/kb"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
)

type stubKBEmbedder struct{}

func (stubKBEmbedder) Info() embedder.Info { return embedder.Info{Provider: "stub", Model: "kb-3d", Dim: 3} }
func (stubKBEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		low := strings.ToLower(t)
		switch {
		case strings.Contains(low, "database") || strings.Contains(low, "sqlite") || strings.Contains(low, "wal"):
			out[i] = []float32{1, 0, 0}
		default:
			out[i] = []float32{0, 1, 0}
		}
	}
	return out, nil
}

func TestKBHybridBM25AndVectorSearch(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "kb-vec.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "storage.md"), []byte("# Storage\nSQLite WAL mode keeps reads fast.\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "ui.md"), []byte("# Styling\nCSS variables power light and dark mode.\n"), 0o644)

	idx := kb.NewIndexer(db).WithEmbedder(stubKBEmbedder{})
	if _, err := idx.IndexPath(ctx, "default", dir); err != nil {
		t.Fatalf("IndexPath: %v", err)
	}

	// Query "database" has zero lexical overlap with "SQLite WAL", so it must match via KB vector search!
	hits, err := idx.Search(ctx, "default", "database", 5)
	if err != nil || len(hits) == 0 || hits[0].Heading != "Storage" {
		t.Fatalf("expected Storage chunk via hybrid KB vector search, got %+v err=%v", hits, err)
	}
}

func TestHTMLTextExtraction(t *testing.T) {
	html := `<html><head><style>body{color:red}</style><script>alert(1)</script></head><body><h1>Architecture</h1><p>Pure Go single binary.</p></body></html>`
	got := kb.ExtractHTMLText([]byte(html))
	if strings.Contains(got, "alert(1)") || strings.Contains(got, "color:red") {
		t.Fatalf("expected script/style stripped, got %q", got)
	}
	if !strings.Contains(got, "# Architecture") || !strings.Contains(got, "Pure Go single binary.") {
		t.Fatalf("expected heading and body text, got %q", got)
	}
}

func TestWatchHandlesCreateAndDelete(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "watch.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	dir := t.TempDir()
	idx := kb.NewIndexer(db)

	done := make(chan error, 1)
	go func() { done <- idx.Watch(ctx, "default", dir) }()
	time.Sleep(100 * time.Millisecond)

	p := filepath.Join(dir, "live.md")
	_ = os.WriteFile(p, []byte("# Live\nEphemeral watch token alpha99.\n"), 0o644)

	deadline := time.Now().Add(2 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		hits, _ := idx.Search(ctx, "default", "alpha99", 5)
		if len(hits) == 1 {
			found = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !found {
		t.Fatalf("expected watched file to be indexed")
	}

	_ = os.Remove(p)
	deadline = time.Now().Add(2 * time.Second)
	removed := false
	for time.Now().Before(deadline) {
		docs, _ := db.ListKBDocuments(ctx, "default", 10)
		if len(docs) == 0 {
			removed = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !removed {
		t.Fatalf("expected deleted file to be removed from KB")
	}
	cancel()
	<-done
}
