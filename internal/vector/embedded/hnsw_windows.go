//go:build windows

package embedded

// coder/hnsw@v0.6.1 depends on Unix-only renameio.TempFile; on Windows, embedded.Store
// uses exact flat cosine scan cleanly with zero CGO.
type hnswIndex struct{}

func newHNSWIndex() *hnswIndex          { return nil }
func (*hnswIndex) Add(string, []float32) {}
func (*hnswIndex) Search([]float32, int) []string {
	return nil
}
