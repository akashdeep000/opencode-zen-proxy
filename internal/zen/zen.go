// Package zen implements the opencode Zen free-model registry: free-model
// filtering, models.dev metadata merge, verified context limits, and the
// opencode CLI header mimicry.
package zen

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	metadataTTL = 24 * time.Hour
	modelsTTL   = 5 * time.Minute
	maxSessions = 10_000
)

// VerifiedLimits holds context windows verified live on 2026-08-16 via
// direct upstream probes: 900K-token prompts returned 200 OK and 1,060,084
// tokens were rejected with "context length (1048576 tokens)". The models.dev
// "200K" free-tier cap is metadata only and not enforced server-side.
var VerifiedLimits = map[string]struct{ Context, Input int64 }{
	"deepseek-v4-flash-free": {1_048_576, 1_048_576},
	"big-pickle":             {1_048_576, 1_048_576},
}

type Registry struct {
	zenURL       string
	version      string
	client       *http.Client
	ModelsDevURL string // override for tests; "" uses the default

	mu       sync.Mutex
	models   []map[string]any
	modelsAt time.Time
	meta     map[string]map[string]any
	metaAt   time.Time
	sessions map[string]string
}

func New(zenURL, version string, client *http.Client) *Registry {
	return &Registry{
		zenURL:   strings.TrimRight(zenURL, "/"),
		version:  version,
		client:   client,
		sessions: make(map[string]string),
	}
}

func IsFreeModel(id string) bool {
	return strings.HasSuffix(id, "-free") || id == "big-pickle"
}

// ResolveModel strips the opencode/ prefix and any :effort variant, then
// applies the ALIAS_MODELS map.
func ResolveModel(raw string, aliases map[string]string) string {
	bare := strings.Split(strings.TrimPrefix(raw, "opencode/"), ":")[0]
	if bare == "" {
		return raw
	}
	if aliases == nil {
		return bare
	}
	if alias, ok := aliases[bare]; ok {
		return alias
	}
	return bare
}

// Session returns the stable session id pinned to a client IP, creating one
// on first sight. Same key used for x-opencode-session and sticky egress.
func (r *Registry) Session(clientIP string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[clientIP]
	if !ok {
		s = NewUUID()
		if len(r.sessions) >= maxSessions {
			clear(r.sessions)
		}
		r.sessions[clientIP] = s
	}
	return s
}

func (r *Registry) SessionCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions)
}

// MimicHeaders builds the upstream request headers the opencode CLI sends:
// stable x-opencode-session per client IP, fresh x-opencode-request per call.
func (r *Registry) MimicHeaders(clientIP string, orig http.Header) http.Header {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	h.Set("User-Agent", "opencode/"+r.version)
	h.Set("x-opencode-client", firstNonEmpty(orig.Get("x-opencode-client"), "opencode-zen-proxy"))
	h.Set("x-opencode-request", NewUUID())
	h.Set("x-opencode-session", r.Session(clientIP))
	if p := orig.Get("x-opencode-project"); p != "" {
		h.Set("x-opencode-project", p)
	}
	return h
}

// ListFreeModels returns the free model entries (merged with models.dev
// metadata and verified limits), cached for modelsTTL.
func (r *Registry) ListFreeModels(ctx context.Context) ([]map[string]any, error) {
	r.mu.Lock()
	if r.models != nil && time.Since(r.modelsAt) < modelsTTL {
		list := r.models
		r.mu.Unlock()
		return list, nil
	}
	r.mu.Unlock()

	entries, err := r.fetchFreeModels(ctx)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.models = entries
	r.modelsAt = time.Now()
	r.mu.Unlock()
	return entries, nil
}

func (r *Registry) AllowModel(ctx context.Context, id string) (bool, error) {
	list, err := r.ListFreeModels(ctx)
	if err != nil {
		return IsFreeModel(id), nil
	}
	for _, m := range list {
		if m["id"] == id {
			return true, nil
		}
	}
	return false, nil
}

func (r *Registry) fetchFreeModels(ctx context.Context) ([]map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.zenURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "opencode/"+r.version)

	res, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream models: %s", res.Status)
	}

	var body struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("upstream models: decode: %w", err)
	}

	meta, _ := r.metadata(ctx)
	list := make([]map[string]any, 0, len(body.Data))
	for _, m := range body.Data {
		id, _ := m["id"].(string)
		if !IsFreeModel(id) {
			continue
		}
		merged := mergeMetadata(m, meta[id])
		applyVerifiedLimits(merged)
		list = append(list, merged)
	}
	return list, nil
}

// metadata flattens models.dev/api.json into id -> entry, cached 24h.
// Best-effort: failures return an empty map (mirrors the TS fallback).
func (r *Registry) metadata(ctx context.Context) (map[string]map[string]any, error) {
	r.mu.Lock()
	if r.meta != nil && time.Since(r.metaAt) < metadataTTL {
		m := r.meta
		r.mu.Unlock()
		return m, nil
	}
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	metaURL := r.ModelsDevURL
	if metaURL == "" {
		metaURL = "https://models.dev/api.json"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models.dev: %s", res.Status)
	}

	var raw map[string]struct {
		Models map[string]map[string]any `json:"models"`
	}
	if err := json.NewDecoder(res.Body).Decode(&raw); err != nil {
		return nil, err
	}
	flat := make(map[string]map[string]any)
	for _, provider := range raw {
		for id, meta := range provider.Models {
			flat[id] = meta
		}
	}
	r.mu.Lock()
	r.meta = flat
	r.metaAt = time.Now()
	r.mu.Unlock()
	return flat, nil
}

func mergeMetadata(m map[string]any, meta map[string]any) map[string]any {
	if len(meta) == 0 {
		return m
	}
	out := make(map[string]any, len(m)+len(meta))
	for k, v := range m {
		out[k] = v
	}
	for k, v := range meta {
		if k == "limit" {
			src, ok := v.(map[string]any)
			if !ok {
				continue
			}
			lm, _ := out["limit"].(map[string]any)
			if lm == nil {
				lm = map[string]any{}
				out["limit"] = lm
			}
			for lk, lv := range src {
				if _, exists := lm[lk]; !exists {
					lm[lk] = lv
				}
			}
			continue
		}
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	return out
}

func applyVerifiedLimits(m map[string]any) {
	id, _ := m["id"].(string)
	vm, ok := VerifiedLimits[id]
	if !ok {
		return
	}
	limit, _ := m["limit"].(map[string]any)
	if limit == nil {
		limit = map[string]any{}
		m["limit"] = limit
	}
	limit["context"] = vm.Context
	limit["input"] = vm.Input
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// NewUUID returns a random RFC 4122 v4 UUID.
func NewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
