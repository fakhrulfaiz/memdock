// Package embedded implements vector.Store backed by SQLite BLOBs + pure-Go flat cosine / coder/hnsw in memory.
package embedded

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/coder/hnsw"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/vector"
)

const (
	collectionName  = "memories"
	hnswThreshold   = 10000 // flat scan is <2ms below 10k; switch to HNSW above 10k
	fixedTimeLayout = "2006-01-02T15:04:05.000000000Z"
)

var _ vector.Store = (*Store)(nil)

type entry struct {
	vec  []float32
	meta vector.Metadata
}

// Store persists float32 vectors in SQLite BLOBs (single-file source of truth) and serves
// sub-5ms similarity search in pure Go (flat cosine below hnswThreshold, coder/hnsw above).
type Store struct {
	db *sql.DB

	mu         sync.RWMutex
	dim        int
	entries    map[string]entry
	graph      *hnsw.Graph[string]
	tombstones int
}

// New opens an embedded VectorStore on db and loads existing vectors into memory.
func New(db *sql.DB) (*Store, error) {
	s := &Store{
		db:      db,
		entries: make(map[string]entry),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) BackendName() string { return "embedded" }

func (s *Store) Close() error { return nil }

func (s *Store) load() error {
	var dim int
	err := s.db.QueryRow(`SELECT dim FROM vector_meta WHERE collection = ?`, collectionName).Scan(&dim)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("load vector_meta: %w", err)
	}
	s.dim = dim

	rows, err := s.db.Query(`
		SELECT e.memory_id, e.namespace, e.scope_user, e.scope_project, e.scope_agent, e.scope_run, e.vector_blob
		FROM memory_embeddings e
		JOIN memories m ON m.id = e.memory_id
		WHERE m.expired_at IS NULL`)
	if err != nil {
		return fmt.Errorf("load memory_embeddings: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id, ns, u, p, a, r string
			blob               []byte
		)
		if err := rows.Scan(&id, &ns, &u, &p, &a, &r, &blob); err != nil {
			return fmt.Errorf("scan embedding: %w", err)
		}
		vec := vector.DecodeFloat32(blob)
		if len(vec) == 0 {
			continue
		}
		if s.dim == 0 {
			s.dim = len(vec)
		}
		if len(vec) != s.dim {
			continue // skip corrupted/mismatched BLOBs so HNSW never panics
		}
		s.entries[id] = entry{
			vec: vec,
			meta: vector.Metadata{
				Scope: domain.Scope{Namespace: ns, User: u, Project: p, Agent: a, Run: r},
			},
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(s.entries) >= hnswThreshold {
		s.rebuildHNSWLocked()
	}
	return nil
}

func isZeroVec(v []float32) bool {
	for _, x := range v {
		if x != 0 {
			return false
		}
	}
	return true
}

func (s *Store) rebuildHNSWLocked() {
	g := hnsw.NewGraph[string]()
	g.Distance = hnsw.CosineDistance
	g.M = 16
	g.EfSearch = 64
	for id, e := range s.entries {
		if len(e.vec) == s.dim && !isZeroVec(e.vec) {
			g.Add(hnsw.MakeNode(id, e.vec))
		}
	}
	s.graph = g
	s.tombstones = 0
}

// EnsureModel checks vector_meta and fails loudly with ErrDimensionMismatch if the configured
// embedding model's dimension disagrees with previously indexed vectors.
func (s *Store) EnsureModel(ctx context.Context, info embedder.Info) error {
	if info.Dim <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var storedProv, storedModel string
	var storedDim int
	err := s.db.QueryRowContext(ctx,
		`SELECT provider, model, dim FROM vector_meta WHERE collection = ?`, collectionName,
	).Scan(&storedProv, &storedModel, &storedDim)

	if errors.Is(err, sql.ErrNoRows) {
		_, err = s.db.ExecContext(ctx,
			`INSERT INTO vector_meta (collection, provider, model, dim, updated_at) VALUES (?, ?, ?, ?, ?)`,
			collectionName, info.Provider, info.Model, info.Dim, time.Now().UTC().Format(fixedTimeLayout),
		)
		if err != nil {
			return fmt.Errorf("insert vector_meta: %w", err)
		}
		s.dim = info.Dim
		return nil
	}
	if err != nil {
		return fmt.Errorf("query vector_meta: %w", err)
	}
	if storedDim != info.Dim || (info.Provider != "" && storedProv != info.Provider) || (info.Model != "" && storedModel != info.Model) {
		return fmt.Errorf("%w: collection has %s/%s (%d-dim), configured %s/%s (%d-dim)",
			vector.ErrDimensionMismatch, storedProv, storedModel, storedDim, info.Provider, info.Model, info.Dim)
	}
	s.dim = storedDim
	return nil
}

// Reset wipes all stored embeddings and updates vector_meta to info (used by 'memdock reindex').
func (s *Store) Reset(ctx context.Context, info embedder.Info) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_embeddings`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO vector_meta (collection, provider, model, dim, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(collection) DO UPDATE SET
			provider = excluded.provider,
			model = excluded.model,
			dim = excluded.dim,
			updated_at = excluded.updated_at`,
		collectionName, info.Provider, info.Model, info.Dim, time.Now().UTC().Format(fixedTimeLayout),
	); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.dim = info.Dim
	s.entries = make(map[string]entry)
	s.graph = nil
	return nil
}

func (s *Store) Upsert(ctx context.Context, id string, vec []float32, meta vector.Metadata) error {
	if id == "" || len(vec) == 0 {
		return fmt.Errorf("%w: id and non-empty vector required", domain.ErrInvalidInput)
	}
	meta.Scope = meta.Scope.Normalize()

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.dim > 0 && len(vec) != s.dim {
		return fmt.Errorf("%w: got %d-dim, want %d-dim", vector.ErrDimensionMismatch, len(vec), s.dim)
	}
	if s.dim == 0 {
		s.dim = len(vec)
	}

	blob := vector.EncodeFloat32(vec)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO memory_embeddings (memory_id, namespace, scope_user, scope_project, scope_agent, scope_run, dim, vector_blob, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(memory_id) DO UPDATE SET
			namespace = excluded.namespace,
			scope_user = excluded.scope_user,
			scope_project = excluded.scope_project,
			scope_agent = excluded.scope_agent,
			scope_run = excluded.scope_run,
			dim = excluded.dim,
			vector_blob = excluded.vector_blob,
			updated_at = excluded.updated_at`,
		id, meta.Scope.Namespace, meta.Scope.User, meta.Scope.Project, meta.Scope.Agent, meta.Scope.Run,
		len(vec), blob, time.Now().UTC().Format(fixedTimeLayout),
	)
	if err != nil {
		return fmt.Errorf("upsert memory_embedding: %w", err)
	}

	cp := make([]float32, len(vec))
	copy(cp, vec)
	_, existed := s.entries[id]
	s.entries[id] = entry{vec: cp, meta: meta}

	// Avoid coder/hnsw@v0.6.1 Delete() (can leave zombie nodes or empty top layers);
	// mark tombstones on update/delete and rebuild cleanly when tombstones accumulate.
	if s.graph != nil {
		if existed || isZeroVec(cp) {
			s.tombstones++
			if s.tombstones >= 256 || s.tombstones*10 >= len(s.entries) {
				s.rebuildHNSWLocked()
			} else if !isZeroVec(cp) {
				s.graph.Add(hnsw.MakeNode(id, cp))
			}
		} else {
			s.graph.Add(hnsw.MakeNode(id, cp))
		}
	} else if len(s.entries) >= hnswThreshold {
		s.rebuildHNSWLocked()
	}
	return nil
}

func (s *Store) Delete(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.db.ExecContext(ctx, `DELETE FROM memory_embeddings WHERE memory_id = ?`, id); err != nil {
		return fmt.Errorf("delete memory_embedding: %w", err)
	}
	if _, existed := s.entries[id]; existed {
		delete(s.entries, id)
		if s.graph != nil {
			s.tombstones++
			if len(s.entries) < hnswThreshold {
				s.graph = nil
				s.tombstones = 0
			} else if s.tombstones >= 256 || s.tombstones*10 >= len(s.entries) {
				s.rebuildHNSWLocked()
			}
		}
	}
	return nil
}

func (s *Store) Search(_ context.Context, vec []float32, filter vector.Filter, k int) ([]vector.ScoredID, error) {
	if len(vec) == 0 || k <= 0 {
		return nil, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.dim > 0 && len(vec) != s.dim {
		return nil, fmt.Errorf("%w: query is %d-dim, index is %d-dim", vector.ErrDimensionMismatch, len(vec), s.dim)
	}
	if len(s.entries) == 0 {
		return nil, nil
	}

	var hits []vector.ScoredID
	if s.graph != nil {
		// Over-fetch from HNSW to account for scope filtering.
		fetchK := k * 4
		if fetchK < 32 {
			fetchK = 32
		}
		nodes := s.graph.Search(vec, fetchK)
		for _, n := range nodes {
			e, ok := s.entries[n.Key]
			if !ok || !vector.MatchesFilter(e.meta, filter) {
				continue
			}
			hits = append(hits, vector.ScoredID{
				ID:    n.Key,
				Score: vector.CosineSimilarity(vec, e.vec),
			})
		}
	} else {
		hits = make([]vector.ScoredID, 0, len(s.entries))
		for id, e := range s.entries {
			if !vector.MatchesFilter(e.meta, filter) {
				continue
			}
			hits = append(hits, vector.ScoredID{
				ID:    id,
				Score: vector.CosineSimilarity(vec, e.vec),
			})
		}
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
	if len(hits) > k {
		hits = hits[:k]
	}
	return hits, nil
}
