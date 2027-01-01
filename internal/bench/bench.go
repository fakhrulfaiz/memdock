// Package bench implements a LoCoMo / LongMemEval-inspired evaluation harness for memdock.
package bench

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
)

// CaseResult records the outcome of one evaluation query.
type CaseResult struct {
	Category string        `json:"category"`
	Query    string        `json:"query"`
	Passed   bool          `json:"passed"`
	Rank     int           `json:"rank,omitempty"` // 1-based rank of expected hit (0 if missed or abstention)
	Latency  time.Duration `json:"latency_ns"`
}

// Report summarizes an entire benchmark run.
type Report struct {
	Format     string        `json:"format,omitempty"`
	Total      int           `json:"total"`
	Passed     int           `json:"passed"`
	RecallAt1  float64       `json:"recall_at_1"`
	RecallAt5  float64       `json:"recall_at_5"`
	MRR        float64       `json:"mrr"`
	Abstention float64       `json:"abstention_accuracy"`
	P50Latency time.Duration `json:"p50_latency_ns"`
	P95Latency time.Duration `json:"p95_latency_ns"`
	Cases      []CaseResult  `json:"cases"`
}

// Run executes the built-in multi-session evaluation suite in a temporary SQLite DB.
func Run(ctx context.Context, tempDir string) (Report, error) {
	db, err := sqlite.Open(filepath.Join(tempDir, "bench.db"))
	if err != nil {
		return Report{}, err
	}
	defer db.Close()

	eng := retrieval.NewEngine(db)
	work := domain.Scope{Namespace: "work"}
	personal := domain.Scope{Namespace: "personal"}

	t0 := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	tMar := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	tJun := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	// Seed multi-session facts, contradictions, graph chains, and cross-namespace distractors.
	mNYC, _, _ := db.AddMemory(ctx, domain.Memory{Scope: work, Content: "Alice lives in New York City", ValidFrom: t0}, "")
	mAustin, _, _ := db.AddMemory(ctx, domain.Memory{Scope: work, Content: "Alice moved to Austin Texas", ValidFrom: tJun}, mNYC.ID)
	mPayments, _, _ := db.AddMemory(ctx, domain.Memory{Scope: work, Content: "Alice maintains the Payments service"}, "")
	mPG, _, _ := db.AddMemory(ctx, domain.Memory{Scope: work, Content: "Payments service uses Postgres 17 with read replicas"}, "")
	mDeploy, _, _ := db.AddMemory(ctx, domain.Memory{Scope: work, Content: "Deploy memdock with CGO_ENABLED=0 for static Linux binaries", Type: domain.MemoryProcedural}, "")
	_, _, _ = db.AddMemory(ctx, domain.Memory{Scope: personal, Content: "Personal secret recipe uses saffron and cardamom"}, "")

	alice, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "work", Name: "Alice", Type: "person"})
	nyc, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "work", Name: "NYC", Type: "concept"})
	austin, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "work", Name: "Austin", Type: "concept"})
	payments, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "work", Name: "Payments", Type: "project"})
	pg, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "work", Name: "Postgres", Type: "tool"})

	eNYC, _ := db.AddEdge(ctx, domain.Edge{Namespace: "work", SourceEntityID: alice.ID, TargetEntityID: nyc.ID, Relation: "lives_in", SourceMemoryID: mNYC.ID, ValidFrom: t0})
	_ = db.ExpireEdge(ctx, eNYC.ID, tJun)
	_, _ = db.AddEdge(ctx, domain.Edge{Namespace: "work", SourceEntityID: alice.ID, TargetEntityID: austin.ID, Relation: "lives_in", SourceMemoryID: mAustin.ID, ValidFrom: tJun})
	_, _ = db.AddEdge(ctx, domain.Edge{Namespace: "work", SourceEntityID: alice.ID, TargetEntityID: payments.ID, Relation: "maintains", SourceMemoryID: mPayments.ID})
	_, _ = db.AddEdge(ctx, domain.Edge{Namespace: "work", SourceEntityID: payments.ID, TargetEntityID: pg.ID, Relation: "uses", SourceMemoryID: mPG.ID})

	type evalCase struct {
		category     string
		query        domain.RecallQuery
		wantSubstr   string // empty => expect abstention (0 results)
		forbidSubstr string
	}

	cases := []evalCase{
		{
			category:   "single_hop",
			query:      domain.RecallQuery{Query: "CGO_ENABLED static binaries", Scope: work, Limit: 5},
			wantSubstr: "CGO_ENABLED=0",
		},
		{
			category:   "multi_hop_ppr",
			query:      domain.RecallQuery{Query: "Alice", Scope: work, Limit: 5},
			wantSubstr: "Postgres 17",
		},
		{
			category:     "contradiction_current",
			query:        domain.RecallQuery{Query: "Alice Austin New York", Scope: work, Limit: 5},
			wantSubstr:   "Austin",
			forbidSubstr: "New York",
		},
		{
			category:   "temporal_as_of",
			query:      domain.RecallQuery{Query: "Alice New York", Scope: work, AsOf: &tMar, Limit: 5},
			wantSubstr: "New York City",
		},
		{
			category:   "namespace_isolation",
			query:      domain.RecallQuery{Query: "saffron cardamom", Scope: work, Limit: 5},
			wantSubstr: "", // must NOT leak personal into work
		},
		{
			category:   "abstention",
			query:      domain.RecallQuery{Query: "quantum teleportation banana", Scope: work, Limit: 5},
			wantSubstr: "",
		},
	}

	var (
		rep          = Report{Format: "builtin"}
		latencies    []time.Duration
		recallCases  int
		recallAt1    int
		recallHits   int
		mrrSum       float64
		abstainCases int
		abstainHits  int
	)
	_ = mDeploy

	for _, tc := range cases {
		start := time.Now()
		res, err := eng.Recall(ctx, tc.query)
		dur := time.Since(start)
		if err != nil {
			return Report{}, fmt.Errorf("case %s: %w", tc.category, err)
		}
		latencies = append(latencies, dur)

		cr := CaseResult{Category: tc.category, Query: tc.query.Query, Latency: dur}
		if tc.wantSubstr == "" {
			abstainCases++
			cr.Passed = len(res) == 0
			if cr.Passed {
				abstainHits++
			}
		} else {
			recallCases++
			forbiddenHit := false
			for i, r := range res {
				if tc.forbidSubstr != "" && strings.Contains(r.Memory.Content, tc.forbidSubstr) {
					forbiddenHit = true
				}
				if cr.Rank == 0 && strings.Contains(r.Memory.Content, tc.wantSubstr) {
					cr.Rank = i + 1
				}
			}
			cr.Passed = cr.Rank > 0 && cr.Rank <= 5 && !forbiddenHit
			if cr.Passed {
				recallHits++
				if cr.Rank == 1 {
					recallAt1++
				}
				mrrSum += 1.0 / float64(cr.Rank)
			}
		}
		rep.Total++
		if cr.Passed {
			rep.Passed++
		}
		rep.Cases = append(rep.Cases, cr)
	}

	if recallCases > 0 {
		rep.RecallAt1 = float64(recallAt1) / float64(recallCases)
		rep.RecallAt5 = float64(recallHits) / float64(recallCases)
		rep.MRR = mrrSum / float64(recallCases)
	}
	if abstainCases > 0 {
		rep.Abstention = float64(abstainHits) / float64(abstainCases)
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	if len(latencies) > 0 {
		rep.P50Latency = latencies[len(latencies)/2]
		p95Idx := int(float64(len(latencies))*0.95+0.9999) - 1
		if p95Idx < 0 {
			p95Idx = 0
		}
		if p95Idx >= len(latencies) {
			p95Idx = len(latencies) - 1
		}
		rep.P95Latency = latencies[p95Idx]
	}
	return rep, nil
}
