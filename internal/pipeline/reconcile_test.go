package pipeline_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/llm"
	"github.com/fakhrulfaiz/memdock/internal/pipeline"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
)

type reconcileFakeLLM struct {
	lastSystem string
	reply      string
}

func (f *reconcileFakeLLM) CompleteJSON(_ context.Context, systemPrompt, _ string) (string, error) {
	f.lastSystem = systemPrompt
	return f.reply, nil
}

func (f *reconcileFakeLLM) ChatWithTools(_ context.Context, _ []llm.ChatMessage, _ []llm.ToolDef) (llm.ChatMessage, error) {
	return llm.ChatMessage{}, nil
}

func (f *reconcileFakeLLM) Info() llm.Info {
	return llm.Info{Provider: "fake", Model: "fake-reconcile"}
}

func TestExtractEpisodeReconciliationAndScopeGuard(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "memdock.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	scope := domain.Scope{Namespace: "work", User: "faiz"}
	mUpdate, _, _ := db.AddMemory(ctx, domain.Memory{Scope: scope, Content: "Faiz uses Python 3.11"}, "")
	mDelete, _, _ := db.AddMemory(ctx, domain.Memory{Scope: scope, Content: "Faiz has a gym membership"}, "")
	otherScopeMem, _, _ := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "other", User: "bob"},
		Content: "Bob's secret memory",
	}, "")

	fake := &reconcileFakeLLM{
		reply: fmt.Sprintf(`{
			"operations": [
				{"action": "ADD", "content": "Faiz prefers Go for CLI tools", "type": "semantic", "importance": 0.8, "categories": ["lang"]},
				{"action": "UPDATE", "target_id": %q, "content": "Faiz uses Python 3.13"},
				{"action": "DELETE", "target_id": %q},
				{"action": "DELETE", "target_id": %q}
			],
			"edges": []
		}`, mUpdate.ID, mDelete.ID, otherScopeMem.ID),
	}

	w := pipeline.NewWorker(db, nil, nil).WithLLM(fake)
	res, err := w.ExtractEpisodeWithOptions(ctx, domain.Memory{
		Scope:   scope,
		Content: "I upgraded to Python 3.13, cancelled my gym, and love Go for CLIs.",
	}, pipeline.ExtractOptions{
		CustomPrompt: "Always tag programming languages.",
		Metadata:     map[string]any{"source": "chat"},
		Categories:   []string{"profile"},
	})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if !strings.Contains(fake.lastSystem, "Always tag programming languages.") {
		t.Fatalf("custom prompt was not appended to system prompt")
	}
	if res.FactsAdded != 1 || res.FactsUpdated != 1 || res.FactsDeleted != 1 {
		t.Fatalf("unexpected counts: %+v", res)
	}

	gotUpd, _ := db.GetMemory(ctx, mUpdate.ID)
	if gotUpd.Content != "Faiz uses Python 3.13" {
		t.Fatalf("expected updated memory content, got %q", gotUpd.Content)
	}
	gotDel, _ := db.GetMemory(ctx, mDelete.ID)
	if gotDel.ExpiredAt == nil {
		t.Fatalf("expected mDelete to be soft-expired")
	}
	// Cross-scope memory MUST remain untouched!
	gotOther, _ := db.GetMemory(ctx, otherScopeMem.ID)
	if gotOther.ExpiredAt != nil {
		t.Fatalf("cross-scope prompt injection deleted another namespace's memory!")
	}
}
