package zen

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsFreeModel(t *testing.T) {
	cases := map[string]bool{
		"deepseek-v4-flash-free": true,
		"big-pickle":             true,
		"deepseek-v4-flash":      false,
		"mimo-v2.5-free":         true,
		"gpt-5":                  false,
	}
	for id, want := range cases {
		if got := IsFreeModel(id); got != want {
			t.Errorf("IsFreeModel(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestResolveModel(t *testing.T) {
	aliases := map[string]string{"gpt-5-free": "big-pickle"}
	cases := []struct {
		in, want string
	}{
		{"deepseek-v4-flash-free", "deepseek-v4-flash-free"},
		{"opencode/deepseek-v4-flash-free", "deepseek-v4-flash-free"},
		{"opencode/deepseek-v4-flash-free:max", "deepseek-v4-flash-free"},
		{"gpt-5-free", "big-pickle"},
	}
	for _, c := range cases {
		if got := ResolveModel(c.in, aliases); got != c.want {
			t.Errorf("ResolveModel(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSessionPinnedPerIP(t *testing.T) {
	r := New("http://zen", "1.18.11", http.DefaultClient)
	s1 := r.Session("10.0.0.1")
	s2 := r.Session("10.0.0.1")
	s3 := r.Session("10.0.0.2")
	if s1 == "" || s1 != s2 {
		t.Errorf("session not stable per IP: %q %q", s1, s2)
	}
	if s1 == s3 {
		t.Error("different IPs share a session")
	}
	if r.SessionCount() != 2 {
		t.Errorf("SessionCount = %d, want 2", r.SessionCount())
	}
}

func TestMimicHeaders(t *testing.T) {
	r := New("http://zen", "1.18.11", http.DefaultClient)
	orig := http.Header{}
	orig.Set("x-opencode-client", "opencode-tui")
	orig.Set("x-opencode-project", "myrepo")
	h1 := r.MimicHeaders("10.0.0.1", orig)
	h2 := r.MimicHeaders("10.0.0.1", orig)

	if got := h1.Get("User-Agent"); got != "opencode/1.18.11" {
		t.Errorf("User-Agent = %q", got)
	}
	if h1.Get("x-opencode-session") == "" || h1.Get("x-opencode-session") != h2.Get("x-opencode-session") {
		t.Error("session header should be stable per client IP")
	}
	if h1.Get("x-opencode-request") == h2.Get("x-opencode-request") {
		t.Error("request id must differ per request")
	}
	if h1.Get("x-opencode-client") != "opencode-tui" || h1.Get("x-opencode-project") != "myrepo" {
		t.Error("client/project headers not passed through")
	}
}

func TestListFreeModelsMergesAndOverrides(t *testing.T) {
	modelsDev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"opencode": map[string]any{
				"models": map[string]any{
					"deepseek-v4-flash-free": map[string]any{
						"limit":  map[string]any{"context": float64(200000), "output": float64(128000)},
						"family": "deepseek-flash",
					},
					"big-pickle": map[string]any{
						"limit": map[string]any{"context": float64(200000), "output": float64(32000)},
					},
				},
			},
		})
	}))
	defer modelsDev.Close()

	zen := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []map[string]any{
				{"id": "deepseek-v4-flash-free", "family": "deepseek-flash"},
				{"id": "big-pickle"},
				{"id": "deepseek-v4-flash"}, // paid: must be filtered
			},
		})
	}))
	defer zen.Close()

	r := New(zen.URL, "1.18.11", zen.Client())
	r.ModelsDevURL = modelsDev.URL
	list, err := r.ListFreeModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("got %d models, want 2", len(list))
	}
	for _, m := range list {
		id, _ := m["id"].(string)
		limit, _ := m["limit"].(map[string]any)
		if limit == nil {
			t.Fatalf("%s: missing limit", id)
		}
		if got := limit["context"]; got != int64(1_048_576) {
			t.Errorf("%s: limit.context = %v, want 1048576", id, got)
		}
		if got := limit["input"]; got != int64(1_048_576) {
			t.Errorf("%s: limit.input = %v, want 1048576", id, got)
		}
		if id == "deepseek-v4-flash-free" {
			if limit["output"] != float64(128000) {
				t.Errorf("output = %v, want metadata 128000 preserved", limit["output"])
			}
			if m["family"] != "deepseek-flash" {
				t.Errorf("family not preserved")
			}
		}
	}
}
