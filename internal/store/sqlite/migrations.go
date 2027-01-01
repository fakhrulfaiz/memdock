package sqlite

import (
	"fmt"
	"time"
)

type migration struct {
	version int
	name    string
	sql     string
}

var migrations = []migration{
	{
		version: 1,
		name:    "initial_memory_and_graph_schema",
		sql: `
CREATE TABLE IF NOT EXISTS working_blocks (
	id            TEXT PRIMARY KEY,
	namespace     TEXT NOT NULL,
	scope_user    TEXT NOT NULL DEFAULT '',
	scope_project TEXT NOT NULL DEFAULT '',
	scope_agent   TEXT NOT NULL DEFAULT '',
	label         TEXT NOT NULL,
	content       TEXT NOT NULL,
	max_chars     INTEGER NOT NULL DEFAULT 4000,
	version       INTEGER NOT NULL DEFAULT 1,
	updated_at    TEXT NOT NULL,
	UNIQUE(namespace, scope_user, scope_project, scope_agent, label)
);

CREATE TABLE IF NOT EXISTS memories (
	id               TEXT PRIMARY KEY,
	namespace        TEXT NOT NULL,
	scope_user       TEXT NOT NULL DEFAULT '',
	scope_project    TEXT NOT NULL DEFAULT '',
	scope_agent      TEXT NOT NULL DEFAULT '',
	mem_type         TEXT NOT NULL,
	content          TEXT NOT NULL,
	content_hash     TEXT NOT NULL,
	summary          TEXT NOT NULL DEFAULT '',
	source_type      TEXT NOT NULL DEFAULT 'explicit',
	source_ref       TEXT NOT NULL DEFAULT '',
	importance       REAL NOT NULL DEFAULT 0.5,
	confidence       REAL NOT NULL DEFAULT 1.0,
	stability        REAL NOT NULL DEFAULT 7.0,
	access_count     INTEGER NOT NULL DEFAULT 0,
	last_accessed_at TEXT NOT NULL,
	valid_from       TEXT NOT NULL,
	valid_to         TEXT,
	created_at       TEXT NOT NULL,
	expired_at       TEXT
);

CREATE INDEX IF NOT EXISTS idx_memories_scope ON memories(namespace, scope_user, scope_project, scope_agent);
CREATE INDEX IF NOT EXISTS idx_memories_hash  ON memories(namespace, scope_user, scope_project, scope_agent, content_hash);

CREATE VIRTUAL TABLE IF NOT EXISTS memories_fts USING fts5(
	memory_id UNINDEXED,
	namespace UNINDEXED,
	content,
	summary
);

CREATE TABLE IF NOT EXISTS memory_links (
	id             TEXT PRIMARY KEY,
	from_memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
	to_memory_id   TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
	relation       TEXT NOT NULL,
	weight         REAL NOT NULL DEFAULT 1.0,
	created_at     TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_memory_links_from ON memory_links(from_memory_id);
CREATE INDEX IF NOT EXISTS idx_memory_links_to   ON memory_links(to_memory_id);

CREATE TABLE IF NOT EXISTS entities (
	id          TEXT PRIMARY KEY,
	namespace   TEXT NOT NULL,
	name        TEXT NOT NULL,
	entity_type TEXT NOT NULL DEFAULT 'concept',
	summary     TEXT NOT NULL DEFAULT '',
	created_at  TEXT NOT NULL,
	updated_at  TEXT NOT NULL,
	UNIQUE(namespace, name)
);

CREATE INDEX IF NOT EXISTS idx_entities_ns_name ON entities(namespace, name);

CREATE TABLE IF NOT EXISTS edges (
	id               TEXT PRIMARY KEY,
	namespace        TEXT NOT NULL,
	source_entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
	target_entity_id TEXT NOT NULL REFERENCES entities(id) ON DELETE CASCADE,
	relation         TEXT NOT NULL,
	fact_text        TEXT NOT NULL DEFAULT '',
	source_memory_id TEXT NOT NULL DEFAULT '',
	weight           REAL NOT NULL DEFAULT 1.0,
	valid_from       TEXT NOT NULL,
	valid_to         TEXT,
	created_at       TEXT NOT NULL,
	expired_at       TEXT
);

CREATE INDEX IF NOT EXISTS idx_edges_ns     ON edges(namespace);
CREATE INDEX IF NOT EXISTS idx_edges_source ON edges(source_entity_id);
CREATE INDEX IF NOT EXISTS idx_edges_target ON edges(target_entity_id);

CREATE TABLE IF NOT EXISTS memory_events (
	seq         INTEGER PRIMARY KEY AUTOINCREMENT,
	memory_id   TEXT NOT NULL,
	action      TEXT NOT NULL,
	actor       TEXT NOT NULL DEFAULT '',
	detail_json TEXT NOT NULL DEFAULT '{}',
	created_at  TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_memory_events_mem ON memory_events(memory_id);
`,
	},
	{
		version: 2,
		name:    "vector_embeddings_and_metadata",
		sql: `
CREATE TABLE IF NOT EXISTS vector_meta (
	collection TEXT PRIMARY KEY,
	provider   TEXT NOT NULL,
	model      TEXT NOT NULL,
	dim        INTEGER NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS memory_embeddings (
	memory_id     TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
	namespace     TEXT NOT NULL,
	scope_user    TEXT NOT NULL DEFAULT '',
	scope_project TEXT NOT NULL DEFAULT '',
	scope_agent   TEXT NOT NULL DEFAULT '',
	dim           INTEGER NOT NULL,
	vector_blob   BLOB NOT NULL,
	updated_at    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_memory_embeddings_ns ON memory_embeddings(namespace);
`,
	},
	{
		version: 3,
		name:    "knowledge_base_documents_and_chunks",
		sql: `
CREATE TABLE IF NOT EXISTS kb_documents (
	id           TEXT PRIMARY KEY,
	namespace    TEXT NOT NULL,
	source_path  TEXT NOT NULL,
	content_hash TEXT NOT NULL,
	mime_type    TEXT NOT NULL DEFAULT 'text/plain',
	chunk_count  INTEGER NOT NULL DEFAULT 0,
	updated_at   TEXT NOT NULL,
	UNIQUE(namespace, source_path)
);

CREATE INDEX IF NOT EXISTS idx_kb_documents_ns ON kb_documents(namespace);

CREATE TABLE IF NOT EXISTS kb_chunks (
	chunk_id    INTEGER PRIMARY KEY AUTOINCREMENT,
	doc_id      TEXT NOT NULL REFERENCES kb_documents(id) ON DELETE CASCADE,
	namespace   TEXT NOT NULL,
	chunk_index INTEGER NOT NULL,
	heading     TEXT NOT NULL DEFAULT '',
	text        TEXT NOT NULL,
	token_count INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_kb_chunks_doc ON kb_chunks(doc_id);

CREATE VIRTUAL TABLE IF NOT EXISTS kb_chunks_fts USING fts5(
	chunk_id UNINDEXED,
	doc_id UNINDEXED,
	namespace UNINDEXED,
	heading,
	text
);
`,
	},
	{
		version: 4,
		name:    "knowledge_base_embeddings",
		sql: `
CREATE TABLE IF NOT EXISTS kb_embeddings (
	chunk_id   INTEGER PRIMARY KEY REFERENCES kb_chunks(chunk_id) ON DELETE CASCADE,
	doc_id     TEXT NOT NULL REFERENCES kb_documents(id) ON DELETE CASCADE,
	namespace  TEXT NOT NULL,
	dim        INTEGER NOT NULL,
	vector_blob BLOB NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_kb_embeddings_ns ON kb_embeddings(namespace);
`,
	},
	{
		version: 5,
		name:    "fts5_porter_stemming",
		sql: `
DROP TABLE IF EXISTS memories_fts;
CREATE VIRTUAL TABLE memories_fts USING fts5(
	memory_id UNINDEXED,
	namespace UNINDEXED,
	content,
	summary,
	tokenize='porter unicode61'
);
INSERT INTO memories_fts (memory_id, namespace, content, summary)
SELECT id, namespace, content, summary FROM memories;

DROP TABLE IF EXISTS kb_chunks_fts;
CREATE VIRTUAL TABLE kb_chunks_fts USING fts5(
	chunk_id UNINDEXED,
	doc_id UNINDEXED,
	namespace UNINDEXED,
	heading,
	text,
	tokenize='porter unicode61'
);
INSERT INTO kb_chunks_fts (chunk_id, doc_id, namespace, heading, text)
SELECT chunk_id, doc_id, namespace, heading, text FROM kb_chunks;
`,
	},
	{
		version: 6,
		name:    "mem0_parity_columns",
		sql: `
ALTER TABLE memories ADD COLUMN scope_run TEXT NOT NULL DEFAULT '';
ALTER TABLE memories ADD COLUMN metadata_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE memories ADD COLUMN categories_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE memories ADD COLUMN immutable INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memories ADD COLUMN expires_at TEXT;

CREATE INDEX IF NOT EXISTS idx_memories_run ON memories(namespace, scope_run);

ALTER TABLE memory_embeddings ADD COLUMN scope_run TEXT NOT NULL DEFAULT '';

CREATE TABLE working_blocks_v6 (
	id            TEXT PRIMARY KEY,
	namespace     TEXT NOT NULL,
	scope_user    TEXT NOT NULL DEFAULT '',
	scope_project TEXT NOT NULL DEFAULT '',
	scope_agent   TEXT NOT NULL DEFAULT '',
	scope_run     TEXT NOT NULL DEFAULT '',
	label         TEXT NOT NULL,
	content       TEXT NOT NULL,
	max_chars     INTEGER NOT NULL DEFAULT 4000,
	version       INTEGER NOT NULL DEFAULT 1,
	updated_at    TEXT NOT NULL,
	UNIQUE(namespace, scope_user, scope_project, scope_agent, scope_run, label)
);
INSERT INTO working_blocks_v6 (id, namespace, scope_user, scope_project, scope_agent, scope_run, label, content, max_chars, version, updated_at)
SELECT id, namespace, scope_user, scope_project, scope_agent, '', label, content, max_chars, version, updated_at FROM working_blocks;
DROP TABLE working_blocks;
ALTER TABLE working_blocks_v6 RENAME TO working_blocks;
`,
	},
}

func (db *DB) migrate() error {
	if _, err := db.sql.Exec(`
CREATE TABLE IF NOT EXISTS schema_migrations (
	version    INTEGER PRIMARY KEY,
	name       TEXT NOT NULL,
	applied_at TEXT NOT NULL
);`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	for _, m := range migrations {
		var exists int
		err := db.sql.QueryRow("SELECT COUNT(1) FROM schema_migrations WHERE version = ?", m.version).Scan(&exists)
		if err != nil {
			return fmt.Errorf("check migration %d: %w", m.version, err)
		}
		if exists > 0 {
			continue
		}

		tx, err := db.sql.Begin()
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		if _, err := tx.Exec(m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("exec migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.Exec(
			"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
			m.version, m.name, time.Now().UTC().Format(time.RFC3339Nano),
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}
