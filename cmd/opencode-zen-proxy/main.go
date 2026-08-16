// Command opencode-zen-proxy is a self-hosted OpenAI-compatible proxy for
// opencode's free Zen models. Upstream traffic can egress through a rotating
// IPv6 pool (v6pool) via UPSTREAM_PROXY so Zen's per-IP quotas never bind.
//
// Subcommands:
//
//	(server, default)  run the proxy
//	gen-config         regenerate opencode.json model limits from /v1/models
package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/akashdeep000/opencode-zen-proxy/internal/upstream"
	"github.com/akashdeep000/opencode-zen-proxy/internal/zen"
)

var version = "dev"

const (
	defaultZenURL  = "https://opencode.ai/zen/v1"
	defaultVersion = "1.18.11"
	defaultHost    = "127.0.0.1"
	defaultPort    = "8787"
	maxBodyBytes   = 128 << 20
)

var rateLimitMarkers = []string{"FreeUsageLimitError", "RateLimitError"}

type config struct {
	host, port  string
	zenURL, ver string
	token       string
	aliases     map[string]string
	corsAll     bool
	corsOrigins map[string]bool
	proxyURI    string
	sticky      bool
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "gen-config" {
		if err := runGenConfig(os.Args[2:]); err != nil {
			log.Fatalf("gen-config: %v", err)
		}
		return
	}

	cfg, err := envConfig()
	if err != nil {
		log.Fatal(err)
	}

	client, err := upstream.New(cfg.proxyURI, cfg.sticky)
	if err != nil {
		log.Fatal(err)
	}
	reg := zen.New(cfg.zenURL, cfg.ver, client.HTTPClient())
	stats := newStats()
	handler := buildHandler(cfg, reg, client, stats)

	addr := net.JoinHostPort(cfg.host, cfg.port)
	log.Printf("opencode-zen-proxy %s listening on http://%s (upstream %s, egress: %s)",
		version, addr, cfg.zenURL, rotationMode(client))
	if err := http.ListenAndServe(addr, handler); err != nil {
		log.Fatal(err)
	}
}

func buildHandler(cfg *config, reg *zen.Registry, client *upstream.Client, stats *Stats) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"service":  "opencode-zen-proxy",
			"version":  version,
			"usage":    "/v1/models, /v1/chat/completions, /status",
			"rotation": rotationMode(client),
		})
	})
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		list, err := reg.ListFreeModels(r.Context())
		if err != nil {
			stats.record(r, "error", http.StatusBadGateway, 0, "")
			writeJSON(w, http.StatusBadGateway, errBody(err.Error()))
			return
		}
		stats.record(r, "", http.StatusOK, 0, "")
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": list})
	})
	mux.HandleFunc("POST /v1/chat/completions", chatHandler(cfg, reg, client, stats))
	mux.HandleFunc("GET /status", statusHandler(stats, reg, client))

	handler := withLogging(withCORS(cfg, withAuth(cfg.token, mux)))
	return handler
}

func chatHandler(cfg *config, reg *zen.Registry, client *upstream.Client, stats *Stats) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
		if err != nil {
			stats.record(r, "bad request", http.StatusBadRequest, 0, "")
			writeJSON(w, http.StatusBadRequest, errBody("invalid request body"))
			return
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			stats.record(r, "bad request", http.StatusBadRequest, 0, "")
			writeJSON(w, http.StatusBadRequest, errBody("invalid JSON body"))
			return
		}
		model, _ := payload["model"].(string)
		if model == "" {
			stats.record(r, "bad request", http.StatusBadRequest, 0, "")
			writeJSON(w, http.StatusBadRequest, errBody("missing model"))
			return
		}

		resolved := zen.ResolveModel(model, cfg.aliases)
		if ok, _ := reg.AllowModel(r.Context(), resolved); !ok {
			stats.record(r, "bad request", http.StatusBadRequest, 0, resolved)
			writeJSON(w, http.StatusBadRequest, errBody("Model not found: "+model))
			return
		}
		payload["model"] = resolved
		upstreamBody, err := json.Marshal(payload)
		if err != nil {
			stats.record(r, "bad request", http.StatusBadRequest, 0, resolved)
			writeJSON(w, http.StatusBadRequest, errBody("invalid request body"))
			return
		}

		clientIP := remoteIP(r)
		headers := reg.MimicHeaders(clientIP, r.Header)
		u := cfg.zenURL + "/chat/completions"
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, u, strings.NewReader(string(upstreamBody)))
		if err != nil {
			stats.record(r, "upstream", http.StatusBadGateway, 0, resolved)
			writeJSON(w, http.StatusBadGateway, errBody(err.Error()))
			return
		}
		req.Header = headers
		if client.Sticky() {
			req = req.WithContext(upstream.WithSession(req.Context(), reg.Session(clientIP)))
		}

		start := time.Now()
		res, err := client.Do(req)
		if err != nil {
			stats.record(r, "upstream error", http.StatusBadGateway, 0, resolved)
			writeJSON(w, http.StatusBadGateway, errBody("upstream request failed: "+err.Error()))
			return
		}
		stats.upstreamLatency(time.Since(start))
		defer res.Body.Close()

		if res.StatusCode < 200 || res.StatusCode >= 300 {
			text, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
			status := res.StatusCode
			var retryAfter string
			if isRateLimit(string(text)) {
				status = http.StatusTooManyRequests
				retryAfter = res.Header.Get("retry-after")
				if retryAfter == "" {
					retryAfter = fmt.Sprintf("%d", upstream.SecondsUntilUtcMidnight())
				}
				stats.rateLimited(resolved)
			}
			stats.record(r, "upstream", status, 0, resolved)
			w.Header().Set("Content-Type", "application/json")
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(status)
			w.Write(text)
			return
		}

		stats.record(r, "", res.StatusCode, time.Since(start), resolved)
		w.Header().Set("Content-Type", firstNonEmpty(res.Header.Get("content-type"), "application/json"))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(res.StatusCode)
		copyStream(w, res.Body) // SSE passthrough: per-chunk flush, no 4KB buffering
	}
}

// copyStream relays src to dst, flushing after every read so SSE events
// (one token per event upstream) reach the client as they arrive instead of
// piling up in net/http's internal 4KB response buffer.
func copyStream(dst http.ResponseWriter, src io.Reader) error {
	flusher, _ := dst.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func withAuth(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" {
			got := r.Header.Get("Authorization")
			want := "Bearer " + token
			if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
				writeJSON(w, http.StatusUnauthorized, errBody("unauthorized"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func withCORS(cfg *config, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && (cfg.corsAll || cfg.corsOrigins[origin]) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s %s %s", remoteIP(r), r.Method, r.URL.Path, time.Since(start))
	})
}

func envConfig() (*config, error) {
	cfg := &config{
		host:     envOr("HOST", defaultHost),
		port:     envOr("PORT", defaultPort),
		zenURL:   envOr("OPENCODE_ZEN_URL", defaultZenURL),
		ver:      envOr("OPENCODE_VERSION", defaultVersion),
		token:    os.Getenv("PROXY_TOKEN"),
		aliases:  map[string]string{},
		proxyURI: os.Getenv("UPSTREAM_PROXY"),
		sticky:   envBool("PROXY_STICKY"),
	}
	if raw := os.Getenv("ALIAS_MODELS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.aliases); err != nil {
			return nil, fmt.Errorf("ALIAS_MODELS: %w", err)
		}
	}
	origins := os.Getenv("CORS_ORIGINS")
	if origins == "" || origins == "*" {
		cfg.corsAll = true
	} else {
		cfg.corsOrigins = map[string]bool{}
		for _, o := range strings.Split(origins, ",") {
			if o = strings.TrimSpace(o); o != "" {
				cfg.corsOrigins[o] = true
			}
		}
	}
	if cfg.sticky && cfg.proxyURI == "" {
		log.Print("PROXY_STICKY=1 ignored: set UPSTREAM_PROXY")
		cfg.sticky = false
	}
	return cfg, nil
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func rotationMode(c *upstream.Client) string {
	if !c.HasProxy() {
		return "direct"
	}
	if c.Sticky() {
		return "session-sticky"
	}
	return "per-request rotation"
}

func isRateLimit(text string) bool {
	for _, m := range rateLimitMarkers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

func errBody(msg string) map[string]any {
	return map[string]any{"error": map[string]any{"type": "invalid_request_error", "message": msg}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envBool(key string) bool {
	return os.Getenv(key) == "1" || strings.EqualFold(os.Getenv(key), "true")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

var errNotImplemented = errors.New("not implemented")
