// Package vector defines the pluggable VectorStore interface and shared float32 math/encoding helpers.
package vector

import (
	"context"
	"encoding/binary"
	"errors"
	"math"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
)

// ErrDimensionMismatch is returned when an operation's vector dimension disagrees with the active collection.
var ErrDimensionMismatch = errors.New("vector dimension mismatch (run 'memdock reindex' after changing embedding model)")

// Metadata stores scope fields alongside each vector so searches can pre-filter cleanly.
type Metadata struct {
	Scope domain.Scope
}

// Filter restricts vector similarity search to a scope.
type Filter struct {
	Scope domain.Scope
}

// ScoredID pairs a memory ID with its cosine similarity score in [-1, 1].
type ScoredID struct {
	ID    string
	Score float64
}

// Store is the pluggable vector storage contract (embedded SQLite+HNSW, Qdrant, or future pgvector).
type Store interface {
	Upsert(ctx context.Context, id string, vec []float32, meta Metadata) error
	Delete(ctx context.Context, id string) error
	Search(ctx context.Context, vec []float32, filter Filter, k int) ([]ScoredID, error)
	// EnsureModel verifies (provider, model, dim) matches the collection, returning ErrDimensionMismatch on conflict.
	EnsureModel(ctx context.Context, info embedder.Info) error
	// Reset clears all stored vectors and resets collection metadata to info (used by 'memdock reindex').
	Reset(ctx context.Context, info embedder.Info) error
	BackendName() string
	Close() error
}

// MatchesFilter reports whether meta satisfies filter.
func MatchesFilter(meta Metadata, filter Filter) bool {
	ns := filter.Scope.Normalize().Namespace
	if meta.Scope.Namespace != ns {
		return false
	}
	if filter.Scope.User != "" && meta.Scope.User != filter.Scope.User {
		return false
	}
	if filter.Scope.Project != "" && meta.Scope.Project != filter.Scope.Project {
		return false
	}
	if filter.Scope.Agent != "" && meta.Scope.Agent != filter.Scope.Agent {
		return false
	}
	if filter.Scope.Run != "" && meta.Scope.Run != filter.Scope.Run {
		return false
	}
	return true
}

// CosineSimilarity computes cosine similarity between two equal-length float32 vectors.
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// EncodeFloat32 packs a float32 slice into a compact little-endian byte slice for SQLite BLOB storage.
func EncodeFloat32(v []float32) []byte {
	buf := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

// DecodeFloat32 unpacks a little-endian byte slice back into float32s.
func DecodeFloat32(b []byte) []float32 {
	if len(b)%4 != 0 {
		return nil
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}
