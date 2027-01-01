package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/api"
	"github.com/fakhrulfaiz/agent-memory/internal/retrieval"
	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
)

func newTestServer(t *testing.T, opts api.Options) *httptest.Server {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	eng := retrieval.NewEngine(db)
	ts := httptest.NewServer(api.NewHandler(db, eng, opts))
	t.Cleanup(ts.Close)
	return ts
}

func TestAPILifecycle(t *testing.T) {
	ts := newTestServer(t, api.Options{})

	// 1. Add memory
	resp, err := http.Post(ts.URL+"/v1/memories", "application/json",
		strings.NewReader(`{"content":"Alice maintains the Billing service","type":"semantic","scope":{"namespace":"default"}}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/memories: status=%d err=%v", resp.StatusCode, err)
	}
	var addOut struct {
		Memory struct {
			ID string `json:"id"`
		} `json:"memory"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&addOut)
	resp.Body.Close()

	// 2. Recall with score breakdown
	resp, err = http.Post(ts.URL+"/v1/recall", "application/json",
		strings.NewReader(`{"query":"Alice","scope":{"namespace":"default"}}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/recall: status=%d err=%v", resp.StatusCode, err)
	}
	var recOut struct {
		Results []struct {
			Score struct {
				FinalScore float64 `json:"final_score"`
			} `json:"score"`
		} `json:"results"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&recOut)
	resp.Body.Close()
	if len(recOut.Results) != 1 || recOut.Results[0].Score.FinalScore <= 0 {
		t.Fatalf("expected 1 recall result with positive score, got %+v", recOut)
	}

	// 3. Set & Get working block
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/v1/blocks/user_profile?namespace=default",
		strings.NewReader(`{"content":"Prefers Go"}`))
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /v1/blocks: status=%d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// 4. Add graph link & query graph
	resp, err = http.Post(ts.URL+"/v1/graph/link", "application/json",
		bytes.NewBufferString(`{"namespace":"default","source":"Alice","relation":"maintains","target":"Billing","source_memory_id":"`+addOut.Memory.ID+`"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/graph/link: status=%d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// 5. Verify audit events
	resp, err = http.Get(ts.URL + "/v1/events")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/events: status=%d err=%v", resp.StatusCode, err)
	}
	var evOut struct {
		Events []any `json:"events"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&evOut)
	resp.Body.Close()
	if len(evOut.Events) == 0 {
		t.Fatalf("expected audit events, got 0")
	}
}

func TestAPIKeyMiddleware(t *testing.T) {
	ts := newTestServer(t, api.Options{APIKey: "secret-token"})

	// Healthz stays public.
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz: status=%d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Unauthenticated /v1/memories -> 401.
	resp, err = http.Get(ts.URL + "/v1/memories")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without key, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Authenticated -> 200.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/memories", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with key, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()
}

func TestMem0CompatShim(t *testing.T) {
	ts := newTestServer(t, api.Options{})

	resp, err := http.Post(ts.URL+"/v1/mem0/memories", "application/json",
		strings.NewReader(`{"messages":[{"role":"user","content":"I prefer Go for CLI tools"}],"user_id":"u1"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/mem0/memories: status=%d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	resp, err = http.Post(ts.URL+"/v1/mem0/memories/search", "application/json",
		strings.NewReader(`{"query":"CLI tools","user_id":"u1"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/mem0/memories/search: status=%d err=%v", resp.StatusCode, err)
	}
	var out struct {
		Results []struct {
			Memory string `json:"memory"`
		} `json:"results"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if len(out.Results) != 1 || !strings.Contains(out.Results[0].Memory, "Go") {
		t.Fatalf("expected Mem0 search hit, got %+v", out)
	}
}

func TestInspectorUIServed(t *testing.T) {
	ts := newTestServer(t, api.Options{})
	resp, err := http.Get(ts.URL + "/")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /: status=%d err=%v", resp.StatusCode, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	for _, want := range []string{"Memories", "Graph", "Debugger", "Audit"} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected UI HTML to contain %q", want)
		}
	}
}
