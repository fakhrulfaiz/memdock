package domain

import (
	"context"
	"time"
)

// Store defines the persistence contract implemented by sqlite (and future backends like postgres).
// Keeping this interface in domain lets retrieval, api, mcp, and cli depend only on contracts.
type Store interface {
	// Memories
	AddMemory(ctx context.Context, m Memory, supersedesID string) (Memory, bool, error)
	GetMemory(ctx context.Context, id string) (Memory, error)
	UpdateMemory(ctx context.Context, id string, patch MemoryPatch, actor string) (Memory, error)
	ListMemories(ctx context.Context, filter MemoryFilter) ([]Memory, error)
	ListAllActiveMemories(ctx context.Context) ([]Memory, error)
	ForgetMemory(ctx context.Context, id, actor string) error
	DeleteMemoriesByScope(ctx context.Context, scope Scope, actor string) ([]string, error)
	ReinforceMemory(ctx context.Context, id string) error
	SearchMemoriesFTS(ctx context.Context, scope Scope, memType MemoryType, ftsQuery string, includeExpired bool, limit int) ([]LexicalHit, error)
	ListEvents(ctx context.Context, memoryID string, limit int) ([]MemoryEvent, error)

	// Working Blocks
	GetBlock(ctx context.Context, scope Scope, label string) (WorkingBlock, error)
	SetBlock(ctx context.Context, scope Scope, label, content string, maxChars, expectedVersion int) (WorkingBlock, error)
	ListBlocks(ctx context.Context, scope Scope) ([]WorkingBlock, error)
	DeleteBlock(ctx context.Context, scope Scope, label string) error

	// Bi-Temporal Knowledge Graph
	UpsertEntity(ctx context.Context, e Entity) (Entity, error)
	AddEdge(ctx context.Context, edge Edge) (Edge, error)
	ExpireEdge(ctx context.Context, edgeID string, validTo time.Time) error
	QueryGraph(ctx context.Context, namespace string, asOf *time.Time) ([]Entity, []Edge, error)
	FindEntitiesByQuery(ctx context.Context, namespace, query string, limit int) ([]Entity, error)

	// Knowledge Base (strictly separated from Memory)
	UpsertKBDocument(ctx context.Context, doc KBDocument, chunks []KBChunk) (KBDocument, bool, error)
	ListKBDocuments(ctx context.Context, namespace string, limit int) ([]KBDocument, error)
	ListKBChunks(ctx context.Context, namespace string) ([]KBChunk, error)
	DeleteKBDocument(ctx context.Context, id string) error
	DeleteKBDocumentByPath(ctx context.Context, namespace, sourcePath string) error
	SearchKB(ctx context.Context, namespace, ftsQuery string, limit int) ([]KBSearchHit, error)
	UpsertKBEmbedding(ctx context.Context, chunkID int64, docID, namespace string, vec []float32) error
	SearchKBVectors(ctx context.Context, namespace string, queryVec []float32, limit int) ([]KBSearchHit, error)

	Close() error
}
