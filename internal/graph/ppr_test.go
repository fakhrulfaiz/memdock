package graph_test

import (
	"math"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/graph"
)

func TestPPRMultiHopRanking(t *testing.T) {
	edges := []domain.Edge{
		{SourceEntityID: "A", TargetEntityID: "B", Weight: 1},
		{SourceEntityID: "B", TargetEntityID: "C", Weight: 1},
		{SourceEntityID: "D", TargetEntityID: "E", Weight: 1},
	}

	scores := graph.PersonalizedPageRank(edges, map[string]float64{"A": 1.0}, graph.DefaultPPROptions())

	// On undirected A-B-C with alpha=0.85, hub B and seed A both outrank 2-hop C, and C > 0.
	if !(scores["A"] > scores["C"] && scores["B"] > scores["C"] && scores["C"] > 0) {
		t.Fatalf("expected A, B > C > 0, got %+v", scores)
	}
	if scores["D"] != 0 || scores["E"] != 0 {
		t.Fatalf("expected disconnected nodes D, E to score 0, got D=%v E=%v", scores["D"], scores["E"])
	}

	// With stronger seed teleport (alpha=0.5), monotonic distance decay holds: A > B > C > 0.
	tight := graph.PersonalizedPageRank(edges, map[string]float64{"A": 1.0}, graph.PPROptions{Alpha: 0.5, MaxIter: 30, Tol: 1e-6})
	if !(tight["A"] > tight["B"] && tight["B"] > tight["C"] && tight["C"] > 0) {
		t.Fatalf("expected A > B > C > 0 for alpha=0.5, got %+v", tight)
	}
}

func TestPPRDegenerateGraphs(t *testing.T) {
	cases := []struct {
		name  string
		edges []domain.Edge
		seeds map[string]float64
	}{
		{
			name:  "empty_graph_with_seed",
			edges: nil,
			seeds: map[string]float64{"missing": 1.0},
		},
		{
			name:  "empty_seeds",
			edges: []domain.Edge{{SourceEntityID: "A", TargetEntityID: "B", Weight: 1}},
			seeds: map[string]float64{},
		},
		{
			name:  "self_loop",
			edges: []domain.Edge{{SourceEntityID: "A", TargetEntityID: "A", Weight: 1}},
			seeds: map[string]float64{"A": 1.0},
		},
		{
			name: "two_cycle",
			edges: []domain.Edge{
				{SourceEntityID: "A", TargetEntityID: "B", Weight: 1},
				{SourceEntityID: "B", TargetEntityID: "A", Weight: 1},
			},
			seeds: map[string]float64{"A": 1.0},
		},
		{
			name:  "dangling_and_missing_seed",
			edges: []domain.Edge{{SourceEntityID: "A", TargetEntityID: "B", Weight: 1}},
			seeds: map[string]float64{"A": 0.5, "ghost": 0.5},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scores := graph.PersonalizedPageRank(tc.edges, tc.seeds, graph.DefaultPPROptions())
			var sum float64
			for id, s := range scores {
				if math.IsNaN(s) || math.IsInf(s, 0) || s < 0 {
					t.Fatalf("invalid score for %s: %v", id, s)
				}
				sum += s
			}
			if sum > 1.0001 {
				t.Fatalf("scores sum %v exceeds 1.0", sum)
			}
		})
	}
}
