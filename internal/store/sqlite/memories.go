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

	"github.com/fakhrulfaiz/memdock/internal/domain"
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

func marshalJSONMap(m map[string]any) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalJSONMap(s string) map[string]any {
	s = strings.TrimSpace(s)
	if s == "" || s == "{}" || s == "null" {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(s), &out); err != nil || len(out) == 0 {
		return nil
	}
	return out
}

func marshalCategories(cats []string) string {
	norm := domain.NormalizeCategories(cats)
	if len(norm) == 0 {
		return "[]"
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalCategories(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" || s == "[]" || s == "null" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(s), &out); err != nil || len(out) == 0 {
		return nil
	}
	return out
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
	m.Categories = domain.NormalizeCategories(m.Categories)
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
		WHERE namespace = ? AND scope_user = ? AND scope_project = ? AND scope_agent = ? AND scope_run = ?
		  AND content_hash = ? AND expired_at IS NULL
		  AND (expires_at IS NULL OR expires_at > ?)
		LIMIT 1`,
		m.Scope.Namespace, m.Scope.User, m.Scope.Project, m.Scope.Agent, m.Scope.Run, m.ContentHash, formatTime(now),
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

	immInt := 0
	if m.Immutable {
		immInt = 1
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO memories (
			id, namespace, scope_user, scope_project, scope_agent, scope_run,
			mem_type, content, content_hash, summary, source_type, source_ref,
			metadata_json, categories_json, immutable, expires_at,
			importance, confidence, stability, access_count, last_accessed_at,
			valid_from, valid_to, created_at, expired_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.Scope.Namespace, m.Scope.User, m.Scope.Project, m.Scope.Agent, m.Scope.Run,
		string(m.Type), m.Content, m.ContentHash, m.Summary, m.SourceType, m.SourceRef,
		marshalJSONMap(m.Metadata), marshalCategories(m.Categories), immInt, formatNullTime(m.ExpiresAt),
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
		// Enforce same-namespace & scope isolation + immutability guard when superseding an older memory.
		var oldImm int
		var oldExpired, oldExpires sql.NullString
		err := tx.QueryRowContext(ctx, `
			SELECT immutable, expired_at, expires_at FROM memories
			WHERE id = ? AND namespace = ? AND scope_user = ? AND scope_project = ? AND scope_agent = ? AND scope_run = ?`,
			supersedesID, m.Scope.Namespace, m.Scope.User, m.Scope.Project, m.Scope.Agent, m.Scope.Run,
		).Scan(&oldImm, &oldExpired, &oldExpires)
		if errors.Is(err, sql.ErrNoRows) || oldExpired.Valid {
			return domain.Memory{}, false, fmt.Errorf("%w: supersedes_id %q not found in scope", domain.ErrNotFound, supersedesID)
		}
		if err != nil {
			return domain.Memory{}, false, fmt.Errorf("lookup supersedes_id: %w", err)
		}
		if oldExpires.Valid && oldExpires.String <= formatTime(now) {
			return domain.Memory{}, false, fmt.Errorf("%w: supersedes_id %q expired", domain.ErrNotFound, supersedesID)
		}
		if oldImm != 0 {
			return domain.Memory{}, false, domain.ErrImmutable
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE memories SET valid_to = ?, expired_at = ?
			WHERE id = ? AND expired_at IS NULL`,
			formatTime(now), formatTime(now), supersedesID,
		); err != nil {
			return domain.Memory{}, false, fmt.Errorf("supersede old memory: %w", err)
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

	if err := recordEventTx(ctx, tx, m.ID, "ADD", m.Scope.Agent, map[string]any{"type": m.Type, "namespace": m.Scope.Namespace, "content": m.Content}, now); err != nil {
		return domain.Memory{}, false, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Memory{}, false, fmt.Errorf("commit add memory: %w", err)
	}
	return m, false, nil
}

func scanMemoryRow(scan func(dest ...any) error) (domain.Memory, error) {
	var (
		m                                            domain.Memory
		memType, lastAcc, validFrom, createdAt       string
		metaJSON, catsJSON                           string
		immInt                                       int
		expiresAt, validTo, expiredAt                sql.NullString
	)
	err := scan(
		&m.ID, &m.Scope.Namespace, &m.Scope.User, &m.Scope.Project, &m.Scope.Agent, &m.Scope.Run,
		&memType, &m.Content, &m.ContentHash, &m.Summary, &m.SourceType, &m.SourceRef,
		&metaJSON, &catsJSON, &immInt, &expiresAt,
		&m.Importance, &m.Confidence, &m.Stability, &m.AccessCount, &lastAcc,
		&validFrom, &validTo, &createdAt, &expiredAt,
	)
	if err != nil {
		return domain.Memory{}, err
	}
	m.Type = domain.MemoryType(memType)
	m.Metadata = unmarshalJSONMap(metaJSON)
	m.Categories = unmarshalCategories(catsJSON)
	m.Immutable = immInt != 0
	m.ExpiresAt = parseNullTime(expiresAt)
	m.LastAccessedAt = parseTime(lastAcc)
	m.ValidFrom = parseTime(validFrom)
	m.ValidTo = parseNullTime(validTo)
	m.CreatedAt = parseTime(createdAt)
	m.ExpiredAt = parseNullTime(expiredAt)
	return m, nil
}

const memorySelectCols = `
		id, namespace, scope_user, scope_project, scope_agent, scope_run,
		mem_type, content, content_hash, summary, source_type, source_ref,
		metadata_json, categories_json, immutable, expires_at,
		importance, confidence, stability, access_count, last_accessed_at,
		valid_from, valid_to, created_at, expired_at`

func getMemoryTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (domain.Memory, error) {
	m, err := scanMemoryRow(q.QueryRowContext(ctx, `SELECT `+memorySelectCols+` FROM memories WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Memory{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Memory{}, fmt.Errorf("get memory %s: %w", id, err)
	}
	return m, nil
}

// GetMemory fetches a single memory by ID.
func (db *DB) GetMemory(ctx context.Context, id string) (domain.Memory, error) {
	return getMemoryTx(ctx, db.sql, id)
}

// UpdateMemory mutates an active, non-immutable memory in place, keeps FTS5 in sync,
// and appends an immutable UPDATE audit event containing old_content and new_content.
func (db *DB) UpdateMemory(ctx context.Context, id string, patch domain.MemoryPatch, actor string) (domain.Memory, error) {
	now := time.Now().UTC()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return domain.Memory{}, fmt.Errorf("begin update memory: %w", err)
	}
	defer tx.Rollback()

	cur, err := getMemoryTx(ctx, tx, id)
	if err != nil {
		return domain.Memory{}, err
	}
	if cur.ExpiredAt != nil || (cur.ExpiresAt != nil && !cur.ExpiresAt.After(now)) {
		return domain.Memory{}, domain.ErrNotFound
	}
	if cur.Immutable {
		return domain.Memory{}, domain.ErrImmutable
	}

	oldContent := cur.Content
	oldMeta := cur.Metadata
	next := cur

	if patch.Content != nil {
		c := strings.TrimSpace(*patch.Content)
		if c == "" {
			return domain.Memory{}, fmt.Errorf("%w: content cannot be empty", domain.ErrInvalidInput)
		}
		next.Content = c
		next.ContentHash = contentHash(c)
	}
	if patch.Summary != nil {
		next.Summary = strings.TrimSpace(*patch.Summary)
	}
	if patch.Metadata != nil {
		next.Metadata = patch.Metadata
	}
	if patch.Categories != nil {
		next.Categories = domain.NormalizeCategories(patch.Categories)
	}
	if patch.Importance != nil {
		imp := *patch.Importance
		if imp > 0 && imp <= 1 && !math.IsNaN(imp) && !math.IsInf(imp, 0) {
			next.Importance = imp
		}
	}
	if patch.ClearTTL {
		next.ExpiresAt = nil
	} else if patch.ExpiresAt != nil {
		t := patch.ExpiresAt.UTC()
		next.ExpiresAt = &t
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE memories
		SET content = ?, content_hash = ?, summary = ?, metadata_json = ?, categories_json = ?,
		    importance = ?, expires_at = ?
		WHERE id = ? AND expired_at IS NULL`,
		next.Content, next.ContentHash, next.Summary, marshalJSONMap(next.Metadata), marshalCategories(next.Categories),
		next.Importance, formatNullTime(next.ExpiresAt), id,
	); err != nil {
		return domain.Memory{}, fmt.Errorf("update memory %s: %w", id, err)
	}

	// Keep FTS5 index synchronized with updated content/summary.
	if _, err := tx.ExecContext(ctx, `DELETE FROM memories_fts WHERE memory_id = ?`, id); err != nil {
		return domain.Memory{}, fmt.Errorf("delete old fts row: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO memories_fts (memory_id, namespace, content, summary) VALUES (?, ?, ?, ?)`,
		next.ID, next.Scope.Namespace, next.Content, next.Summary,
	); err != nil {
		return domain.Memory{}, fmt.Errorf("insert updated fts row: %w", err)
	}

	detail := map[string]any{
		"old_content": oldContent,
		"new_content": next.Content,
	}
	if oldMeta != nil || next.Metadata != nil {
		detail["old_metadata"] = oldMeta
		detail["new_metadata"] = next.Metadata
	}
	if err := recordEventTx(ctx, tx, id, "UPDATE", actor, detail, now); err != nil {
		return domain.Memory{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Memory{}, fmt.Errorf("commit update memory: %w", err)
	}
	return next, nil
}

// ListMemories lists memories filtered by scope, type, category, metadata filters, and expiration.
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
	if f.Scope.Run != "" {
		where = append(where, "scope_run = ?")
		args = append(args, f.Scope.Run)
	}
	if f.Type != "" {
		where = append(where, "mem_type = ?")
		args = append(args, string(f.Type))
	}
	if !f.IncludeExpired {
		where = append(where, "expired_at IS NULL")
		where = append(where, "(expires_at IS NULL OR expires_at > ?)")
		args = append(args, formatTime(time.Now().UTC()))
	}

	// Over-fetch when post-filtering by category or metadata JSON in Go.
	sqlLimit := f.Limit
	if f.Category != "" || len(f.Filters) > 0 {
		sqlLimit = f.Limit * 5
		if sqlLimit < 200 {
			sqlLimit = 200
		}
	}

	query := fmt.Sprintf(`
		SELECT `+memorySelectCols+`
		FROM memories
		WHERE %s
		ORDER BY created_at DESC
		LIMIT ?`, strings.Join(where, " AND "))
	args = append(args, sqlLimit)

	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list memories: %w", err)
	}
	defer rows.Close()

	var out []domain.Memory
	for rows.Next() {
		m, err := scanMemoryRow(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan memory: %w", err)
		}
		if !domain.MatchesCategory(m.Categories, f.Category) {
			continue
		}
		if !domain.MatchesMetadata(m.Metadata, f.Filters) {
			continue
		}
		out = append(out, m)
		if len(out) >= f.Limit {
			break
		}
	}
	return out, rows.Err()
}

// ListAllActiveMemories returns every non-expired memory across all namespaces (used by 'memdock reindex').
func (db *DB) ListAllActiveMemories(ctx context.Context) ([]domain.Memory, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT `+memorySelectCols+`
		FROM memories
		WHERE expired_at IS NULL AND (expires_at IS NULL OR expires_at > ?)
		ORDER BY created_at ASC`, formatTime(time.Now().UTC()))
	if err != nil {
		return nil, fmt.Errorf("list all active memories: %w", err)
	}
	defer rows.Close()

	var out []domain.Memory
	for rows.Next() {
		m, err := scanMemoryRow(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan active memory: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ForgetMemory soft-expires a non-immutable memory and records an EXPIRE audit event.
func (db *DB) ForgetMemory(ctx context.Context, id, actor string) error {
	now := time.Now().UTC()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin forget: %w", err)
	}
	defer tx.Rollback()

	var imm int
	var expiredAt, expiresAt sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT immutable, expired_at, expires_at FROM memories WHERE id = ?`, id).Scan(&imm, &expiredAt, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) || expiredAt.Valid || (expiresAt.Valid && expiresAt.String <= formatTime(now)) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lookup memory %s: %w", id, err)
	}
	if imm != 0 {
		return domain.ErrImmutable
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE memories SET expired_at = ?, valid_to = COALESCE(valid_to, ?) WHERE id = ? AND expired_at IS NULL`,
		formatTime(now), formatTime(now), id,
	); err != nil {
		return fmt.Errorf("forget memory: %w", err)
	}
	// Keep memories_fts row for historical as_of time-travel queries; current searches filter m.expired_at IS NULL.
	if err := recordEventTx(ctx, tx, id, "EXPIRE", actor, map[string]string{"reason": "forget"}, now); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteMemoriesByScope soft-expires all active, non-immutable memories matching scope and returns their IDs.
func (db *DB) DeleteMemoriesByScope(ctx context.Context, scope domain.Scope, actor string) ([]string, error) {
	scope = scope.Normalize()
	now := time.Now().UTC()

	where := []string{"namespace = ?", "expired_at IS NULL", "immutable = 0"}
	args := []any{scope.Namespace}
	if scope.User != "" {
		where = append(where, "scope_user = ?")
		args = append(args, scope.User)
	}
	if scope.Project != "" {
		where = append(where, "scope_project = ?")
		args = append(args, scope.Project)
	}
	if scope.Agent != "" {
		where = append(where, "scope_agent = ?")
		args = append(args, scope.Agent)
	}
	if scope.Run != "" {
		where = append(where, "scope_run = ?")
		args = append(args, scope.Run)
	}

	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin delete by scope: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT id FROM memories WHERE %s`, strings.Join(where, " AND ")), args...)
	if err != nil {
		return nil, fmt.Errorf("select memories to delete: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []string{}, nil
	}

	updArgs := append([]any{formatTime(now), formatTime(now)}, args...)
	if _, err := tx.ExecContext(ctx,
		fmt.Sprintf(`UPDATE memories SET expired_at = ?, valid_to = COALESCE(valid_to, ?) WHERE %s`, strings.Join(where, " AND ")),
		updArgs...,
	); err != nil {
		return nil, fmt.Errorf("delete memories by scope: %w", err)
	}
	for _, id := range ids {
		if err := recordEventTx(ctx, tx, id, "EXPIRE", actor, map[string]string{"reason": "delete_all"}, now); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// ReinforceMemory atomically bumps access_count, updates last_accessed_at, and lengthens Ebbinghaus stability.
func (db *DB) ReinforceMemory(ctx context.Context, id string) error {
	now := time.Now().UTC()
	res, err := db.sql.ExecContext(ctx, `
		UPDATE memories
		SET access_count = access_count + 1,
		    last_accessed_at = ?,
		    stability = MIN(365.0, MAX(1.0, stability) * 1.25)
		WHERE id = ? AND expired_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`,
		formatTime(now), id, formatTime(now),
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
		extra = append(extra, "(m.expires_at IS NULL OR m.expires_at > ?)")
		args = append(args, formatTime(time.Now().UTC()))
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
	if scope.Run != "" {
		extra = append(extra, "m.scope_run = ?")
		args = append(args, scope.Run)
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
