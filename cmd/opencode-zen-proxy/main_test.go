package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akashdeep000/opencode-zen-proxy/internal/upstream"
	"github.com/akashdeep000/opencode-zen-proxy/internal/zen"
)

type countingWriter struct {
	writes  int
	flushes int
}

func (c *countingWriter) Header() http.Header { return http.Header{} }
func (c *countingWriter) Write(p []byte) (int, error) {
	c.writes++
	return len(p), nil
}
func (c *countingWriter) WriteHeader(int)   {}
func (c *countingWriter) Flush()            { c.flushes++ }
func (c *countingWriter) FlushError() error { c.Flush(); return nil }

func TestCopyStreamFlushesPerChunk(t *testing.T) {
	dst := &countingWriter{}
	src := io.MultiReader(
		strings.NewReader("data: token one\n\n"),
		strings.NewReader("data: token two\n\n"),
		strings.NewReader("data: token three\n\n"),
	)
	if err := copyStream(dst, src); err != nil {
		t.Fatalf("copyStream: %v", err)
	}
	if dst.flushes != 3 {
		t.Errorf("flushes = %d, want 3 (one per chunk: no 4KB buffering)", dst.flushes)
	}
	if dst.writes != 3 {
		t.Errorf("writes = %d, want 3", dst.writes)
	}
}

type fakeZen struct {
	server *httptest.Server
	calls  chan map[string]any
}

func newFakeZen(t *testing.T) *fakeZen {
	t.Helper()
	f := &fakeZen{calls: make(chan map[string]any, 16)}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data": []map[string]any{
					{"id": "deepseek-v4-flash-free", "family": "deepseek-flash"},
					{"id": "big-pickle"},
				},
			})
		case "/chat/completions":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			select {
			case f.calls <- payload:
			default:
			}
			if s, _ := payload["failwith"].(string); s != "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprintf(w, `{"error":{"message":"%s"}}`, s)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if stream, _ := payload["stream"].(bool); stream {
				fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\"}\n\ndata: [DONE]\n\n")
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "cmpl-x",
				"object":  "chat.completion",
				"model":   payload["model"],
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "hi"}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func testApp(t *testing.T, token string) (*fakeZen, http.Handler) {
	t.Helper()
	fz := newFakeZen(t)
	cfg := &config{
		host:        "127.0.0.1",
		port:        "0",
		zenURL:      fz.server.URL,
		ver:         "1.18.11",
		token:       token,
		aliases:     map[string]string{},
		corsAll:     true,
		corsOrigins: nil,
	}
	client, err := upstream.New("", false)
	if err != nil {
		t.Fatal(err)
	}
	reg := zen.New(cfg.zenURL, cfg.ver, client.HTTPClient())
	reg.ModelsDevURL = fz.server.URL // avoid real models.dev in tests
	return fz, buildHandler(cfg, reg, client, newStats())
}

func doJSON(t *testing.T, h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestModelsRouteVerifiedLimits(t *testing.T) {
	_, h := testApp(t, "")
	rec := doJSON(t, h, http.MethodGet, "/v1/models", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var body struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data) != 2 {
		t.Fatalf("got %d models", len(body.Data))
	}
	for _, m := range body.Data {
		limit, _ := m["limit"].(map[string]any)
		if limit["context"] != float64(1_048_576) {
			t.Errorf("%v: context %v, want 1048576", m["id"], limit["context"])
		}
	}
}

func TestChatPassthroughAndHeaders(t *testing.T) {
	fz, h := testApp(t, "")
	rec := doJSON(t, h, http.MethodPost, "/v1/chat/completions",
		`{"model":"deepseek-v4-flash-free","messages":[{"role":"user","content":"hi"}]}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"content":"hi"`) {
		t.Errorf("body not passed through: %s", rec.Body.String())
	}
	payload := <-fz.calls
	if payload["model"] != "deepseek-v4-flash-free" {
		t.Errorf("upstream model = %v", payload["model"])
	}
}

func TestChatStreaming(t *testing.T) {
	_, h := testApp(t, "")
	rec := doJSON(t, h, http.MethodPost, "/v1/chat/completions",
		`{"model":"big-pickle","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "chat.completion.chunk") {
		t.Errorf("SSE not streamed through")
	}
}

func TestAuth(t *testing.T) {
	_, h := testApp(t, "sekret")
	if rec := doJSON(t, h, http.MethodGet, "/v1/models", "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", rec.Code)
	}
	if rec := doJSON(t, h, http.MethodGet, "/v1/models", "", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token: %d", rec.Code)
	}
	if rec := doJSON(t, h, http.MethodGet, "/v1/models", "", "sekret"); rec.Code != http.StatusOK {
		t.Errorf("right token: %d", rec.Code)
	}
}

func TestBadRequests(t *testing.T) {
	_, h := testApp(t, "")
	cases := []struct {
		body string
		want int
	}{
		{`{"messages":[]}`, 400},                      // missing model
		{`{not json`, 400},                            // invalid JSON
		{`{"model":"gpt-5-paid","messages":[]}`, 400}, // paid model rejected
	}
	for _, c := range cases {
		rec := doJSON(t, h, http.MethodPost, "/v1/chat/completions", c.body, "")
		if rec.Code != c.want {
			t.Errorf("body %q: status %d, want %d (%s)", c.body, rec.Code, c.want, rec.Body.String())
		}
	}
}

func TestRateLimitRetryAfter(t *testing.T) {
	_, h := testApp(t, "")
	rec := doJSON(t, h, http.MethodPost, "/v1/chat/completions",
		`{"model":"big-pickle","failwith":"FreeUsageLimitError: out of tokens","messages":[{"role":"user","content":"hi"}]}`, "")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	if ra := rec.Header().Get("Retry-After"); ra == "" {
		t.Error("missing Retry-After header")
	}
}

func TestAliasResolution(t *testing.T) {
	fz, h := testApp(t, "")
	cfg := &config{
		zenURL:  fz.server.URL,
		ver:     "1.18.11",
		aliases: map[string]string{"gpt-5-free": "big-pickle"},
		corsAll: true,
	}
	client, _ := upstream.New("", false)
	reg := zen.New(cfg.zenURL, cfg.ver, client.HTTPClient())
	reg.ModelsDevURL = fz.server.URL
	h = buildHandler(cfg, reg, client, newStats())
	rec := doJSON(t, h, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-5-free","messages":[{"role":"user","content":"hi"}]}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	payload := <-fz.calls
	if payload["model"] != "big-pickle" {
		t.Errorf("alias not resolved: %v", payload["model"])
	}
}

func TestCORSPreflight(t *testing.T) {
	_, h := testApp(t, "")
	req := httptest.NewRequest(http.MethodOptions, "/v1/models", nil)
	req.Header.Set("Origin", "https://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight status %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://example.com" {
		t.Errorf("CORS origin = %q", got)
	}
}

func TestStatusRoute(t *testing.T) {
	_, h := testApp(t, "")
	doJSON(t, h, http.MethodGet, "/v1/models", "", "")
	rec := doJSON(t, h, http.MethodGet, "/status", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var s map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s["requests_total"] != float64(1) {
		t.Errorf("requests_total = %v", s["requests_total"])
	}
	if s["rotation"] != "direct" {
		t.Errorf("rotation = %v", s["rotation"])
	}
}
