package retrieval

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/graph"
)

const rrfK = 60.0

// Engine coordinates multi-signal retrieval (Lexical FTS5 + Graph PPR + future VectorStore)
// and computes explainable ScoreBreakdowns.
type Engine struct {
	store domain.Store
	now   func() time.Time
}

// NewEngine creates a retrieval Engine backed by store.
func NewEngine(store domain.Store) *Engine {
	return &Engine{
		store: store,
		now:   func() time.Time { return time.Now().UTC() },
	}
}

// Recall executes hybrid retrieval (FTS5 BM25 + Entity-seeded Graph PPR -> RRF -> Ebbinghaus Decay).
func (e *Engine) Recall(ctx context.Context, q domain.RecallQuery) ([]domain.RecallResult, error) {
	q.Scope = q.Scope.Normalize()
	if q.Limit <= 0 {
		q.Limit = 10
	}
	candidateLimit := q.Limit * 3
	if candidateLimit < 20 {
		candidateLimit = 20
	}

	// 1. Lexical signal (SQLite FTS5 BM25)
	ftsExpr := SanitizeFTSQuery(q.Query)
	lexicalRank := make(map[string]int)
	if ftsExpr != "" {
		hits, err := e.store.SearchMemoriesFTS(ctx, q.Scope, ftsExpr, candidateLimit)
		if err != nil {
			return nil, fmt.Errorf("lexical search: %w", err)
		}
		for _, h := range hits {
			lexicalRank[h.MemoryID] = h.Rank
		}
	}

	// 2. Graph signal (Entity seed match -> Personalized PageRank -> linked memories)
	graphPPR := make(map[string]float64)
	graphRank := make(map[string]int)
	seedEntities, err := e.store.FindEntitiesByQuery(ctx, q.Scope.Namespace, q.Query, 10)
	if err != nil {
		return nil, fmt.Errorf("find seed entities: %w", err)
	}
	if len(seedEntities) > 0 {
		_, edges, err := e.store.QueryGraph(ctx, q.Scope.Namespace, q.AsOf)
		if err != nil {
			return nil, fmt.Errorf("query graph for ppr: %w", err)
		}
		seeds := make(map[string]float64, len(seedEntities))
		for _, ent := range seedEntities {
			seeds[ent.ID] = 1.0
		}
		entityScores := graph.PersonalizedPageRank(edges, seeds, graph.DefaultPPROptions())

		// Project entity PPR scores onto edges' source_memory_id.
		for _, ed := range edges {
			if ed.SourceMemoryID == "" {
				continue
			}
			score := entityScores[ed.SourceEntityID] + entityScores[ed.TargetEntityID]
			if score > graphPPR[ed.SourceMemoryID] {
				graphPPR[ed.SourceMemoryID] = score
			}
		}

		// Rank graph-discovered memories descending by PPR score.
		type gItem struct {
			id    string
			score float64
		}
		var ranked []gItem
		for id, s := range graphPPR {
			if s > 0 {
				ranked = append(ranked, gItem{id: id, score: s})
			}
		}
		sort.Slice(ranked, func(i, j int) bool {
			if ranked[i].score != ranked[j].score {
				return ranked[i].score > ranked[j].score
			}
			return ranked[i].id < ranked[j].id
		})
		for i, item := range ranked {
			graphRank[item.id] = i + 1
		}
	}

	// 3. Union candidate memory IDs and fuse via Reciprocal Rank Fusion + Decay.
	candidates := make(map[string]struct{}, len(lexicalRank)+len(graphRank))
	for id := range lexicalRank {
		candidates[id] = struct{}{}
	}
	for id := range graphRank {
		candidates[id] = struct{}{}
	}

	now := e.now()
	if q.AsOf != nil {
		now = *q.AsOf
	}

	var results []domain.RecallResult
	for id := range candidates {
		mem, err := e.store.GetMemory(ctx, id)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("load candidate %s: %w", id, err)
		}
		// Enforce scope & expiration invariants even for graph-discovered memories.
		if mem.Scope.Namespace != q.Scope.Namespace {
			continue
		}
		if q.Scope.User != "" && mem.Scope.User != q.Scope.User {
			continue
		}
		if q.Scope.Project != "" && mem.Scope.Project != q.Scope.Project {
			continue
		}
		if q.Scope.Agent != "" && mem.Scope.Agent != q.Scope.Agent {
			continue
		}
		if q.Type != "" && mem.Type != q.Type {
			continue
		}
		if q.AsOf == nil {
			if mem.ExpiredAt != nil {
				continue
			}
		} else {
			if mem.ValidFrom.After(*q.AsOf) {
				continue
			}
			if mem.ValidTo != nil && !mem.ValidTo.After(*q.AsOf) {
				continue
			}
		}

		lr := lexicalRank[id]
		gr := graphRank[id]
		var rrf float64
		if lr > 0 {
			rrf += 1.0 / (rrfK + float64(lr))
		}
		if gr > 0 {
			rrf += 1.0 / (rrfK + float64(gr))
		}

		decay := EbbinghausDecay(mem.LastAccessedAt, now, mem.Stability)
		importanceFactor := 0.5 + 0.5*mem.Importance
		final := rrf * decay * importanceFactor * mem.Confidence

		results = append(results, domain.RecallResult{
			Memory: mem,
			Score: domain.ScoreBreakdown{
				LexicalRank: lr,
				GraphRank:   gr,
				GraphPPR:    graphPPR[id],
				RRFScore:    rrf,
				DecayFactor: decay,
				FinalScore:  final,
			},
		})
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Score.FinalScore != results[j].Score.FinalScore {
			return results[i].Score.FinalScore > results[j].Score.FinalScore
		}
		return results[i].Memory.CreatedAt.After(results[j].Memory.CreatedAt)
	})

	if len(results) > q.Limit {
		results = results[:q.Limit]
	}

	// Reinforce returned memories (Ebbinghaus spacing effect) when requested.
	if q.Reinforce {
		for _, r := range results {
			_ = e.store.ReinforceMemory(ctx, r.Memory.ID)
		}
	}

	return results, nil
}
