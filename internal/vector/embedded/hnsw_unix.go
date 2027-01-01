//go:build !windows

package embedded

import "github.com/coder/hnsw"

type hnswIndex struct {
	g *hnsw.Graph[string]
}

func newHNSWIndex() *hnswIndex {
	g := hnsw.NewGraph[string]()
	g.Distance = hnsw.CosineDistance
	g.M = 16
	g.EfSearch = 64
	return &hnswIndex{g: g}
}

func (idx *hnswIndex) Add(id string, vec []float32) {
	idx.g.Add(hnsw.MakeNode(id, vec))
}

func (idx *hnswIndex) Search(vec []float32, k int) []string {
	nodes := idx.g.Search(vec, k)
	keys := make([]string, len(nodes))
	for i, n := range nodes {
		keys[i] = n.Key
	}
	return keys
}
