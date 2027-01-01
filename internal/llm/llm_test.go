package llm_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/llm"
)

func TestOpenAICompleteJSON(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("missing bearer auth")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "```json\n{\"facts\":[]}\n```"}},
			},
		})
	}))
	defer ts.Close()

	c := llm.NewOpenAI(ts.URL, "sk-test", "gpt-4o-mini")
	got, err := c.CompleteJSON(context.Background(), "sys", "usr")
	if err != nil || got != `{"facts":[]}` {
		t.Fatalf("expected stripped JSON, got %q err=%v", got, err)
	}
}

func TestOllamaCompleteJSON(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": map[string]string{"content": `{"insights":["Use WAL"]}`},
		})
	}))
	defer ts.Close()

	c := llm.NewOllama(ts.URL, "llama3.2")
	got, err := c.CompleteJSON(context.Background(), "sys", "usr")
	if err != nil || got != `{"insights":["Use WAL"]}` {
		t.Fatalf("expected JSON, got %q err=%v", got, err)
	}
}
