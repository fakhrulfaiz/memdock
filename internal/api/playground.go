package api

import (
	"net/http"
	"strings"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/llm"
	"github.com/fakhrulfaiz/memdock/internal/playground"
)

func (s *server) handlePlaygroundChat(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Namespace string            `json:"namespace"`
		Messages  []llm.ChatMessage `json:"messages"`
		Provider  string            `json:"provider"` // "" (server default) | openai | ollama
		BaseURL   string            `json:"base_url"`
		Model      string `json:"model"`
		APIKey     string `json:"api_key"`
		AutoRecall bool   `json:"auto_recall"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.Messages) == 0 {
		writeError(w, http.StatusBadRequest, "messages are required")
		return
	}

	var client llm.ToolClient
	switch strings.ToLower(strings.TrimSpace(req.Provider)) {
	case "", "server":
		if tc, ok := s.opts.LLM.(llm.ToolClient); ok && tc != nil {
			client = tc
		} else {
			writeError(w, http.StatusBadRequest, "no server LLM configured; pick OpenAI-compatible or Ollama in the Playground bar")
			return
		}
	case "openai":
		client = llm.NewOpenAI(req.BaseURL, req.APIKey, req.Model)
	case "ollama":
		client = llm.NewOllama(req.BaseURL, req.Model)
	default:
		writeError(w, http.StatusBadRequest, "provider must be server, openai, or ollama")
		return
	}

	agent := playground.NewAgent(s.store, s.engine, s.opts.Worker, s.opts.Embedder)
	res, err := agent.Run(r.Context(), client, domain.Scope{Namespace: req.Namespace}, req.Messages, playground.RunOptions{
		AutoRecall: req.AutoRecall,
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
