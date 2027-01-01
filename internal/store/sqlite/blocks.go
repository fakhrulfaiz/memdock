package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
)

const defaultBlockMaxChars = 4000

// GetBlock retrieves a single pinned Working Block by scope and label.
func (db *DB) GetBlock(ctx context.Context, scope domain.Scope, label string) (domain.WorkingBlock, error) {
	scope = scope.Normalize()
	label = strings.TrimSpace(label)
	if label == "" {
		return domain.WorkingBlock{}, fmt.Errorf("%w: label is required", domain.ErrInvalidInput)
	}

	var (
		b         domain.WorkingBlock
		updatedAt string
	)
	err := db.sql.QueryRowContext(ctx, `
		SELECT id, namespace, scope_user, scope_project, scope_agent, scope_run, label, content, max_chars, version, updated_at
		FROM working_blocks
		WHERE namespace = ? AND scope_user = ? AND scope_project = ? AND scope_agent = ? AND scope_run = ? AND label = ?`,
		scope.Namespace, scope.User, scope.Project, scope.Agent, scope.Run, label,
	).Scan(
		&b.ID, &b.Scope.Namespace, &b.Scope.User, &b.Scope.Project, &b.Scope.Agent, &b.Scope.Run,
		&b.Label, &b.Content, &b.MaxChars, &b.Version, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.WorkingBlock{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.WorkingBlock{}, fmt.Errorf("get block %q: %w", label, err)
	}
	b.UpdatedAt = parseTime(updatedAt)
	return b, nil
}

// SetBlock creates or updates a Working Block, enforcing max_chars and optional optimistic locking (expectedVersion > 0).
func (db *DB) SetBlock(ctx context.Context, scope domain.Scope, label, content string, maxChars, expectedVersion int) (domain.WorkingBlock, error) {
	scope = scope.Normalize()
	label = strings.TrimSpace(label)
	if label == "" {
		return domain.WorkingBlock{}, fmt.Errorf("%w: label is required", domain.ErrInvalidInput)
	}

	now := time.Now().UTC()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return domain.WorkingBlock{}, fmt.Errorf("begin set block: %w", err)
	}
	defer tx.Rollback()

	var (
		existingID      string
		existingVersion int
		existingMax     int
	)
	err = tx.QueryRowContext(ctx, `
		SELECT id, version, max_chars FROM working_blocks
		WHERE namespace = ? AND scope_user = ? AND scope_project = ? AND scope_agent = ? AND scope_run = ? AND label = ?`,
		scope.Namespace, scope.User, scope.Project, scope.Agent, scope.Run, label,
	).Scan(&existingID, &existingVersion, &existingMax)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		if expectedVersion > 0 {
			return domain.WorkingBlock{}, domain.ErrVersionConflict
		}
		effectiveMax := maxChars
		if effectiveMax <= 0 {
			effectiveMax = defaultBlockMaxChars
		}
		if len([]rune(content)) > effectiveMax {
			return domain.WorkingBlock{}, fmt.Errorf("%w: %d > %d", domain.ErrBlockTooLarge, len([]rune(content)), effectiveMax)
		}
		b := domain.WorkingBlock{
			ID:        newID("blk"),
			Scope:     scope,
			Label:     label,
			Content:   content,
			MaxChars:  effectiveMax,
			Version:   1,
			UpdatedAt: now,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO working_blocks (id, namespace, scope_user, scope_project, scope_agent, scope_run, label, content, max_chars, version, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			b.ID, scope.Namespace, scope.User, scope.Project, scope.Agent, scope.Run, b.Label, b.Content, b.MaxChars, b.Version, formatTime(now),
		); err != nil {
			return domain.WorkingBlock{}, fmt.Errorf("insert block: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return domain.WorkingBlock{}, err
		}
		return b, nil

	case err != nil:
		return domain.WorkingBlock{}, fmt.Errorf("lookup block: %w", err)

	default:
		if expectedVersion > 0 && existingVersion != expectedVersion {
			return domain.WorkingBlock{}, domain.ErrVersionConflict
		}
		// Preserve existing max_chars when caller omits it (maxChars <= 0).
		effectiveMax := maxChars
		if effectiveMax <= 0 {
			effectiveMax = existingMax
		}
		if len([]rune(content)) > effectiveMax {
			return domain.WorkingBlock{}, fmt.Errorf("%w: %d > %d", domain.ErrBlockTooLarge, len([]rune(content)), effectiveMax)
		}
		nextVersion := existingVersion + 1
		res, err := tx.ExecContext(ctx, `
			UPDATE working_blocks
			SET content = ?, max_chars = ?, version = ?, updated_at = ?
			WHERE id = ? AND version = ?`,
			content, effectiveMax, nextVersion, formatTime(now), existingID, existingVersion,
		)
		if err != nil {
			return domain.WorkingBlock{}, fmt.Errorf("update block: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return domain.WorkingBlock{}, domain.ErrVersionConflict
		}
		if err := tx.Commit(); err != nil {
			return domain.WorkingBlock{}, err
		}
		return domain.WorkingBlock{
			ID:        existingID,
			Scope:     scope,
			Label:     label,
			Content:   content,
			MaxChars:  effectiveMax,
			Version:   nextVersion,
			UpdatedAt: now,
		}, nil
	}
}

// ListBlocks returns all Working Blocks matching scope.
func (db *DB) ListBlocks(ctx context.Context, scope domain.Scope) ([]domain.WorkingBlock, error) {
	scope = scope.Normalize()
	var where []string
	var args []any

	where = append(where, "namespace = ?")
	args = append(args, scope.Namespace)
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

	query := fmt.Sprintf(`
		SELECT id, namespace, scope_user, scope_project, scope_agent, scope_run, label, content, max_chars, version, updated_at
		FROM working_blocks
		WHERE %s
		ORDER BY label ASC`, strings.Join(where, " AND "))

	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list blocks: %w", err)
	}
	defer rows.Close()

	var out []domain.WorkingBlock
	for rows.Next() {
		var (
			b         domain.WorkingBlock
			updatedAt string
		)
		if err := rows.Scan(
			&b.ID, &b.Scope.Namespace, &b.Scope.User, &b.Scope.Project, &b.Scope.Agent, &b.Scope.Run,
			&b.Label, &b.Content, &b.MaxChars, &b.Version, &updatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan block: %w", err)
		}
		b.UpdatedAt = parseTime(updatedAt)
		out = append(out, b)
	}
	return out, rows.Err()
}

// DeleteBlock removes a Working Block by exact scope and label.
func (db *DB) DeleteBlock(ctx context.Context, scope domain.Scope, label string) error {
	scope = scope.Normalize()
	res, err := db.sql.ExecContext(ctx, `
		DELETE FROM working_blocks
		WHERE namespace = ? AND scope_user = ? AND scope_project = ? AND scope_agent = ? AND scope_run = ? AND label = ?`,
		scope.Namespace, scope.User, scope.Project, scope.Agent, scope.Run, strings.TrimSpace(label),
	)
	if err != nil {
		return fmt.Errorf("delete block: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.ErrNotFound
	}
	return nil
}
