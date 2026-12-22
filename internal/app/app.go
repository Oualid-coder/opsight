// Package app wires the configuration, the read-only backends and the
// runbook index together. Both binaries use it.
package app

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"opsight/internal/dockerro"
	"opsight/internal/guard"
	"opsight/internal/prom"
	"opsight/internal/rag"
	"opsight/internal/tools"
	"opsight/runbooks"
)

// Version is the version reported by the binaries.
const Version = "0.1.0"

// Config is read from the environment; every value has a local default.
type Config struct {
	PrometheusURL  string // OPSIGHT_PROMETHEUS_URL
	ComposeProject string // OPSIGHT_COMPOSE_PROJECT
	DockerSocket   string // OPSIGHT_DOCKER_SOCKET
	OllamaURL      string // OPSIGHT_OLLAMA_URL, empty disables embeddings
	EmbedModel     string // OPSIGHT_EMBED_MODEL
	IndexCache     string // OPSIGHT_INDEX_CACHE
	AuditLog       string // OPSIGHT_AUDIT_LOG, empty means standard error
}

// LoadConfig reads the configuration through getenv.
func LoadConfig(getenv func(string) string) (Config, error) {
	get := func(name, fallback string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return fallback
	}
	cache := ""
	if dir, err := os.UserCacheDir(); err == nil {
		cache = filepath.Join(dir, "opsight", "embeddings.json")
	}
	cfg := Config{
		PrometheusURL:  get("OPSIGHT_PROMETHEUS_URL", "http://127.0.0.1:8791"),
		ComposeProject: get("OPSIGHT_COMPOSE_PROJECT", "relay"),
		DockerSocket:   dockerro.SocketPath(getenv("OPSIGHT_DOCKER_SOCKET")),
		OllamaURL:      get("OPSIGHT_OLLAMA_URL", "http://127.0.0.1:8795"),
		EmbedModel:     get("OPSIGHT_EMBED_MODEL", "nomic-embed-text:v1.5"),
		IndexCache:     get("OPSIGHT_INDEX_CACHE", cache),
		AuditLog:       getenv("OPSIGHT_AUDIT_LOG"),
	}
	if getenv("OPSIGHT_OLLAMA_URL") == "off" {
		cfg.OllamaURL = ""
	}
	for name, raw := range map[string]string{"OPSIGHT_PROMETHEUS_URL": cfg.PrometheusURL, "OPSIGHT_OLLAMA_URL": cfg.OllamaURL} {
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return cfg, fmt.Errorf("%s must be an http(s) URL", name)
		}
	}
	return cfg, nil
}

// Index loads the embedded runbooks and attaches the embeddings when the
// model answers. Without it the index stays lexical; the reason is returned
// as a warning, not as an error.
func Index(ctx context.Context, cfg Config) (ix *rag.Index, warning string, err error) {
	chunks, err := rag.Load(runbooks.FS)
	if err != nil {
		return nil, "", err
	}
	ix = rag.NewIndex(chunks)
	if cfg.OllamaURL == "" {
		return ix, "embeddings disabled, lexical search only", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := ix.AttachEmbeddings(ctx, rag.NewOllama(cfg.OllamaURL, cfg.EmbedModel), cfg.IndexCache); err != nil {
		return ix, "embeddings unavailable (" + err.Error() + "), lexical search only", nil
	}
	return ix, "", nil
}

// Tools builds the tool handlers on the real backends.
func Tools(cfg Config, limits guard.Limits, ix *rag.Index) *tools.Tools {
	return &tools.Tools{
		Limits:     limits,
		Project:    cfg.ComposeProject,
		Metrics:    prom.New(cfg.PrometheusURL, limits.MaxPromBody),
		Containers: dockerro.New(cfg.DockerSocket, cfg.ComposeProject),
		Runbooks:   ix,
		Now:        time.Now,
	}
}

// AuditWriter opens the audit log: the configured file in append mode, or
// standard error.
func AuditWriter(cfg Config) (io.Writer, func(), error) {
	if cfg.AuditLog == "" {
		return os.Stderr, func() {}, nil
	}
	if err := os.MkdirAll(filepath.Dir(cfg.AuditLog), 0o750); err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(cfg.AuditLog, //nolint:gosec // path chosen by the operator
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	return f, func() { _ = f.Close() }, nil
}
