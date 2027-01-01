package retrieval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/graph"
	"github.com/fakhrulfaiz/memdock/internal/vector"
)

const (
	rrfK           = 30.0
	minVectorScore = 0.35
)

// Engine coordinates multi-signal retrieval (Lexical FTS5 + Semantic Vector + Graph PPR + optional Reranker)
// and computes explainable ScoreBreakdowns.
type Engine struct {
	store    domain.Store
	embedder embedder.Embedder
	vectors  vector.Store
	reranker Reranker
	now      func() time.Time
}

// NewEngine creates a retrieval Engine backed by store.
func NewEngine(store domain.Store) *Engine {
	return &Engine{
		store: store,
		now:   func() time.Time { return time.Now().UTC() },
	}
}

// WithVector attaches an optional Embedder and VectorStore to enable 3-way hybrid retrieval.
func (e *Engine) WithVector(emb embedder.Embedder, vs vector.Store) *Engine {
	e.embedder = emb
	e.vectors = vs
	return e
}

// WithReranker attaches an optional cross-encoder/HTTP reranker for top-K rescoring.
func (e *Engine) WithReranker(r Reranker) *Engine {
	e.reranker = r
	return e
}

// Recall executes hybrid retrieval (FTS5 BM25 + Entity-seeded Graph PPR -> RRF -> Ebbinghaus Decay).
func (e *Engine) Recall(ctx context.Context, q domain.RecallQuery) ([]domain.RecallResult, error) {
	q.Scope = q.Scope.Normalize()
	if q.Limit <= 0 {
		q.Limit = 10
	}
	if q.Limit > 200 {
		q.Limit = 200
	}
	candidateLimit := q.Limit * 6
	if candidateLimit < 60 {
		candidateLimit = 60
	}

	// 1. Lexical signal (SQLite FTS5 BM25 — includes expired rows when q.AsOf != nil for time-travel recall)
	ftsExpr := SanitizeFTSQuery(q.Query)
	lexicalRank := make(map[string]int)
	lexicalBM25 := make(map[string]float64)
	if ftsExpr != "" {
		hits, err := e.store.SearchMemoriesFTS(ctx, q.Scope, q.Type, ftsExpr, q.AsOf != nil, candidateLimit)
		if err != nil {
			return nil, fmt.Errorf("lexical search: %w", err)
		}
		for _, h := range hits {
			lexicalRank[h.MemoryID] = h.Rank
			// SQLite FTS5 bm25() is negative (more negative = stronger match).
			if h.BM25 < 0 {
				lexicalBM25[h.MemoryID] = -h.BM25
			} else if h.BM25 > 0 {
				lexicalBM25[h.MemoryID] = h.BM25
			}
		}
	}

	// 2. Semantic Vector signal (optional — active when Embedder + VectorStore are configured)
	vectorScore := make(map[string]float64)
	vectorRank := make(map[string]int)
	if e.embedder != nil && e.vectors != nil && strings.TrimSpace(q.Query) != "" {
		qText := embedder.FormatQueryFor(e.embedder.Info(), q.Query)
		vecs, err := e.embedder.Embed(ctx, []string{qText})
		if err != nil {
			slog.Warn("vector recall embed failed, degrading to BM25+Graph", "err", err)
		} else if len(vecs) == 1 && len(vecs[0]) > 0 {
			vhits, err := e.vectors.Search(ctx, vecs[0], vector.Filter{Scope: q.Scope}, candidateLimit)
			if errors.Is(err, vector.ErrDimensionMismatch) {
				return nil, err
			}
			if err != nil {
				slog.Warn("vector recall search failed, degrading to BM25+Graph", "err", err)
			} else {
				for _, vh := range vhits {
					if vh.Score >= minVectorScore {
						vectorScore[vh.ID] = vh.Score
					}
				}
			}
		}
	}

	// 3. Graph signal (Entity seed match -> Personalized PageRank -> linked memories)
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

		for _, ed := range edges {
			if ed.SourceMemoryID == "" {
				continue
			}
			score := entityScores[ed.SourceEntityID] + entityScores[ed.TargetEntityID]
			if score > graphPPR[ed.SourceMemoryID] {
				graphPPR[ed.SourceMemoryID] = score
			}
		}
	}

	// 4. Load and filter all candidate memories BEFORE assigning vector/graph ranks so excluded memories
	//    never distort RRF ranks for valid hits.
	candidateIDs := make(map[string]struct{}, len(lexicalRank)+len(vectorScore)+len(graphPPR))
	for id := range lexicalRank {
		candidateIDs[id] = struct{}{}
	}
	for id := range vectorScore {
		candidateIDs[id] = struct{}{}
	}
	for id, s := range graphPPR {
		if s > 0 {
			candidateIDs[id] = struct{}{}
		}
	}

	eligible := make(map[string]domain.Memory, len(candidateIDs))
	for id := range candidateIDs {
		mem, err := e.store.GetMemory(ctx, id)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("load candidate %s: %w", id, err)
		}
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
		if q.Scope.Run != "" && mem.Scope.Run != q.Scope.Run {
			continue
		}
		if q.Type != "" && mem.Type != q.Type {
			continue
		}
		if !domain.MatchesCategory(mem.Categories, q.Category) {
			continue
		}
		if !domain.MatchesMetadata(mem.Metadata, q.Filters) {
			continue
		}
		if q.AsOf == nil {
			if mem.ExpiredAt != nil {
				continue
			}
			if mem.ExpiresAt != nil && !mem.ExpiresAt.After(e.now()) {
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
		eligible[id] = mem
	}

	// Assign vector ranks strictly among eligible memories.
	type scoreItem struct {
		id    string
		score float64
	}
	var rankedVec []scoreItem
	for id := range eligible {
		if s, ok := vectorScore[id]; ok && s > 0 {
			rankedVec = append(rankedVec, scoreItem{id: id, score: s})
		}
	}
	sort.Slice(rankedVec, func(i, j int) bool {
		if rankedVec[i].score != rankedVec[j].score {
			return rankedVec[i].score > rankedVec[j].score
		}
		return rankedVec[i].id < rankedVec[j].id
	})
	for i, item := range rankedVec {
		vectorRank[item.id] = i + 1
	}

	// Assign graph ranks strictly among eligible memories.
	var rankedGraph []scoreItem
	for id := range eligible {
		if s := graphPPR[id]; s > 0 {
			rankedGraph = append(rankedGraph, scoreItem{id: id, score: s})
		}
	}
	sort.Slice(rankedGraph, func(i, j int) bool {
		if rankedGraph[i].score != rankedGraph[j].score {
			return rankedGraph[i].score > rankedGraph[j].score
		}
		return rankedGraph[i].id < rankedGraph[j].id
	})
	for i, item := range rankedGraph {
		graphRank[item.id] = i + 1
	}

	// Compute max BM25 and max PPR among eligible candidates for Convex Score Fusion.
	var maxBM25, maxPPR float64
	hasVector := len(rankedVec) > 0
	for id := range eligible {
		if s := lexicalBM25[id]; s > maxBM25 {
			maxBM25 = s
		}
		if s := graphPPR[id]; s > maxPPR {
			maxPPR = s
		}
	}

	now := e.now()
	if q.AsOf != nil {
		now = *q.AsOf
	}

	var results []domain.RecallResult
	for id, mem := range eligible {
		lr := lexicalRank[id]
		vr := vectorRank[id]
		gr := graphRank[id]

		var normBM25, vecCos, normPPR float64
		if lr > 0 {
			if maxBM25 > 0 {
				normBM25 = lexicalBM25[id] / maxBM25
			} else {
				normBM25 = 1.0 / (1.0 + float64(lr-1)*0.1)
			}
		}
		if vr > 0 {
			vecCos = vectorScore[id]
			if vecCos < 0 {
				vecCos = 0
			}
			if vecCos > 1 {
				vecCos = 1
			}
		}
		if gr > 0 && maxPPR > 0 {
			normPPR = graphPPR[id] / maxPPR
		}

		// Convex Score Fusion (Bruch et al., ACM TOIS): preserves actual BM25 & cosine magnitudes
		// so a high-confidence semantic match isn't drowned out by low-rank dual hits.
		var fused float64
		if hasVector {
			fused = 0.35*normBM25 + 0.65*vecCos + 0.15*normPPR
		} else {
			// Tier 0 (no vector signal): RRF between BM25 and Graph PPR.
			if lr > 0 {
				fused += 1.0 / (rrfK + float64(lr))
			}
			if gr > 0 {
				fused += 1.0 / (rrfK + float64(gr))
			}
		}

		decay := EbbinghausDecay(mem.LastAccessedAt, now, mem.Stability)
		importanceFactor := 0.5 + 0.5*mem.Importance
		final := fused * decay * importanceFactor * mem.Confidence

		results = append(results, domain.RecallResult{
			Memory: mem,
			Score: domain.ScoreBreakdown{
				LexicalRank: lr,
				VectorRank:  vr,
				GraphRank:   gr,
				GraphPPR:    graphPPR[id],
				RRFScore:    fused,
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

	// Optional cross-encoder reranking of the top candidate pool (graceful fallback on error).
	if e.reranker != nil && len(results) > 1 && strings.TrimSpace(q.Query) != "" {
		rerankN := len(results)
		if rerankN > candidateLimit {
			rerankN = candidateLimit
		}
		docs := make([]string, rerankN)
		for i := 0; i < rerankN; i++ {
			docs[i] = results[i].Memory.Content
		}
		scores, err := e.reranker.Rerank(ctx, q.Query, docs)
		if err != nil {
			slog.Warn("reranker failed, falling back to RRF+Decay order", "err", err)
		} else if len(scores) == rerankN {
			for i := 0; i < rerankN; i++ {
				results[i].Score.RerankScore = scores[i]
				importanceFactor := 0.5 + 0.5*results[i].Memory.Importance
				results[i].Score.FinalScore = scores[i] * results[i].Score.DecayFactor * importanceFactor * results[i].Memory.Confidence
			}
			sort.Slice(results[:rerankN], func(i, j int) bool {
				if results[i].Score.RerankScore != results[j].Score.RerankScore {
					return results[i].Score.RerankScore > results[j].Score.RerankScore
				}
				return results[i].Score.FinalScore > results[j].Score.FinalScore
			})
		}
	}

	if q.MinScore > 0 {
		filtered := results[:0]
		for _, r := range results {
			if r.Score.FinalScore >= q.MinScore || (r.Score.RerankScore > 0 && r.Score.RerankScore >= q.MinScore) {
				filtered = append(filtered, r)
			}
		}
		results = filtered
	}

	if len(results) > q.Limit {
		results = results[:q.Limit]
	}

	// Reinforce returned memories only on live queries (never mutate decay during historical as_of time-travel).
	if q.Reinforce && q.AsOf == nil {
		for _, r := range results {
			_ = e.store.ReinforceMemory(ctx, r.Memory.ID)
		}
	}

	return results, nil
}
