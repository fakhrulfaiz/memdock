package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
)

// Compile-time interface check: fails the build immediately if *DB drifts from domain.Store.
var _ domain.Store = (*DB)(nil)

func contentHash(s string) string {
	norm := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// Fixed-width UTC layout so SQLite TEXT comparisons (<, <=, >, ORDER BY) match chronological order
// even when fractional seconds are zero (unlike RFC3339Nano where '.' < 'Z' breaks same-second comparisons).
const fixedTimeLayout = "2006-01-02T15:04:05.000000000Z"

func formatTime(t time.Time) string {
	return t.UTC().Format(fixedTimeLayout)
}

func formatNullTime(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: formatTime(*t), Valid: true}
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func parseNullTime(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t := parseTime(ns.String)
	return &t
}

// AddMemory inserts a memory inside a transaction, applying SHA-256 exact deduplication
// within the same scope and optional bi-temporal superseding of supersedesID.
func (db *DB) AddMemory(ctx context.Context, m domain.Memory, supersedesID string) (domain.Memory, bool, error) {
	m.Content = strings.TrimSpace(m.Content)
	if m.Content == "" {
		return domain.Memory{}, false, fmt.Errorf("%w: content is required", domain.ErrInvalidInput)
	}
	m.Scope = m.Scope.Normalize()
	if m.Type == "" {
		m.Type = domain.MemorySemantic
	}
	if !m.Type.Valid() {
		return domain.Memory{}, false, fmt.Errorf("%w: unknown memory type %q", domain.ErrInvalidInput, m.Type)
	}
	if m.SourceType == "" {
		m.SourceType = "explicit"
	}
	if m.Importance <= 0 || m.Importance > 1 || math.IsNaN(m.Importance) || math.IsInf(m.Importance, 0) {
		m.Importance = 0.5
	}
	if m.Confidence <= 0 || m.Confidence > 1 || math.IsNaN(m.Confidence) || math.IsInf(m.Confidence, 0) {
		m.Confidence = 1.0
	}
	if m.Stability <= 0 || math.IsNaN(m.Stability) || math.IsInf(m.Stability, 0) {
		m.Stability = 7.0
	}

	now := time.Now().UTC()
	if m.ValidFrom.IsZero() {
		m.ValidFrom = now
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	if m.LastAccessedAt.IsZero() {
		m.LastAccessedAt = now
	}
	m.ContentHash = contentHash(m.Content)

	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return domain.Memory{}, false, fmt.Errorf("begin add memory: %w", err)
	}
	defer tx.Rollback()

	// Deterministic Tier-0 admission guard: exact normalized content dedup within the same scope.
	var existingID string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM memories
		WHERE namespace = ? AND scope_user = ? AND scope_project = ? AND scope_agent = ?
		  AND content_hash = ? AND expired_at IS NULL
		LIMIT 1`,
		m.Scope.Namespace, m.Scope.User, m.Scope.Project, m.Scope.Agent, m.ContentHash,
	).Scan(&existingID)
	if err == nil && existingID != "" {
		existing, err := getMemoryTx(ctx, tx, existingID)
		if err != nil {
			return domain.Memory{}, false, err
		}
		return existing, true, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.Memory{}, false, fmt.Errorf("dedup lookup: %w", err)
	}

	if m.ID == "" {
		m.ID = newID("mem")
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO memories (
			id, namespace, scope_user, scope_project, scope_agent,
			mem_type, content, content_hash, summary, source_type, source_ref,
			importance, confidence, stability, access_count, last_accessed_at,
			valid_from, valid_to, created_at, expired_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.Scope.Namespace, m.Scope.User, m.Scope.Project, m.Scope.Agent,
		string(m.Type), m.Content, m.ContentHash, m.Summary, m.SourceType, m.SourceRef,
		m.Importance, m.Confidence, m.Stability, m.AccessCount, formatTime(m.LastAccessedAt),
		formatTime(m.ValidFrom), formatNullTime(m.ValidTo), formatTime(m.CreatedAt), formatNullTime(m.ExpiredAt),
	)
	if err != nil {
		return domain.Memory{}, false, fmt.Errorf("insert memory: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO memories_fts (memory_id, namespace, content, summary) VALUES (?, ?, ?, ?)`,
		m.ID, m.Scope.Namespace, m.Content, m.Summary,
	); err != nil {
		return domain.Memory{}, false, fmt.Errorf("insert memories_fts: %w", err)
	}

	if supersedesID != "" {
		// Enforce same-namespace & scope isolation when superseding an older memory.
		res, err := tx.ExecContext(ctx, `
			UPDATE memories SET valid_to = ?, expired_at = ?
			WHERE id = ? AND namespace = ? AND scope_user = ? AND scope_project = ? AND scope_agent = ?
			  AND expired_at IS NULL`,
			formatTime(now), formatTime(now), supersedesID,
			m.Scope.Namespace, m.Scope.User, m.Scope.Project, m.Scope.Agent,
		)
		if err != nil {
			return domain.Memory{}, false, fmt.Errorf("supersede old memory: %w", err)
		}
		rows, _ := res.RowsAffected()
		if rows == 0 {
			return domain.Memory{}, false, fmt.Errorf("%w: supersedes_id %q not found in scope", domain.ErrNotFound, supersedesID)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO memory_links (id, from_memory_id, to_memory_id, relation, weight, created_at)
			VALUES (?, ?, ?, 'supersedes', 1.0, ?)`,
			newID("lnk"), m.ID, supersedesID, formatTime(now),
		); err != nil {
			return domain.Memory{}, false, fmt.Errorf("insert supersede link: %w", err)
		}
		if err := recordEventTx(ctx, tx, supersedesID, "SUPERSEDE", m.Scope.Agent, map[string]string{"superseded_by": m.ID}, now); err != nil {
			return domain.Memory{}, false, err
		}
	}

	if err := recordEventTx(ctx, tx, m.ID, "ADD", m.Scope.Agent, map[string]any{"type": m.Type, "namespace": m.Scope.Namespace}, now); err != nil {
		return domain.Memory{}, false, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Memory{}, false, fmt.Errorf("commit add memory: %w", err)
	}
	return m, false, nil
}

func getMemoryTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (domain.Memory, error) {
	var (
		m                                            domain.Memory
		memType, lastAcc, validFrom, createdAt       string
		validTo, expiredAt                           sql.NullString
	)
	err := q.QueryRowContext(ctx, `
		SELECT id, namespace, scope_user, scope_project, scope_agent,
		       mem_type, content, content_hash, summary, source_type, source_ref,
		       importance, confidence, stability, access_count, last_accessed_at,
		       valid_from, valid_to, created_at, expired_at
		FROM memories WHERE id = ?`, id,
	).Scan(
		&m.ID, &m.Scope.Namespace, &m.Scope.User, &m.Scope.Project, &m.Scope.Agent,
		&memType, &m.Content, &m.ContentHash, &m.Summary, &m.SourceType, &m.SourceRef,
		&m.Importance, &m.Confidence, &m.Stability, &m.AccessCount, &lastAcc,
		&validFrom, &validTo, &createdAt, &expiredAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Memory{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Memory{}, fmt.Errorf("get memory %s: %w", id, err)
	}
	m.Type = domain.MemoryType(memType)
	m.LastAccessedAt = parseTime(lastAcc)
	m.ValidFrom = parseTime(validFrom)
	m.ValidTo = parseNullTime(validTo)
	m.CreatedAt = parseTime(createdAt)
	m.ExpiredAt = parseNullTime(expiredAt)
	return m, nil
}

// GetMemory fetches a single memory by ID.
func (db *DB) GetMemory(ctx context.Context, id string) (domain.Memory, error) {
	return getMemoryTx(ctx, db.sql, id)
}

// ListMemories lists memories filtered by scope, type, and expiration.
func (db *DB) ListMemories(ctx context.Context, f domain.MemoryFilter) ([]domain.Memory, error) {
	f.Scope = f.Scope.Normalize()
	if f.Limit <= 0 {
		f.Limit = 50
	}

	var where []string
	var args []any

	where = append(where, "namespace = ?")
	args = append(args, f.Scope.Namespace)

	if f.Scope.User != "" {
		where = append(where, "scope_user = ?")
		args = append(args, f.Scope.User)
	}
	if f.Scope.Project != "" {
		where = append(where, "scope_project = ?")
		args = append(args, f.Scope.Project)
	}
	if f.Scope.Agent != "" {
		where = append(where, "scope_agent = ?")
		args = append(args, f.Scope.Agent)
	}
	if f.Type != "" {
		where = append(where, "mem_type = ?")
		args = append(args, string(f.Type))
	}
	if !f.IncludeExpired {
		where = append(where, "expired_at IS NULL")
	}

	query := fmt.Sprintf(`
		SELECT id, namespace, scope_user, scope_project, scope_agent,
		       mem_type, content, content_hash, summary, source_type, source_ref,
		       importance, confidence, stability, access_count, last_accessed_at,
		       valid_from, valid_to, created_at, expired_at
		FROM memories
		WHERE %s
		ORDER BY created_at DESC
		LIMIT ?`, strings.Join(where, " AND "))
	args = append(args, f.Limit)

	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list memories: %w", err)
	}
	defer rows.Close()

	var out []domain.Memory
	for rows.Next() {
		var (
			m                                      domain.Memory
			memType, lastAcc, validFrom, createdAt string
			validTo, expiredAt                     sql.NullString
		)
		if err := rows.Scan(
			&m.ID, &m.Scope.Namespace, &m.Scope.User, &m.Scope.Project, &m.Scope.Agent,
			&memType, &m.Content, &m.ContentHash, &m.Summary, &m.SourceType, &m.SourceRef,
			&m.Importance, &m.Confidence, &m.Stability, &m.AccessCount, &lastAcc,
			&validFrom, &validTo, &createdAt, &expiredAt,
		); err != nil {
			return nil, fmt.Errorf("scan memory: %w", err)
		}
		m.Type = domain.MemoryType(memType)
		m.LastAccessedAt = parseTime(lastAcc)
		m.ValidFrom = parseTime(validFrom)
		m.ValidTo = parseNullTime(validTo)
		m.CreatedAt = parseTime(createdAt)
		m.ExpiredAt = parseNullTime(expiredAt)
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListAllActiveMemories returns every non-expired memory across all namespaces (used by 'memcore reindex').
func (db *DB) ListAllActiveMemories(ctx context.Context) ([]domain.Memory, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT id, namespace, scope_user, scope_project, scope_agent,
		       mem_type, content, content_hash, summary, source_type, source_ref,
		       importance, confidence, stability, access_count, last_accessed_at,
		       valid_from, valid_to, created_at, expired_at
		FROM memories
		WHERE expired_at IS NULL
		ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("list all active memories: %w", err)
	}
	defer rows.Close()

	var out []domain.Memory
	for rows.Next() {
		var (
			m                                      domain.Memory
			memType, lastAcc, validFrom, createdAt string
			validTo, expiredAt                     sql.NullString
		)
		if err := rows.Scan(
			&m.ID, &m.Scope.Namespace, &m.Scope.User, &m.Scope.Project, &m.Scope.Agent,
			&memType, &m.Content, &m.ContentHash, &m.Summary, &m.SourceType, &m.SourceRef,
			&m.Importance, &m.Confidence, &m.Stability, &m.AccessCount, &lastAcc,
			&validFrom, &validTo, &createdAt, &expiredAt,
		); err != nil {
			return nil, fmt.Errorf("scan active memory: %w", err)
		}
		m.Type = domain.MemoryType(memType)
		m.LastAccessedAt = parseTime(lastAcc)
		m.ValidFrom = parseTime(validFrom)
		m.ValidTo = parseNullTime(validTo)
		m.CreatedAt = parseTime(createdAt)
		m.ExpiredAt = parseNullTime(expiredAt)
		out = append(out, m)
	}
	return out, rows.Err()
}

// ForgetMemory soft-expires a memory, removes it from FTS5, and records an EXPIRE audit event.
func (db *DB) ForgetMemory(ctx context.Context, id, actor string) error {
	now := time.Now().UTC()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin forget: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`UPDATE memories SET expired_at = ?, valid_to = COALESCE(valid_to, ?) WHERE id = ? AND expired_at IS NULL`,
		formatTime(now), formatTime(now), id,
	)
	if err != nil {
		return fmt.Errorf("forget memory: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.ErrNotFound
	}
	// Keep memories_fts row for historical as_of time-travel queries; current searches filter m.expired_at IS NULL.
	if err := recordEventTx(ctx, tx, id, "EXPIRE", actor, map[string]string{"reason": "forget"}, now); err != nil {
		return err
	}
	return tx.Commit()
}

// ReinforceMemory atomically bumps access_count, updates last_accessed_at, and lengthens Ebbinghaus stability.
func (db *DB) ReinforceMemory(ctx context.Context, id string) error {
	now := time.Now().UTC()
	res, err := db.sql.ExecContext(ctx, `
		UPDATE memories
		SET access_count = access_count + 1,
		    last_accessed_at = ?,
		    stability = MIN(365.0, MAX(1.0, stability) * 1.25)
		WHERE id = ? AND expired_at IS NULL`,
		formatTime(now), id,
	)
	if err != nil {
		return fmt.Errorf("reinforce memory: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// SearchMemoriesFTS runs an FTS5 BM25 lexical search strictly scoped to scope.Namespace (and optional user/project/agent/type).
func (db *DB) SearchMemoriesFTS(ctx context.Context, scope domain.Scope, memType domain.MemoryType, ftsQuery string, includeExpired bool, limit int) ([]domain.LexicalHit, error) {
	scope = scope.Normalize()
	if strings.TrimSpace(ftsQuery) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}

	var extra []string
	args := []any{ftsQuery, scope.Namespace}
	if !includeExpired {
		extra = append(extra, "m.expired_at IS NULL")
	}
	if scope.User != "" {
		extra = append(extra, "m.scope_user = ?")
		args = append(args, scope.User)
	}
	if scope.Project != "" {
		extra = append(extra, "m.scope_project = ?")
		args = append(args, scope.Project)
	}
	if scope.Agent != "" {
		extra = append(extra, "m.scope_agent = ?")
		args = append(args, scope.Agent)
	}
	if memType != "" {
		extra = append(extra, "m.mem_type = ?")
		args = append(args, string(memType))
	}
	extraSQL := ""
	if len(extra) > 0 {
		extraSQL = " AND " + strings.Join(extra, " AND ")
	}
	args = append(args, limit)

	query := fmt.Sprintf(`
		SELECT f.memory_id, bm25(memories_fts) AS score
		FROM memories_fts f
		JOIN memories m ON m.id = f.memory_id
		WHERE memories_fts MATCH ?
		  AND f.namespace = ?
		  %s
		ORDER BY score ASC
		LIMIT ?`, extraSQL)

	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("fts search: %w", err)
	}
	defer rows.Close()

	var hits []domain.LexicalHit
	rank := 1
	for rows.Next() {
		var h domain.LexicalHit
		if err := rows.Scan(&h.MemoryID, &h.BM25); err != nil {
			return nil, fmt.Errorf("scan fts hit: %w", err)
		}
		h.Rank = rank
		rank++
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// ListEvents returns recent immutable audit events (optionally filtered to one memoryID).
func (db *DB) ListEvents(ctx context.Context, memoryID string, limit int) ([]domain.MemoryEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	var (
		rows *sql.Rows
		err  error
	)
	if memoryID != "" {
		rows, err = db.sql.QueryContext(ctx,
			`SELECT seq, memory_id, action, actor, detail_json, created_at FROM memory_events WHERE memory_id = ? ORDER BY seq DESC LIMIT ?`,
			memoryID, limit,
		)
	} else {
		rows, err = db.sql.QueryContext(ctx,
			`SELECT seq, memory_id, action, actor, detail_json, created_at FROM memory_events ORDER BY seq DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()

	var out []domain.MemoryEvent
	for rows.Next() {
		var (
			ev      domain.MemoryEvent
			created string
		)
		if err := rows.Scan(&ev.Seq, &ev.MemoryID, &ev.Action, &ev.Actor, &ev.DetailJSON, &created); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		ev.CreatedAt = parseTime(created)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func recordEventTx(ctx context.Context, tx *sql.Tx, memoryID, action, actor string, detail any, at time.Time) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		raw = []byte("{}")
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO memory_events (memory_id, action, actor, detail_json, created_at) VALUES (?, ?, ?, ?, ?)`,
		memoryID, action, actor, string(raw), formatTime(at),
	)
	if err != nil {
		return fmt.Errorf("insert memory_event: %w", err)
	}
	return nil
}
