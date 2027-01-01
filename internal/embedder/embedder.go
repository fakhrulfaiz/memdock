// Package embedder defines the Embedder interface and pure-Go HTTP clients for OpenAI-compatible and Ollama models.
package embedder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Info identifies the embedding provider, model, vector dimension, and optional asymmetric prefixes.
type Info struct {
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	Dim         int    `json:"dim"`
	QueryPrefix string `json:"query_prefix,omitempty"`
	DocPrefix   string `json:"doc_prefix,omitempty"`
}

// Embedder converts text strings into dense float32 embedding vectors.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Info() Info
}

// FormatQueryFor applies an explicit QueryPrefix if configured, otherwise falls back to model-specific defaults.
func FormatQueryFor(info Info, text string) string {
	if info.QueryPrefix != "" {
		if strings.HasPrefix(text, info.QueryPrefix) {
			return text
		}
		return info.QueryPrefix + text
	}
	return FormatQuery(info.Model, text)
}

// FormatDocumentFor applies an explicit DocPrefix if configured, otherwise falls back to model-specific defaults.
func FormatDocumentFor(info Info, text string) string {
	if info.DocPrefix != "" {
		if strings.HasPrefix(text, info.DocPrefix) {
			return text
		}
		return info.DocPrefix + text
	}
	return FormatDocument(info.Model, text)
}

// FormatQuery prepends model-specific asymmetric query prefixes when required by the embedding model
// (e.g. nomic-embed-text, mxbai-embed, snowflake-arctic-embed, e5).
func FormatQuery(model, text string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(m, "nomic-embed"):
		if !strings.HasPrefix(text, "search_query:") {
			return "search_query: " + text
		}
	case strings.Contains(m, "mxbai-embed"), strings.Contains(m, "snowflake-arctic-embed"):
		const pfx = "Represent this sentence for searching relevant passages: "
		if !strings.HasPrefix(text, pfx) {
			return pfx + text
		}
	case strings.Contains(m, "e5-"):
		if !strings.HasPrefix(text, "query:") {
			return "query: " + text
		}
	}
	return text
}

// FormatDocument prepends model-specific asymmetric document prefixes when required by the embedding model.
func FormatDocument(model, text string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(m, "nomic-embed"):
		if !strings.HasPrefix(text, "search_document:") {
			return "search_document: " + text
		}
	case strings.Contains(m, "e5-"):
		if !strings.HasPrefix(text, "passage:") {
			return "passage: " + text
		}
	}
	return text
}

// OpenAI implements Embedder against any OpenAI-compatible /v1/embeddings endpoint
// (OpenAI, OpenRouter, LiteLLM, vLLM, Gemini OpenAI-compat, etc.).
type OpenAI struct {
	baseURL     string
	apiKey      string
	model       string
	queryPrefix string
	docPrefix   string
	client      *http.Client

	mu  sync.RWMutex
	dim int
}

// WithPrefixes overrides the asymmetric query/document prefixes (e.g. for Voyage 4 Nano or Qwen3-Embedding).
func (o *OpenAI) WithPrefixes(queryPrefix, docPrefix string) *OpenAI {
	o.queryPrefix = queryPrefix
	o.docPrefix = docPrefix
	return o
}

// NewOpenAI creates an OpenAI-compatible HTTP embedder.
func NewOpenAI(baseURL, apiKey, model string, dim int) *OpenAI {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	if model == "" {
		model = "text-embedding-3-small"
	}
	return &OpenAI{
		baseURL: baseURL,
		apiKey:  apiKey,
		model:   model,
		dim:     dim,
		client:  &http.Client{Timeout: 30 * time.Second},
	}
}

func (o *OpenAI) Info() Info {
	o.mu.RLock()
	d := o.dim
	o.mu.RUnlock()
	return Info{Provider: "openai", Model: o.model, Dim: d, QueryPrefix: o.queryPrefix, DocPrefix: o.docPrefix}
}

func (o *OpenAI) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	payload := map[string]any{
		"model": o.model,
		"input": texts,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if o.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+o.apiKey)
	}

	resp, err := o.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openai embed request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("openai embed HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode openai embed response: %w", err)
	}
	if len(out.Data) != len(texts) {
		return nil, fmt.Errorf("openai embed returned %d vectors for %d texts", len(out.Data), len(texts))
	}

	vecs := make([][]float32, len(texts))
	for _, item := range out.Data {
		if item.Index < 0 || item.Index >= len(texts) {
			return nil, fmt.Errorf("invalid embedding index %d", item.Index)
		}
		vecs[item.Index] = item.Embedding
	}
	if len(vecs[0]) > 0 {
		o.mu.Lock()
		if o.dim == 0 {
			o.dim = len(vecs[0])
		}
		o.mu.Unlock()
	}
	return vecs, nil
}

// Ollama implements Embedder against a local Ollama server's /api/embed endpoint.
type Ollama struct {
	baseURL     string
	model       string
	queryPrefix string
	docPrefix   string
	client      *http.Client

	mu  sync.RWMutex
	dim int
}

// WithPrefixes overrides the asymmetric query/document prefixes.
func (o *Ollama) WithPrefixes(queryPrefix, docPrefix string) *Ollama {
	o.queryPrefix = queryPrefix
	o.docPrefix = docPrefix
	return o
}

// NewOllama creates an Ollama HTTP embedder (default http://127.0.0.1:11434, model nomic-embed-text).
func NewOllama(baseURL, model string, dim int) *Ollama {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:11434"
	}
	if model == "" {
		model = "nomic-embed-text"
	}
	return &Ollama{
		baseURL: baseURL,
		model:   model,
		dim:     dim,
		client:  &http.Client{Timeout: 60 * time.Second},
	}
}

func (o *Ollama) Info() Info {
	o.mu.RLock()
	d := o.dim
	o.mu.RUnlock()
	return Info{Provider: "ollama", Model: o.model, Dim: d, QueryPrefix: o.queryPrefix, DocPrefix: o.docPrefix}
}

func (o *Ollama) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(map[string]any{
		"model": o.model,
		"input": texts,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/api/embed", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := o.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ollama embed request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("ollama embed HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode ollama embed response: %w", err)
	}
	if len(out.Embeddings) != len(texts) {
		return nil, fmt.Errorf("ollama embed returned %d vectors for %d texts", len(out.Embeddings), len(texts))
	}
	if len(out.Embeddings[0]) > 0 {
		o.mu.Lock()
		if o.dim == 0 {
			o.dim = len(out.Embeddings[0])
		}
		o.mu.Unlock()
	}
	return out.Embeddings, nil
}
