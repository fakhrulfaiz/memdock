// Package pgvector implements vector.Store against PostgreSQL + pgvector using pure-Go pgx/v5 (CGO_ENABLED=0).
package pgvector

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/vector"
)

var _ vector.Store = (*Store)(nil)

var validIdent = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

// ValidateTableName ensures table is a safe SQL identifier (prevents SQL injection).
func ValidateTableName(table string) (string, error) {
	table = strings.TrimSpace(table)
	if table == "" {
		table = "memdock_vectors"
	}
	if !validIdent.MatchString(table) {
		return "", fmt.Errorf("invalid pgvector table name %q", table)
	}
	return table, nil
}

// FormatVector formats a float32 slice into pgvector's text literal format "[0.1,0.2,...]".
func FormatVector(v []float32) string {
	var b strings.Builder
	b.Grow(len(v)*10 + 2)
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

// Store persists and searches embeddings in PostgreSQL using the pgvector extension.
type Store struct {
	pool  *pgxpool.Pool
	table string

	mu      sync.RWMutex
	dim     int
	ensured bool
}

// New opens a pgxpool connection to Postgres and prepares the pgvector adapter.
func New(ctx context.Context, dsn, table string) (*Store, error) {
	t, err := ValidateTableName(table)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("pgvector requires --pg-dsn (or MEMDOCK_PG_DSN)")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("open pgxpool: %w", err)
	}
	return &Store{pool: pool, table: t}, nil
}

func (s *Store) BackendName() string { return "pgvector" }

func (s *Store) Close() error {
	if s.pool != nil {
		s.pool.Close()
	}
	return nil
}

func (s *Store) EnsureModel(ctx context.Context, info embedder.Info) error {
	if info.Dim <= 0 {
		return nil
	}
	s.mu.RLock()
	if s.ensured && s.dim == info.Dim {
		s.mu.RUnlock()
		return nil
	}
	s.mu.RUnlock()

	if _, err := s.pool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS vector`); err != nil {
		return fmt.Errorf("create pgvector extension: %w", err)
	}
	ddl := fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %s (
	memory_id     TEXT PRIMARY KEY,
	namespace     TEXT NOT NULL,
	scope_user    TEXT NOT NULL DEFAULT '',
	scope_project TEXT NOT NULL DEFAULT '',
	scope_agent   TEXT NOT NULL DEFAULT '',
	scope_run     TEXT NOT NULL DEFAULT '',
	dim           INTEGER NOT NULL,
	embedding     vector(%d) NOT NULL
);
ALTER TABLE %s ADD COLUMN IF NOT EXISTS scope_run TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_%s_ns ON %s (namespace);
`, s.table, info.Dim, s.table, s.table, s.table)
	if _, err := s.pool.Exec(ctx, ddl); err != nil {
		return fmt.Errorf("ensure pgvector table: %w", err)
	}

	var existingDim int
	err := s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT dim FROM %s LIMIT 1`, s.table)).Scan(&existingDim)
	if err == nil && existingDim > 0 && existingDim != info.Dim {
		return fmt.Errorf("%w: pgvector table %q has %d-dim, configured %d-dim",
			vector.ErrDimensionMismatch, s.table, existingDim, info.Dim)
	}

	s.mu.Lock()
	s.dim = info.Dim
	s.ensured = true
	s.mu.Unlock()
	return nil
}

func (s *Store) Reset(ctx context.Context, info embedder.Info) error {
	if _, err := s.pool.Exec(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %s`, s.table)); err != nil {
		return fmt.Errorf("drop pgvector table: %w", err)
	}
	s.mu.Lock()
	s.ensured = false
	s.dim = 0
	s.mu.Unlock()
	return s.EnsureModel(ctx, info)
}

func (s *Store) Upsert(ctx context.Context, id string, vec []float32, meta vector.Metadata) error {
	meta.Scope = meta.Scope.Normalize()
	q := fmt.Sprintf(`
INSERT INTO %s (memory_id, namespace, scope_user, scope_project, scope_agent, scope_run, dim, embedding)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::vector)
ON CONFLICT (memory_id) DO UPDATE SET
	namespace = EXCLUDED.namespace,
	scope_user = EXCLUDED.scope_user,
	scope_project = EXCLUDED.scope_project,
	scope_agent = EXCLUDED.scope_agent,
	scope_run = EXCLUDED.scope_run,
	dim = EXCLUDED.dim,
	embedding = EXCLUDED.embedding`, s.table)
	_, err := s.pool.Exec(ctx, q,
		id, meta.Scope.Namespace, meta.Scope.User, meta.Scope.Project, meta.Scope.Agent, meta.Scope.Run, len(vec), FormatVector(vec),
	)
	return err
}

func (s *Store) Delete(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE memory_id = $1`, s.table), id)
	return err
}

func (s *Store) Search(ctx context.Context, vec []float32, filter vector.Filter, k int) ([]vector.ScoredID, error) {
	if len(vec) == 0 || k <= 0 {
		return nil, nil
	}
	scope := filter.Scope.Normalize()
	where := []string{"namespace = $2"}
	args := []any{FormatVector(vec), scope.Namespace}
	idx := 3
	if scope.User != "" {
		where = append(where, fmt.Sprintf("scope_user = $%d", idx))
		args = append(args, scope.User)
		idx++
	}
	if scope.Project != "" {
		where = append(where, fmt.Sprintf("scope_project = $%d", idx))
		args = append(args, scope.Project)
		idx++
	}
	if scope.Agent != "" {
		where = append(where, fmt.Sprintf("scope_agent = $%d", idx))
		args = append(args, scope.Agent)
		idx++
	}
	if scope.Run != "" {
		where = append(where, fmt.Sprintf("scope_run = $%d", idx))
		args = append(args, scope.Run)
		idx++
	}
	args = append(args, k)

	q := fmt.Sprintf(`
SELECT memory_id, 1 - (embedding <=> $1::vector) AS score
FROM %s
WHERE %s
ORDER BY embedding <=> $1::vector ASC
LIMIT $%d`, s.table, strings.Join(where, " AND "), idx)

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("pgvector search: %w", err)
	}
	defer rows.Close()

	var out []vector.ScoredID
	for rows.Next() {
		var h vector.ScoredID
		if err := rows.Scan(&h.ID, &h.Score); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
