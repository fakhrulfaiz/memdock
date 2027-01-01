// Package graph implements pure-Go graph algorithms over bi-temporal knowledge graph edges.
package graph

import (
	"math"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
)

// PPROptions configures damped Personalized PageRank.
type PPROptions struct {
	// Alpha is the damping / continuation probability (standard default: 0.85).
	Alpha float64
	// MaxIter caps power-iteration steps (default: 30).
	MaxIter int
	// Tol stops iteration early when L1 delta falls below Tol (default: 1e-6).
	Tol float64
}

// DefaultPPROptions returns balanced defaults for HippoRAG-style multi-hop retrieval.
func DefaultPPROptions() PPROptions {
	return PPROptions{
		Alpha:   0.85,
		MaxIter: 30,
		Tol:     1e-6,
	}
}

type neighbor struct {
	id     string
	weight float64
}

// PersonalizedPageRank computes stationary visit probabilities starting from seeds
// over an undirected weighted projection of edges.
//
// Design notes:
//   - Edges are traversed bidirectionally so entity associations flow in both directions.
//   - Dangling nodes (zero out-weight) redistribute their mass back to the seed vector.
//   - Seeds missing from the edge list still retain their teleport mass (no NaN/Inf).
func PersonalizedPageRank(edges []domain.Edge, seeds map[string]float64, opts PPROptions) map[string]float64 {
	if len(seeds) == 0 {
		return map[string]float64{}
	}
	if opts.Alpha <= 0 || opts.Alpha >= 1 {
		opts.Alpha = 0.85
	}
	if opts.MaxIter <= 0 {
		opts.MaxIter = 30
	}
	if opts.Tol <= 0 {
		opts.Tol = 1e-6
	}

	// Normalize positive seed weights into a probability distribution.
	seedNorm := make(map[string]float64, len(seeds))
	var seedSum float64
	for id, w := range seeds {
		if id == "" || w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			continue
		}
		seedNorm[id] = w
		seedSum += w
	}
	if seedSum == 0 {
		return map[string]float64{}
	}
	for id := range seedNorm {
		seedNorm[id] /= seedSum
	}

	// Build undirected adjacency list and total out-weight per node.
	adj := make(map[string][]neighbor)
	outWeight := make(map[string]float64)
	nodes := make(map[string]struct{}, len(seedNorm))

	for id := range seedNorm {
		nodes[id] = struct{}{}
	}
	for _, e := range edges {
		if e.SourceEntityID == "" || e.TargetEntityID == "" {
			continue
		}
		w := e.Weight
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			w = 1.0
		}
		nodes[e.SourceEntityID] = struct{}{}
		nodes[e.TargetEntityID] = struct{}{}

		adj[e.SourceEntityID] = append(adj[e.SourceEntityID], neighbor{id: e.TargetEntityID, weight: w})
		outWeight[e.SourceEntityID] += w

		if e.SourceEntityID != e.TargetEntityID {
			adj[e.TargetEntityID] = append(adj[e.TargetEntityID], neighbor{id: e.SourceEntityID, weight: w})
			outWeight[e.TargetEntityID] += w
		}
	}

	// Initialize rank vector to seed distribution.
	rank := make(map[string]float64, len(nodes))
	for id, p := range seedNorm {
		rank[id] = p
	}

	teleport := 1.0 - opts.Alpha
	for iter := 0; iter < opts.MaxIter; iter++ {
		next := make(map[string]float64, len(nodes))
		var danglingMass float64

		for id, r := range rank {
			if r == 0 {
				continue
			}
			ow := outWeight[id]
			if ow == 0 {
				danglingMass += r
				continue
			}
			share := opts.Alpha * r / ow
			for _, nb := range adj[id] {
				next[nb.id] += share * nb.weight
			}
		}

		// Add teleport + dangling redistribution back to seeds.
		for id, p := range seedNorm {
			next[id] += (teleport + opts.Alpha*danglingMass) * p
		}

		var delta float64
		for id := range nodes {
			delta += math.Abs(next[id] - rank[id])
		}
		rank = next
		if delta < opts.Tol {
			break
		}
	}

	// Strip exact-zero entries for compact output.
	out := make(map[string]float64, len(rank))
	for id, r := range rank {
		if r > 0 && !math.IsNaN(r) && !math.IsInf(r, 0) {
			out[id] = r
		}
	}
	return out
}
