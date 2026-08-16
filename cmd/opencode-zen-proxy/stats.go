package main

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/akashdeep000/opencode-zen-proxy/internal/upstream"
	"github.com/akashdeep000/opencode-zen-proxy/internal/zen"
)

type Stats struct {
	started time.Time

	mu             sync.Mutex
	total          uint64
	upstreamCalls  uint64
	upstreamSecs   float64
	lastLatencyMs  float64
	byModel        map[string]uint64
	byStatus       map[string]uint64
	rateLimitModel map[string]uint64
}

func newStats() *Stats {
	return &Stats{
		started:        time.Now(),
		byModel:        map[string]uint64{},
		byStatus:       map[string]uint64{},
		rateLimitModel: map[string]uint64{},
	}
}

func (s *Stats) record(r *http.Request, errKind string, status int, dur time.Duration, model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total++
	if model != "" {
		s.byModel[model]++
	}
	key := errKind
	if key == "" {
		key = http.StatusText(status)
	}
	s.byStatus[key]++
	if dur > 0 {
		s.upstreamCalls++
		s.upstreamSecs += dur.Seconds()
		s.lastLatencyMs = dur.Seconds() * 1000
	}
}

func (s *Stats) rateLimited(model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if model != "" {
		s.rateLimitModel[model]++
	}
}

func (s *Stats) upstreamLatency(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upstreamCalls++
	s.upstreamSecs += d.Seconds()
	s.lastLatencyMs = d.Seconds() * 1000
}

func statusHandler(s *Stats, reg *zen.Registry, client *upstream.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		avg := float64(0)
		if s.upstreamCalls > 0 {
			avg = s.upstreamSecs / float64(s.upstreamCalls) * 1000
		}
		body := map[string]any{
			"service":          "opencode-zen-proxy",
			"version":          version,
			"uptime_secs":      int64(time.Since(s.started).Seconds()),
			"sessions":         reg.SessionCount(),
			"rotation":         rotationMode(client),
			"requests_total":   s.total,
			"upstream_calls":   s.upstreamCalls,
			"by_model":         s.byModel,
			"by_status":        s.byStatus,
			"rate_limited":     s.rateLimitModel,
			"upstream_latency": map[string]float64{"avg_ms": avg, "last_ms": s.lastLatencyMs},
		}
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}
}
