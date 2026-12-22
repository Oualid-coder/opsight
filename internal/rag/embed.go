package rag

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Ollama embeds texts with a model served by a local Ollama instance.
type Ollama struct {
	BaseURL string // e.g. http://127.0.0.1:11434
	Model   string // pinned tag, e.g. nomic-embed-text:v1.5
	// Task prefixes expected by the model (nomic-embed-text needs them).
	DocPrefix, QueryPrefix string
	Client                 *http.Client
}

// NewOllama returns an embedder for nomic-embed-text style models.
func NewOllama(baseURL, model string) *Ollama {
	return &Ollama{
		BaseURL: baseURL, Model: model,
		DocPrefix: "search_document: ", QueryPrefix: "search_query: ",
		Client: &http.Client{Timeout: 60 * time.Second},
	}
}

// Name implements Embedder.
func (o *Ollama) Name() string { return o.Model }

// EmbedDocuments implements Embedder.
func (o *Ollama) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	return o.embed(ctx, o.DocPrefix, texts)
}

// EmbedQuery implements Embedder.
func (o *Ollama) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	vectors, err := o.embed(ctx, o.QueryPrefix, []string{text})
	if err != nil {
		return nil, err
	}
	return vectors[0], nil
}

func (o *Ollama) embed(ctx context.Context, prefix string, texts []string) ([][]float32, error) {
	input := make([]string, len(texts))
	for i, t := range texts {
		input[i] = prefix + t
	}
	body, err := json.Marshal(map[string]any{"model": o.Model, "input": input, "keep_alive": "1h"})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.BaseURL+"/api/embed", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := o.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embedding model unreachable: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embedding model answered HTTP %d", res.StatusCode)
	}
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if len(out.Embeddings) != len(texts) {
		return nil, fmt.Errorf("embedding model returned %d vectors for %d texts", len(out.Embeddings), len(texts))
	}
	return out.Embeddings, nil
}

// cacheFile is the on-disk form of the document vectors, keyed by the hash
// of the embedded text so an edited runbook is re-embedded and nothing else.
type cacheFile struct {
	Model   string               `json:"model"`
	Vectors map[string][]float32 `json:"vectors"`
}

// AttachEmbeddings gives the index its document vectors, reading them from
// the cache file when present and computing the missing ones with embedder.
// An empty cachePath disables the cache.
func (ix *Index) AttachEmbeddings(ctx context.Context, embedder Embedder, cachePath string) error {
	cache := cacheFile{Model: embedder.Name(), Vectors: map[string][]float32{}}
	if cachePath != "" {
		if data, err := os.ReadFile(cachePath); err == nil { //nolint:gosec // path chosen by the operator
			var onDisk cacheFile
			if json.Unmarshal(data, &onDisk) == nil && onDisk.Model == embedder.Name() && onDisk.Vectors != nil {
				cache = onDisk
			}
		}
	}
	keys := make([]string, len(ix.chunks))
	var missing []string
	var missingKeys []string
	for i, c := range ix.chunks {
		sum := sha256.Sum256([]byte(c.indexed()))
		keys[i] = hex.EncodeToString(sum[:])
		if _, ok := cache.Vectors[keys[i]]; !ok {
			missing = append(missing, c.indexed())
			missingKeys = append(missingKeys, keys[i])
		}
	}
	if len(missing) > 0 {
		vectors, err := embedder.EmbedDocuments(ctx, missing)
		if err != nil {
			return err
		}
		for i, v := range vectors {
			cache.Vectors[missingKeys[i]] = v
		}
		if cachePath != "" {
			// Keep only the vectors of the current chunks.
			current := cacheFile{Model: cache.Model, Vectors: map[string][]float32{}}
			for _, k := range keys {
				current.Vectors[k] = cache.Vectors[k]
			}
			if data, err := json.Marshal(current); err == nil {
				if err := os.MkdirAll(filepath.Dir(cachePath), 0o750); err == nil {
					_ = os.WriteFile(cachePath, data, 0o600)
				}
			}
		}
	}
	vectors := make([][]float32, len(keys))
	for i, k := range keys {
		vectors[i] = cache.Vectors[k]
	}
	ix.embedder, ix.vectors = embedder, vectors
	return nil
}
