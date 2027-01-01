package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/vector"
)

// UpsertKBDocument stores a document and its chunks transactionally in the Knowledge Base.
// If an existing document at (namespace, source_path) has the same ContentHash, it skips re-chunking and returns unchanged=true.
func (db *DB) UpsertKBDocument(ctx context.Context, doc domain.KBDocument, chunks []domain.KBChunk) (domain.KBDocument, bool, error) {
	doc.Namespace = strings.TrimSpace(doc.Namespace)
	if doc.Namespace == "" {
		doc.Namespace = "default"
	}
	doc.SourcePath = strings.TrimSpace(doc.SourcePath)
	if doc.SourcePath == "" {
		return domain.KBDocument{}, false, fmt.Errorf("%w: source_path is required", domain.ErrInvalidInput)
	}
	if doc.MimeType == "" {
		doc.MimeType = "text/plain"
	}

	now := time.Now().UTC()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return domain.KBDocument{}, false, fmt.Errorf("begin upsert kb doc: %w", err)
	}
	defer tx.Rollback()

	var existingID, existingHash, existingUpdated string
	var existingChunks int
	err = tx.QueryRowContext(ctx,
		`SELECT id, content_hash, chunk_count, updated_at FROM kb_documents WHERE namespace = ? AND source_path = ?`,
		doc.Namespace, doc.SourcePath,
	).Scan(&existingID, &existingHash, &existingChunks, &existingUpdated)

	if err == nil && existingHash == doc.ContentHash && doc.ContentHash != "" {
		doc.ID = existingID
		doc.ChunkCount = existingChunks
		doc.UpdatedAt = parseTime(existingUpdated)
		return doc, true, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.KBDocument{}, false, fmt.Errorf("lookup kb doc: %w", err)
	}

	if existingID != "" {
		doc.ID = existingID
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_chunks_fts WHERE doc_id = ?`, doc.ID); err != nil {
			return domain.KBDocument{}, false, fmt.Errorf("clear kb_chunks_fts: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM kb_chunks WHERE doc_id = ?`, doc.ID); err != nil {
			return domain.KBDocument{}, false, fmt.Errorf("clear kb_chunks: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE kb_documents SET content_hash = ?, mime_type = ?, chunk_count = ?, updated_at = ? WHERE id = ?`,
			doc.ContentHash, doc.MimeType, len(chunks), formatTime(now), doc.ID,
		); err != nil {
			return domain.KBDocument{}, false, fmt.Errorf("update kb doc: %w", err)
		}
	} else {
		if doc.ID == "" {
			doc.ID = newID("doc")
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO kb_documents (id, namespace, source_path, content_hash, mime_type, chunk_count, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			doc.ID, doc.Namespace, doc.SourcePath, doc.ContentHash, doc.MimeType, len(chunks), formatTime(now),
		); err != nil {
			return domain.KBDocument{}, false, fmt.Errorf("insert kb doc: %w", err)
		}
	}

	for i, ch := range chunks {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO kb_chunks (doc_id, namespace, chunk_index, heading, text, token_count) VALUES (?, ?, ?, ?, ?, ?)`,
			doc.ID, doc.Namespace, i, ch.Heading, ch.Text, ch.TokenCount,
		)
		if err != nil {
			return domain.KBDocument{}, false, fmt.Errorf("insert kb_chunk %d: %w", i, err)
		}
		chunkID, _ := res.LastInsertId()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO kb_chunks_fts (chunk_id, doc_id, namespace, heading, text) VALUES (?, ?, ?, ?, ?)`,
			chunkID, doc.ID, doc.Namespace, ch.Heading, ch.Text,
		); err != nil {
			return domain.KBDocument{}, false, fmt.Errorf("insert kb_chunks_fts %d: %w", i, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return domain.KBDocument{}, false, fmt.Errorf("commit kb doc: %w", err)
	}
	doc.ChunkCount = len(chunks)
	doc.UpdatedAt = now
	return doc, false, nil
}

// ListKBDocuments lists indexed Knowledge Base documents in namespace.
func (db *DB) ListKBDocuments(ctx context.Context, namespace string, limit int) ([]domain.KBDocument, error) {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = "default"
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := db.sql.QueryContext(ctx, `
		SELECT id, namespace, source_path, content_hash, mime_type, chunk_count, updated_at
		FROM kb_documents
		WHERE namespace = ?
		ORDER BY source_path ASC
		LIMIT ?`, namespace, limit)
	if err != nil {
		return nil, fmt.Errorf("list kb docs: %w", err)
	}
	defer rows.Close()

	var out []domain.KBDocument
	for rows.Next() {
		var d domain.KBDocument
		var updated string
		if err := rows.Scan(&d.ID, &d.Namespace, &d.SourcePath, &d.ContentHash, &d.MimeType, &d.ChunkCount, &updated); err != nil {
			return nil, fmt.Errorf("scan kb doc: %w", err)
		}
		d.UpdatedAt = parseTime(updated)
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListKBChunks returns all chunks in namespace (used for batch KB embedding reindex).
func (db *DB) ListKBChunks(ctx context.Context, namespace string) ([]domain.KBChunk, error) {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = "default"
	}
	rows, err := db.sql.QueryContext(ctx, `
		SELECT chunk_id, doc_id, namespace, chunk_index, heading, text, token_count
		FROM kb_chunks
		WHERE namespace = ?
		ORDER BY chunk_id ASC`, namespace)
	if err != nil {
		return nil, fmt.Errorf("list kb chunks: %w", err)
	}
	defer rows.Close()

	var out []domain.KBChunk
	for rows.Next() {
		var c domain.KBChunk
		if err := rows.Scan(&c.ChunkID, &c.DocID, &c.Namespace, &c.ChunkIndex, &c.Heading, &c.Text, &c.TokenCount); err != nil {
			return nil, fmt.Errorf("scan kb chunk: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteKBDocumentByPath removes a Knowledge Base document by (namespace, source_path).
func (db *DB) DeleteKBDocumentByPath(ctx context.Context, namespace, sourcePath string) error {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = "default"
	}
	var id string
	err := db.sql.QueryRowContext(ctx,
		`SELECT id FROM kb_documents WHERE namespace = ? AND source_path = ?`,
		namespace, strings.TrimSpace(sourcePath),
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return err
	}
	return db.DeleteKBDocument(ctx, id)
}

// UpsertKBEmbedding stores a float32 embedding for a KB chunk (isolated from memory_embeddings).
func (db *DB) UpsertKBEmbedding(ctx context.Context, chunkID int64, docID, namespace string, vec []float32) error {
	if chunkID <= 0 || len(vec) == 0 {
		return fmt.Errorf("%w: chunk_id and non-empty vector required", domain.ErrInvalidInput)
	}
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = "default"
	}
	_, err := db.sql.ExecContext(ctx, `
		INSERT INTO kb_embeddings (chunk_id, doc_id, namespace, dim, vector_blob, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(chunk_id) DO UPDATE SET
			doc_id = excluded.doc_id,
			namespace = excluded.namespace,
			dim = excluded.dim,
			vector_blob = excluded.vector_blob,
			updated_at = excluded.updated_at`,
		chunkID, docID, namespace, len(vec), vector.EncodeFloat32(vec), formatTime(time.Now().UTC()),
	)
	return err
}

// SearchKBVectors runs cosine similarity search strictly over kb_embeddings in namespace.
func (db *DB) SearchKBVectors(ctx context.Context, namespace string, queryVec []float32, limit int) ([]domain.KBSearchHit, error) {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = "default"
	}
	if len(queryVec) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}

	rows, err := db.sql.QueryContext(ctx, `
		SELECT e.chunk_id, c.doc_id, d.source_path, c.heading, c.text, e.vector_blob
		FROM kb_embeddings e
		JOIN kb_chunks c ON c.chunk_id = e.chunk_id
		JOIN kb_documents d ON d.id = c.doc_id
		WHERE e.namespace = ? AND e.dim = ?`, namespace, len(queryVec))
	if err != nil {
		return nil, fmt.Errorf("search kb vectors: %w", err)
	}
	defer rows.Close()

	var hits []domain.KBSearchHit
	for rows.Next() {
		var h domain.KBSearchHit
		var blob []byte
		if err := rows.Scan(&h.ChunkID, &h.DocID, &h.SourcePath, &h.Heading, &h.Text, &blob); err != nil {
			return nil, fmt.Errorf("scan kb vector hit: %w", err)
		}
		v := vector.DecodeFloat32(blob)
		score := vector.CosineSimilarity(queryVec, v)
		if score > 0 {
			h.Score = score
			hits = append(hits, h)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ChunkID < hits[j].ChunkID
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// DeleteKBDocument removes a document, its chunks, and its FTS entries.
func (db *DB) DeleteKBDocument(ctx context.Context, id string) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_chunks_fts WHERE doc_id = ?`, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM kb_documents WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.ErrNotFound
	}
	return tx.Commit()
}

// SearchKB runs an FTS5 BM25 search strictly over Knowledge Base chunks in namespace.
func (db *DB) SearchKB(ctx context.Context, namespace, ftsQuery string, limit int) ([]domain.KBSearchHit, error) {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = "default"
	}
	if strings.TrimSpace(ftsQuery) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}

	rows, err := db.sql.QueryContext(ctx, `
		SELECT c.chunk_id, c.doc_id, d.source_path, c.heading, c.text, -bm25(kb_chunks_fts) AS score
		FROM kb_chunks_fts f
		JOIN kb_chunks c ON c.chunk_id = f.chunk_id
		JOIN kb_documents d ON d.id = c.doc_id
		WHERE kb_chunks_fts MATCH ?
		  AND f.namespace = ?
		ORDER BY bm25(kb_chunks_fts) ASC
		LIMIT ?`, ftsQuery, namespace, limit)
	if err != nil {
		return nil, fmt.Errorf("search kb: %w", err)
	}
	defer rows.Close()

	var out []domain.KBSearchHit
	for rows.Next() {
		var h domain.KBSearchHit
		if err := rows.Scan(&h.ChunkID, &h.DocID, &h.SourcePath, &h.Heading, &h.Text, &h.Score); err != nil {
			return nil, fmt.Errorf("scan kb hit: %w", err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
