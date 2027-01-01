// Package domain holds pure, dependency-free types and storage contracts for memdock.
package domain

import (
	"errors"
	"strings"
	"time"
)

// Sentinel errors returned by Store implementations so callers can check with errors.Is.
var (
	ErrNotFound        = errors.New("not found")
	ErrVersionConflict = errors.New("version conflict")
	ErrBlockTooLarge   = errors.New("working block exceeds max_chars")
	ErrInvalidInput    = errors.New("invalid input")
	ErrImmutable       = errors.New("memory is immutable")
)

// MemoryType classifies a memory according to the CoALA taxonomy.
type MemoryType string

const (
	MemoryEpisodic   MemoryType = "episodic"
	MemorySemantic   MemoryType = "semantic"
	MemoryProcedural MemoryType = "procedural"
)

// Valid reports whether t is a known MemoryType.
func (t MemoryType) Valid() bool {
	switch t {
	case MemoryEpisodic, MemorySemantic, MemoryProcedural:
		return true
	default:
		return false
	}
}

// Scope isolates memories, blocks, and graph data across tenants, users, projects, agents, and runs.
type Scope struct {
	Namespace string `json:"namespace"`
	User      string `json:"user,omitempty"`
	Project   string `json:"project,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Run       string `json:"run,omitempty"`
}

// Normalize trims whitespace and ensures Namespace defaults to "default".
func (s Scope) Normalize() Scope {
	s.Namespace = strings.TrimSpace(s.Namespace)
	if s.Namespace == "" {
		s.Namespace = "default"
	}
	s.User = strings.TrimSpace(s.User)
	s.Project = strings.TrimSpace(s.Project)
	s.Agent = strings.TrimSpace(s.Agent)
	s.Run = strings.TrimSpace(s.Run)
	return s
}

// WorkingBlock is a Letta-style pinned, always-loadable editable memory block.
type WorkingBlock struct {
	ID        string    `json:"id"`
	Scope     Scope     `json:"scope"`
	Label     string    `json:"label"`
	Content   string    `json:"content"`
	MaxChars  int       `json:"max_chars"`
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Memory is an atomic episodic, semantic, or procedural memory record with provenance and decay state.
type Memory struct {
	ID             string     `json:"id"`
	Scope          Scope      `json:"scope"`
	Type           MemoryType `json:"type"`
	Content        string     `json:"content"`
	ContentHash    string     `json:"content_hash,omitempty"`
	Summary        string     `json:"summary,omitempty"`
	SourceType     string         `json:"source_type,omitempty"`
	SourceRef      string         `json:"source_ref,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	Categories     []string       `json:"categories,omitempty"`
	Immutable      bool           `json:"immutable,omitempty"`
	ExpiresAt      *time.Time     `json:"expires_at,omitempty"`
	Importance     float64        `json:"importance"`
	Confidence     float64        `json:"confidence"`
	Stability      float64        `json:"stability"` // Ebbinghaus half-life in days
	AccessCount    int            `json:"access_count"`
	LastAccessedAt time.Time      `json:"last_accessed_at"`
	ValidFrom      time.Time      `json:"valid_from"`
	ValidTo        *time.Time     `json:"valid_to,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	ExpiredAt      *time.Time     `json:"expired_at,omitempty"`
}

// MemoryPatch specifies optional fields to update in-place on an existing Memory.
type MemoryPatch struct {
	Content    *string
	Summary    *string
	Metadata   map[string]any
	Categories []string
	Importance *float64
	ExpiresAt  *time.Time
	ClearTTL   bool
}

// MemoryFilter narrows ListMemories queries.
type MemoryFilter struct {
	Scope          Scope
	Type           MemoryType
	Category       string
	Filters        map[string]any
	IncludeExpired bool
	Limit          int
}

// MemoryLink connects two memories associatively (A-MEM / Zettelkasten style).
type MemoryLink struct {
	ID           string    `json:"id"`
	FromMemoryID string    `json:"from_memory_id"`
	ToMemoryID   string    `json:"to_memory_id"`
	Relation     string    `json:"relation"` // relates_to | supports | contradicts | supersedes
	Weight       float64   `json:"weight"`
	CreatedAt    time.Time `json:"created_at"`
}

// Entity is a node in the bi-temporal knowledge graph.
type Entity struct {
	ID        string    `json:"id"`
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	Type      string    `json:"type"` // person | project | tool | concept | file
	Summary   string    `json:"summary,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Edge is a bi-temporal directed relationship between two entities.
// Event time: [ValidFrom, ValidTo). Ingestion time: [CreatedAt, ExpiredAt).
type Edge struct {
	ID             string     `json:"id"`
	Namespace      string     `json:"namespace"`
	SourceEntityID string     `json:"source_entity_id"`
	TargetEntityID string     `json:"target_entity_id"`
	Relation       string     `json:"relation"`
	FactText       string     `json:"fact_text,omitempty"`
	SourceMemoryID string     `json:"source_memory_id,omitempty"`
	Weight         float64    `json:"weight"`
	ValidFrom      time.Time  `json:"valid_from"`
	ValidTo        *time.Time `json:"valid_to,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	ExpiredAt      *time.Time `json:"expired_at,omitempty"`
}

// MemoryEvent is an immutable audit log entry for every write/mutation.
type MemoryEvent struct {
	Seq        int64     `json:"seq"`
	MemoryID   string    `json:"memory_id"`
	Action     string    `json:"action"` // ADD | UPDATE | SUPERSEDE | EXPIRE | REINFORCE | REFLECT
	Actor      string    `json:"actor,omitempty"`
	DetailJSON string    `json:"detail_json,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// LexicalHit is a single BM25 match returned from SQLite FTS5.
type LexicalHit struct {
	MemoryID string
	BM25     float64 // SQLite FTS5 rank (more negative = better match)
	Rank     int     // 1-based position
}

// RecallQuery configures a hybrid retrieval call.
type RecallQuery struct {
	Query     string         `json:"query"`
	Scope     Scope          `json:"scope"`
	Type      MemoryType     `json:"type,omitempty"`
	Category  string         `json:"category,omitempty"`
	Filters   map[string]any `json:"filters,omitempty"`
	MinScore  float64        `json:"min_score,omitempty"`
	AsOf      *time.Time     `json:"as_of,omitempty"`
	Limit     int            `json:"limit,omitempty"`
	Reinforce bool           `json:"reinforce,omitempty"`
}

// ScoreBreakdown exposes every component of a RecallResult's final score for debugging.
type ScoreBreakdown struct {
	LexicalRank int     `json:"lexical_rank,omitempty"`
	VectorRank  int     `json:"vector_rank,omitempty"`
	GraphRank   int     `json:"graph_rank,omitempty"`
	GraphPPR    float64 `json:"graph_ppr,omitempty"`
	RerankScore float64 `json:"rerank_score,omitempty"`
	RRFScore    float64 `json:"rrf_score"`
	DecayFactor float64 `json:"decay_factor"`
	FinalScore  float64 `json:"final_score"`
}

// RecallResult pairs a retrieved Memory with its explainable ScoreBreakdown.
type RecallResult struct {
	Memory Memory         `json:"memory"`
	Score  ScoreBreakdown `json:"score"`
}

// KBDocument represents a file indexed into the Knowledge Base (strictly separated from Memory).
type KBDocument struct {
	ID          string    `json:"id"`
	Namespace   string    `json:"namespace"`
	SourcePath  string    `json:"source_path"`
	ContentHash string    `json:"content_hash"`
	MimeType    string    `json:"mime_type"`
	ChunkCount  int       `json:"chunk_count"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// KBChunk is a heading-aware text chunk belonging to a KBDocument.
type KBChunk struct {
	ChunkID    int64  `json:"chunk_id"`
	DocID      string `json:"doc_id"`
	Namespace  string `json:"namespace"`
	ChunkIndex int    `json:"chunk_index"`
	Heading    string `json:"heading"`
	Text       string `json:"text"`
	TokenCount int    `json:"token_count"`
}

// KBSearchHit is a ranked Knowledge Base search result.
type KBSearchHit struct {
	ChunkID    int64   `json:"chunk_id"`
	DocID      string  `json:"doc_id"`
	SourcePath string  `json:"source_path"`
	Heading    string  `json:"heading"`
	Text       string  `json:"text"`
	Score      float64 `json:"score"`
}
