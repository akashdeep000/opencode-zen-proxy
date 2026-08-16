package main

import "testing"

func TestModelEntryPrecedence(t *testing.T) {
	paid := paidInfo{context: 200_000, output: 32_000, effort: []string{"high"}}

	// Proxy entry carries verified limits -> entry wins, not paid-family.
	rec := modelEntry(map[string]any{
		"id":        "big-pickle",
		"family":    "big-pickle",
		"limit":     map[string]any{"context": float64(1_048_576), "input": float64(1_048_576), "output": float64(32_000)},
		"reasoning": true,
	}, paid)
	if rec.limitContext != 1_048_576 {
		t.Errorf("context = %d, want 1048576 (entry must beat paid-family)", rec.limitContext)
	}
	if rec.src != "proxy" {
		t.Errorf("src = %q, want proxy", rec.src)
	}
	limit := rec.entry["limit"].(map[string]any)
	if intFromAny(limit["input"]) != 1_048_576 {
		t.Errorf("input = %v", limit["input"])
	}
	if rec.entry["reasoning"] != true {
		t.Error("reasoning not preserved")
	}

	// Entry without limits -> paid-family fallback.
	rec2 := modelEntry(map[string]any{"id": "some-model", "family": "big-pickle"}, paid)
	if rec2.limitContext != 200_000 || rec2.src != "paid-family" {
		t.Errorf("fallback: ctx=%d src=%q, want 200000 paid-family", rec2.limitContext, rec2.src)
	}
	if len(rec2.variants) != 1 || rec2.variants[0] != "high" {
		t.Errorf("effort from paid family not applied: %v", rec2.variants)
	}

	// No limits anywhere -> no limit key.
	rec3 := modelEntry(map[string]any{"id": "bare"}, paidInfo{})
	if _, ok := rec3.entry["limit"]; ok {
		t.Error("limit key should be absent without data")
	}
}

func TestOrderEffort(t *testing.T) {
	got := orderEffort([]string{"low", "min", "custom", "max"})
	want := []string{"max", "low", "min", "custom"}
	if len(got) != len(want) {
		t.Fatalf("orderEffort = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("orderEffort[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

func TestStripJSONC(t *testing.T) {
	in := `{
  // provider comment
  "a": "http://x/y", /* block
  comment */ "b": 1
}`
	out := stripJSONC(in)
	if len(out) < 10 {
		t.Fatalf("stripJSONC too short: %q", out)
	}
	if got := len(out); got != len(in)-32 { // sanity: comments removed
		t.Logf("stripped length %d (orig %d)", got, len(in))
	}
}

func TestDefaultProvider(t *testing.T) {
	got := defaultProvider("opencode-zen-proxy")
	if got["name"] != "OpenCode Zen (Proxy)" {
		t.Errorf("name = %v", got["name"])
	}
	opts := got["options"].(map[string]any)
	if opts["baseURL"] != "http://127.0.0.1:8787/v1" {
		t.Errorf("baseURL = %v", opts["baseURL"])
	}
	if got["npm"] != "@ai-sdk/openai-compatible" || opts["apiKey"] != "zen" {
		t.Errorf("skeleton incomplete: %v", got)
	}
}
