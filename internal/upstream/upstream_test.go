package upstream

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestDirectClient(t *testing.T) {
	c, err := New("", false)
	if err != nil {
		t.Fatal(err)
	}
	if c.HasProxy() {
		t.Error("HasProxy should be false")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	res, err := c.Do(mustReq(t, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
}

func TestProxyAuthAndStickySession(t *testing.T) {
	var mu sync.Mutex
	var auths []string
	var ports []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Proxy-Authorization"))
		ports = append(ports, r.RemoteAddr)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()

	proxyURL := "http://akash:1314@" + strings.TrimPrefix(proxy.URL, "http://")

	// Rotating mode: plain credentials each time.
	c, err := New(proxyURL, false)
	if err != nil {
		t.Fatal(err)
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	for range 3 {
		res, err := c.Do(mustReq(t, target.URL))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("akash:1314"))
	mu.Lock()
	for i, a := range auths {
		if a != wantAuth {
			t.Errorf("auth[%d] = %q, want %q", i, a, wantAuth)
		}
	}
	distinct := map[string]bool{}
	for _, p := range ports {
		distinct[p] = true
	}
	if len(distinct) != 3 {
		t.Errorf("expected a fresh connection per request (rotation), got %d distinct connections", len(distinct))
	}
	mu.Unlock()

	// Sticky mode: username becomes akash-session-<id>.
	c2, err := New(proxyURL, true)
	if err != nil {
		t.Fatal(err)
	}
	req := mustReq(t, target.URL)
	req = req.WithContext(WithSession(req.Context(), "abc123"))
	res, err := c2.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	mu.Lock()
	stickyAuth := auths[len(auths)-1]
	mu.Unlock()
	wantSticky := "Basic " + base64.StdEncoding.EncodeToString([]byte("akash-session-abc123:1314"))
	if stickyAuth != wantSticky {
		t.Errorf("sticky auth = %q, want %q", stickyAuth, wantSticky)
	}
}

func TestProxyWithoutAuthRejected(t *testing.T) {
	if _, err := New("http://localhost:3128", false); err == nil {
		t.Error("proxy URL without user:pass should fail")
	}
}

func TestSecondsUntilUtcMidnight(t *testing.T) {
	v := SecondsUntilUtcMidnight()
	if v < 1 || v > 86400 {
		t.Errorf("seconds until midnight out of range: %d", v)
	}
}

func mustReq(t *testing.T, url string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
