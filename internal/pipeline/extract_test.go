package pipeline_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/llm"
	"github.com/fakhrulfaiz/agent-memory/internal/pipeline"
	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
)

type stubLLM struct {
	reply string
}

func (s stubLLM) Info() llm.Info { return llm.Info{Provider: "stub", Model: "test"} }
func (s stubLLM) CompleteJSON(_ context.Context, _, _ string) (string, error) {
	return s.reply, nil
}

func TestExtractEpisodeSupersedesFactAndEdge(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "extract.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	scope := domain.Scope{Namespace: "default"}
	oldMem, _, _ := db.AddMemory(ctx, domain.Memory{Scope: scope, Content: "Alice lives in NYC"}, "")
	alice, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "default", Name: "Alice", Type: "person"})
	nyc, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "default", Name: "NYC", Type: "concept"})
	oldEdge, _ := db.AddEdge(ctx, domain.Edge{
		Namespace: "default", SourceEntityID: alice.ID, TargetEntityID: nyc.ID,
		Relation: "lives_in", SourceMemoryID: oldMem.ID,
	})

	ep, _, _ := db.AddMemory(ctx, domain.Memory{
		Scope: scope, Type: domain.MemoryEpisodic, Content: "User said: Alice just moved from NYC to Austin!",
	}, "")

	reply := fmt.Sprintf(`{
		"facts": [{"content": "Alice lives in Austin", "type": "semantic", "importance": 0.9, "supersedes_id": %q}],
		"edges": [{"source": "Alice", "source_type": "person", "relation": "lives_in", "target": "Austin", "target_type": "concept", "supersedes_edge_id": %q}]
	}`, oldMem.ID, oldEdge.ID)

	w := pipeline.NewWorker(db, nil, nil).WithLLM(stubLLM{reply: reply})
	res, err := w.ExtractEpisode(ctx, ep)
	if err != nil {
		t.Fatalf("ExtractEpisode: %v", err)
	}
	if res.FactsAdded != 1 || res.FactsSuperseded != 1 || res.EdgesAdded != 1 || res.EdgesExpired != 1 {
		t.Fatalf("unexpected ExtractResult: %+v", res)
	}

	gotOld, _ := db.GetMemory(ctx, oldMem.ID)
	if gotOld.ExpiredAt == nil {
		t.Fatalf("expected old NYC memory to be superseded")
	}

	_, activeEdges, _ := db.QueryGraph(ctx, "default", nil)
	if len(activeEdges) != 1 || activeEdges[0].Relation != "lives_in" || activeEdges[0].ID == oldEdge.ID {
		t.Fatalf("expected only new Austin edge active, got %+v", activeEdges)
	}
}

func TestReflectSynthesizesInsights(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "reflect.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	scope := domain.Scope{Namespace: "default"}
	_, _, _ = db.AddMemory(ctx, domain.Memory{Scope: scope, Content: "Always run CGO_ENABLED=0 go test ./..."}, "")
	_, _, _ = db.AddMemory(ctx, domain.Memory{Scope: scope, Content: "Fixed RFC3339Nano ordering bug with fixed-width UTC"}, "")

	w := pipeline.NewWorker(db, nil, nil).WithLLM(stubLLM{
		reply: `{"insights":[{"content":"Prefer pure-Go CGO-free tests and fixed-width UTC timestamps in SQLite","type":"procedural","importance":0.9}]}`,
	})
	insights, err := w.Reflect(ctx, scope, 20)
	if err != nil || len(insights) != 1 || insights[0].SourceType != "reflection" {
		t.Fatalf("expected 1 reflection insight, got %+v err=%v", insights, err)
	}
}
