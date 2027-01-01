package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/fakhrulfaiz/memdock/internal/api"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
)

func doJSON(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestFullMem0HTTPParityAndNativeUpdateHistory(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "memdock.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	h := api.NewHandler(db, retrieval.NewEngine(db), api.Options{})

	// 1. POST /v1/mem0/memories (raw infer=false) with user_id, run_id, metadata, categories
	rec := doJSON(t, h, http.MethodPost, "/v1/mem0/memories", map[string]any{
		"messages": []map[string]string{
			{"role": "user", "content": "I drink oat latte every morning"},
		},
		"user_id":    "faiz",
		"run_id":     "sess-1",
		"metadata":   map[string]any{"channel": "cli"},
		"categories": []string{"coffee"},
		"infer":      false,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("mem0 add status=%d body=%s", rec.Code, rec.Body.String())
	}
	var addOut struct {
		Results []struct {
			ID     string `json:"id"`
			Memory string `json:"memory"`
			Event  string `json:"event"`
		} `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &addOut)
	if len(addOut.Results) != 1 || addOut.Results[0].Event != "ADD" {
		t.Fatalf("unexpected add results: %+v", addOut)
	}
	memID := addOut.Results[0].ID

	// 2. PUT /v1/mem0/memories/{id}
	rec = doJSON(t, h, http.MethodPut, "/v1/mem0/memories/"+memID, map[string]any{
		"text": "I drink iced matcha latte every morning",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("mem0 update status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. GET /v1/mem0/memories/{id}/history
	rec = doJSON(t, h, http.MethodGet, "/v1/mem0/memories/"+memID+"/history", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("mem0 history status=%d body=%s", rec.Code, rec.Body.String())
	}
	var histOut struct {
		Results []map[string]any `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &histOut)
	if len(histOut.Results) < 2 || histOut.Results[0]["event"] != "UPDATE" {
		t.Fatalf("expected UPDATE in mem0 history, got %+v", histOut)
	}

	// 4. POST /v1/mem0/memories/search with filters & run_id
	rec = doJSON(t, h, http.MethodPost, "/v1/mem0/memories/search", map[string]any{
		"query":   "matcha latte",
		"user_id": "faiz",
		"run_id":  "sess-1",
		"filters": map[string]any{"channel": "cli"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("mem0 search status=%d body=%s", rec.Code, rec.Body.String())
	}
	var searchOut struct {
		Results []map[string]any `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &searchOut)
	if len(searchOut.Results) != 1 || searchOut.Results[0]["id"] != memID {
		t.Fatalf("expected updated memory in mem0 search, got %+v", searchOut)
	}

	// 5. Unscoped DELETE /v1/memories refused with 400
	rec = doJSON(t, h, http.MethodDelete, "/v1/memories", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unscoped delete_all, got %d", rec.Code)
	}

	// 6. Scoped DELETE /v1/mem0/memories?user_id=faiz&run_id=sess-1
	rec = doJSON(t, h, http.MethodDelete, "/v1/mem0/memories?user_id=faiz&run_id=sess-1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("mem0 delete_all status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/v1/mem0/memories?user_id=faiz&run_id=sess-1", nil)
	var listOut struct {
		Results []map[string]any `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listOut)
	if len(listOut.Results) != 0 {
		t.Fatalf("expected 0 memories after delete_all, got %+v", listOut)
	}
}
