package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
)

// UpsertEntity inserts or updates an entity uniquely identified by (namespace, name).
func (db *DB) UpsertEntity(ctx context.Context, e domain.Entity) (domain.Entity, error) {
	e.Namespace = strings.TrimSpace(e.Namespace)
	if e.Namespace == "" {
		e.Namespace = "default"
	}
	e.Name = strings.TrimSpace(e.Name)
	if e.Name == "" {
		return domain.Entity{}, fmt.Errorf("%w: entity name is required", domain.ErrInvalidInput)
	}
	if e.Type == "" {
		e.Type = "concept"
	}

	now := time.Now().UTC()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return domain.Entity{}, fmt.Errorf("begin upsert entity: %w", err)
	}
	defer tx.Rollback()

	var existing domain.Entity
	var created, updated string
	err = tx.QueryRowContext(ctx,
		`SELECT id, namespace, name, entity_type, summary, created_at, updated_at FROM entities WHERE namespace = ? AND name = ?`,
		e.Namespace, e.Name,
	).Scan(&existing.ID, &existing.Namespace, &existing.Name, &existing.Type, &existing.Summary, &created, &updated)

	if err == nil {
		newType := existing.Type
		if e.Type != "" && e.Type != "concept" {
			newType = e.Type
		}
		newSummary := existing.Summary
		if e.Summary != "" {
			newSummary = e.Summary
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE entities SET entity_type = ?, summary = ?, updated_at = ? WHERE id = ?`,
			newType, newSummary, formatTime(now), existing.ID,
		); err != nil {
			return domain.Entity{}, fmt.Errorf("update entity: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return domain.Entity{}, err
		}
		existing.Type = newType
		existing.Summary = newSummary
		existing.CreatedAt = parseTime(created)
		existing.UpdatedAt = now
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.Entity{}, fmt.Errorf("lookup entity: %w", err)
	}

	if e.ID == "" {
		e.ID = newID("ent")
	}
	e.CreatedAt = now
	e.UpdatedAt = now
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entities (id, namespace, name, entity_type, summary, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.Namespace, e.Name, e.Type, e.Summary, formatTime(now), formatTime(now),
	); err != nil {
		return domain.Entity{}, fmt.Errorf("insert entity: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.Entity{}, err
	}
	return e, nil
}

// AddEdge inserts a bi-temporal directed edge between two entities.
func (db *DB) AddEdge(ctx context.Context, edge domain.Edge) (domain.Edge, error) {
	edge.Namespace = strings.TrimSpace(edge.Namespace)
	if edge.Namespace == "" {
		edge.Namespace = "default"
	}
	edge.Relation = strings.TrimSpace(edge.Relation)
	if edge.SourceEntityID == "" || edge.TargetEntityID == "" || edge.Relation == "" {
		return domain.Edge{}, fmt.Errorf("%w: source_entity_id, target_entity_id, and relation are required", domain.ErrInvalidInput)
	}
	if edge.Weight <= 0 || math.IsNaN(edge.Weight) || math.IsInf(edge.Weight, 0) {
		edge.Weight = 1.0
	}
	// Verify both endpoint entities (and optional backing memory) belong to edge.Namespace.
	var srcNS, dstNS string
	if err := db.sql.QueryRowContext(ctx, `SELECT namespace FROM entities WHERE id = ?`, edge.SourceEntityID).Scan(&srcNS); err != nil {
		return domain.Edge{}, fmt.Errorf("%w: source entity %q", domain.ErrNotFound, edge.SourceEntityID)
	}
	if err := db.sql.QueryRowContext(ctx, `SELECT namespace FROM entities WHERE id = ?`, edge.TargetEntityID).Scan(&dstNS); err != nil {
		return domain.Edge{}, fmt.Errorf("%w: target entity %q", domain.ErrNotFound, edge.TargetEntityID)
	}
	if srcNS != edge.Namespace || dstNS != edge.Namespace {
		return domain.Edge{}, fmt.Errorf("%w: cross-namespace edge not allowed", domain.ErrInvalidInput)
	}
	if edge.SourceMemoryID != "" {
		var memNS string
		if err := db.sql.QueryRowContext(ctx, `SELECT namespace FROM memories WHERE id = ?`, edge.SourceMemoryID).Scan(&memNS); err != nil {
			return domain.Edge{}, fmt.Errorf("%w: source memory %q", domain.ErrNotFound, edge.SourceMemoryID)
		}
		if memNS != edge.Namespace {
			return domain.Edge{}, fmt.Errorf("%w: source_memory_id belongs to different namespace", domain.ErrInvalidInput)
		}
	}
	now := time.Now().UTC()
	if edge.ValidFrom.IsZero() {
		edge.ValidFrom = now
	}
	if edge.CreatedAt.IsZero() {
		edge.CreatedAt = now
	}
	if edge.ID == "" {
		edge.ID = newID("edg")
	}

	_, err := db.sql.ExecContext(ctx, `
		INSERT INTO edges (
			id, namespace, source_entity_id, target_entity_id, relation,
			fact_text, source_memory_id, weight, valid_from, valid_to, created_at, expired_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		edge.ID, edge.Namespace, edge.SourceEntityID, edge.TargetEntityID, edge.Relation,
		edge.FactText, edge.SourceMemoryID, edge.Weight,
		formatTime(edge.ValidFrom), formatNullTime(edge.ValidTo), formatTime(edge.CreatedAt), formatNullTime(edge.ExpiredAt),
	)
	if err != nil {
		return domain.Edge{}, fmt.Errorf("insert edge: %w", err)
	}
	return edge, nil
}

// ExpireEdge closes an active edge's validity interval at validTo (half-open: [valid_from, valid_to)).
func (db *DB) ExpireEdge(ctx context.Context, edgeID string, validTo time.Time) error {
	if validTo.IsZero() {
		validTo = time.Now().UTC()
	}
	res, err := db.sql.ExecContext(ctx,
		`UPDATE edges SET valid_to = ?, expired_at = ? WHERE id = ? AND expired_at IS NULL`,
		formatTime(validTo), formatTime(time.Now().UTC()), edgeID,
	)
	if err != nil {
		return fmt.Errorf("expire edge: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// QueryGraph returns entities and edges in namespace valid at asOf (or currently active when asOf == nil).
// Bi-temporal event-time boundary is half-open: valid_from <= T AND (valid_to IS NULL OR valid_to > T).
func (db *DB) QueryGraph(ctx context.Context, namespace string, asOf *time.Time) ([]domain.Entity, []domain.Edge, error) {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = "default"
	}

	entRows, err := db.sql.QueryContext(ctx,
		`SELECT id, namespace, name, entity_type, summary, created_at, updated_at FROM entities WHERE namespace = ? ORDER BY name ASC`,
		namespace,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("query entities: %w", err)
	}
	defer entRows.Close()

	var entities []domain.Entity
	for entRows.Next() {
		var e domain.Entity
		var created, updated string
		if err := entRows.Scan(&e.ID, &e.Namespace, &e.Name, &e.Type, &e.Summary, &created, &updated); err != nil {
			return nil, nil, fmt.Errorf("scan entity: %w", err)
		}
		e.CreatedAt = parseTime(created)
		e.UpdatedAt = parseTime(updated)
		entities = append(entities, e)
	}
	if err := entRows.Err(); err != nil {
		return nil, nil, err
	}
	_ = entRows.Close()

	var (
		edgeRows *sql.Rows
	)
	if asOf == nil {
		edgeRows, err = db.sql.QueryContext(ctx, `
			SELECT id, namespace, source_entity_id, target_entity_id, relation,
			       fact_text, source_memory_id, weight, valid_from, valid_to, created_at, expired_at
			FROM edges
			WHERE namespace = ? AND valid_to IS NULL AND expired_at IS NULL
			ORDER BY created_at DESC`, namespace)
	} else {
		ts := formatTime(*asOf)
		edgeRows, err = db.sql.QueryContext(ctx, `
			SELECT id, namespace, source_entity_id, target_entity_id, relation,
			       fact_text, source_memory_id, weight, valid_from, valid_to, created_at, expired_at
			FROM edges
			WHERE namespace = ?
			  AND valid_from <= ?
			  AND (valid_to IS NULL OR valid_to > ?)
			ORDER BY created_at DESC`, namespace, ts, ts)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("query edges: %w", err)
	}
	defer edgeRows.Close()

	var edges []domain.Edge
	for edgeRows.Next() {
		var (
			ed                   domain.Edge
			validFrom, createdAt string
			validTo, expiredAt   sql.NullString
		)
		if err := edgeRows.Scan(
			&ed.ID, &ed.Namespace, &ed.SourceEntityID, &ed.TargetEntityID, &ed.Relation,
			&ed.FactText, &ed.SourceMemoryID, &ed.Weight, &validFrom, &validTo, &createdAt, &expiredAt,
		); err != nil {
			return nil, nil, fmt.Errorf("scan edge: %w", err)
		}
		ed.ValidFrom = parseTime(validFrom)
		ed.ValidTo = parseNullTime(validTo)
		ed.CreatedAt = parseTime(createdAt)
		ed.ExpiredAt = parseNullTime(expiredAt)
		edges = append(edges, ed)
	}
	return entities, edges, edgeRows.Err()
}

// FindEntitiesByQuery finds entities in namespace whose name matches any token in query (case-insensitive).
func (db *DB) FindEntitiesByQuery(ctx context.Context, namespace, query string, limit int) ([]domain.Entity, error) {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = "default"
	}
	if limit <= 0 {
		limit = 10
	}

	rawTokens := strings.Fields(strings.ToLower(query))
	if len(rawTokens) == 0 {
		return nil, nil
	}

	var conds []string
	args := []any{namespace}
	seen := make(map[string]struct{})
	for _, tok := range rawTokens {
		clean := strings.Trim(tok, `.,!?;:"'()[]{}`)
		if len(clean) < 2 {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(clean)
		conds = append(conds, `LOWER(name) LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escaped+"%")
		if len(conds) >= 24 {
			break
		}
	}
	if len(conds) == 0 {
		return nil, nil
	}
	args = append(args, limit)

	sqlStr := fmt.Sprintf(`
		SELECT id, namespace, name, entity_type, summary, created_at, updated_at
		FROM entities
		WHERE namespace = ? AND (%s)
		ORDER BY LENGTH(name) ASC
		LIMIT ?`, strings.Join(conds, " OR "))

	rows, err := db.sql.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, fmt.Errorf("find entities: %w", err)
	}
	defer rows.Close()

	var out []domain.Entity
	for rows.Next() {
		var e domain.Entity
		var created, updated string
		if err := rows.Scan(&e.ID, &e.Namespace, &e.Name, &e.Type, &e.Summary, &created, &updated); err != nil {
			return nil, fmt.Errorf("scan entity: %w", err)
		}
		e.CreatedAt = parseTime(created)
		e.UpdatedAt = parseTime(updated)
		out = append(out, e)
	}
	return out, rows.Err()
}
