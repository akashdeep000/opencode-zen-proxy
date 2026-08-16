// gen-config regenerates the opencode.json model limits for the opencode-zen
// providers from the proxy's live /v1/models, merged with models.dev
// "paid-sibling" family limits. Port of the former
// scripts/update-opencode-config.mjs, so no Node runtime is needed.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	modelsDevURL    = "https://models.dev/api.json"
	effortDefault   = 32000
	effortOrderStr  = "max,high,medium,low,min"
	defaultModel    = "big-pickle"
	defaultSmall    = "deepseek-v4-flash-free"
	providerKeysDef = "opencode-zen-proxy"
)

func runGenConfig(args []string) error {
	flags := flag.NewFlagSet("gen-config", flag.ExitOnError)
	configPath := flags.String("config", envOr("OPENCODE_CONFIG_PATH", filepath.Join(homeDir(), ".config", "opencode", "opencode.json")), "path to opencode.json")
	cachePath := flags.String("cache", envOr("CACHE_PATH", ""), "models.dev cache file (default: alongside config)")
	modelsURL := flags.String("models-url", envOr("MODELS_URL", "http://127.0.0.1:8787/v1/models"), "proxy /v1/models URL")
	providers := flags.String("providers", envOr("PROVIDER_KEYS", providerKeysDef), "comma-separated provider keys to rewrite")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *cachePath == "" {
		*cachePath = filepath.Join(filepath.Dir(*configPath), "zen-models-cache.json")
	}

	client := &http.Client{Timeout: 15 * time.Second}

	catalog := map[string]any{}
	if cached := readJSONFile(*cachePath); cached != nil {
		if v, ok := cached["catalog"].(map[string]any); ok {
			catalog = v
		}
	}
	if live, err := fetchJSON(client, modelsDevURL); err == nil {
		catalog = live
		if err := writeJSONFile(*cachePath, map[string]any{"catalog": catalog, "at": time.Now().UnixMilli()}); err != nil {
			return fmt.Errorf("cache write: %w", err)
		}
	} else if len(catalog) == 0 {
		return fmt.Errorf("models.dev fetch failed and no cache: %w", err)
	}

	paid := paidByFamily(catalog)

	modelsRes, err := fetchJSON(client, *modelsURL)
	if err != nil {
		return fmt.Errorf("proxy /v1/models: %w", err)
	}
	data, ok := modelsRes["data"].([]any)
	if !ok || len(data) == 0 {
		return fmt.Errorf("proxy /v1/models: no data entries")
	}

	cfgRaw, err := os.ReadFile(*configPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", *configPath, err)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(stripJSONC(string(cfgRaw))), &cfg); err != nil {
		return fmt.Errorf("parse %s: %w", *configPath, err)
	}

	providersList := strings.Split(*providers, ",")
	cfgProviders, _ := cfg["provider"].(map[string]any)
	if cfgProviders == nil {
		cfgProviders = map[string]any{}
		cfg["provider"] = cfgProviders
	}
	entries := []modelRec{}
	for _, m := range data {
		entry, ok := m.(map[string]any)
		if !ok {
			continue
		}
		rec := modelEntry(entry, paid[familyOf(entry)])
		entries = append(entries, rec)
		for _, key := range providersList {
			key = strings.TrimSpace(key)
			p, _ := cfgProviders[key].(map[string]any)
			if p == nil {
				p = defaultProvider(key)
				cfgProviders[key] = p
			}
			models, _ := p["models"].(map[string]any)
			if models == nil {
				models = map[string]any{}
				p["models"] = models
			}
			models[idOf(entry)] = rec.entry
		}
	}

	if m, _ := cfg["model"].(string); m == "" || strings.HasPrefix(m, "opencode-zen-") {
		cfg["model"] = providerModel(entries, defaultModel)
	}
	if m, _ := cfg["small_model"].(string); m == "" || strings.HasPrefix(m, "opencode-zen-") {
		cfg["small_model"] = providerModel(entries, defaultSmall)
	}

	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if err := os.WriteFile(*configPath, out, 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s\n", *configPath)
	for _, rec := range entries {
		variants := "-"
		if len(rec.variants) > 0 {
			variants = strings.Join(rec.variants, "/")
		}
		src := rec.src
		if src == "" {
			src = "metadata"
		}
		fmt.Printf("%-26s ctx=%-8d out=%-8d src=%-18s variants=[%s]\n", rec.id, rec.limitContext, rec.limitOutput, src, variants)
	}
	fmt.Printf("model: %v\n", cfg["model"])
	fmt.Printf("small_model: %v\n", cfg["small_model"])
	return nil
}

type modelRec struct {
	id           string
	entry        map[string]any
	variants     []string
	src          string
	limitContext int64
	limitOutput  int64
}

func providerModel(entries []modelRec, def string) string {
	for _, e := range entries {
		if e.id == def {
			return "opencode-zen-proxy/" + def
		}
	}
	if len(entries) > 0 {
		return "opencode-zen-proxy/" + entries[0].id
	}
	return "opencode-zen-proxy/" + def
}

// defaultProvider returns the skeleton for a missing zen provider key so
// gen-config works on a config that has no provider entries yet.
func defaultProvider(key string) map[string]any {
	return map[string]any{
		"name": "OpenCode Zen (Proxy)",
		"npm":  "@ai-sdk/openai-compatible",
		"options": map[string]any{
			"apiKey":  "zen",
			"baseURL": "http://127.0.0.1:8787/v1",
		},
	}
}

// paidByFamily mirrors the mjs: from models.dev's opencode catalog, per
// family keep the max context (plus its output default and effort options).
func paidByFamily(catalog map[string]any) map[string]paidInfo {
	opencode, _ := catalog["opencode"].(map[string]any)
	models, _ := opencode["models"].(map[string]any)
	families := map[string]paidInfo{}
	for id, m := range models {
		if strings.Contains(id, "-free") || strings.Contains(id, "preview") || strings.Contains(id, "tiny") {
			continue
		}
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		family, _ := mm["family"].(string)
		if family == "" {
			continue
		}
		limit, _ := mm["limit"].(map[string]any)
		ctx := intFromAny(limit["context"])
		if ctx == 0 {
			continue
		}
		cur := families[family]
		if ctx > cur.context {
			cur.context = ctx
			cur.output = intFromAny(limit["output"])
			if cur.output == 0 {
				cur.output = effortDefault
			}
		}
		cur.effort = unionStr(cur.effort, effortValues(mm))
		families[family] = cur
	}
	return families
}

type paidInfo struct {
	context int64
	output  int64
	effort  []string
}

func modelEntry(m map[string]any, paid paidInfo) modelRec {
	id := idOf(m)
	entry := map[string]any{"name": firstNonEmpty(strOf(m["name"]), id)}
	limit, _ := m["limit"].(map[string]any)
	var ctx, out int64
	src := "proxy"
	if c := intFromAny(limit["context"]); c > 0 {
		// /v1/models carries the proxy-merged (verified) limits; they win over
		// the paid-sibling fallback so the 1M verified context is never
		// downgraded by models.dev's 200K free-tier advertisement.
		o := intFromAny(limit["output"])
		if o == 0 {
			o = effortDefault
		}
		entry["limit"] = map[string]any{
			"context": c,
			"input":   firstNonZero(intFromAny(limit["input"]), c),
			"output":  o,
		}
		ctx, out = c, o
	} else if paid.context > 0 {
		src = "paid-family"
		entry["limit"] = map[string]any{
			"context": paid.context,
			"input":   firstNonZero(intFromAny(limit["input"]), paid.context),
			"output":  paid.output,
		}
		ctx, out = paid.context, paid.output
	}
	for _, key := range []string{"reasoning", "tool_call", "attachment"} {
		if v, ok := m[key].(bool); ok {
			entry[key] = v
		}
	}
	effort := orderEffort(unionStr(effortValues(m), paid.effort))
	if len(effort) > 0 {
		entry["variants"] = map[string]any{}
		for _, v := range effort {
			entry["variants"].(map[string]any)[v] = map[string]any{"options": map[string]any{"reasoningEffort": v}}
		}
	}
	return modelRec{id: id, entry: entry, variants: effort, src: src, limitContext: ctx, limitOutput: out}
}

// effortValues extracts reasoning_options entries of type "effort".
func effortValues(m map[string]any) []string {
	raw, ok := m["reasoning_options"].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, o := range raw {
		om, ok := o.(map[string]any)
		if !ok || strOf(om["type"]) != "effort" {
			continue
		}
		if vals, ok := om["values"].([]any); ok {
			for _, v := range vals {
				if s, ok := v.(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

func orderEffort(values []string) []string {
	all := []string{}
	seen := map[string]bool{}
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			all = append(all, v)
		}
	}
	order := []string{"max", "high", "medium", "low", "min"}
	rest := []string{}
	ordered := []string{}
	seen2 := map[string]bool{}
	for _, o := range order {
		if seen[o] {
			ordered = append(ordered, o)
			seen2[o] = true
		}
	}
	for _, v := range all {
		if !seen2[v] {
			rest = append(rest, v)
		}
	}
	return append(ordered, rest...)
}

func unionStr(a, b []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range append(append([]string{}, a...), b...) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func familyOf(m map[string]any) string { return strOf(m["family"]) }
func idOf(m map[string]any) string     { return strOf(m["id"]) }

func fetchJSON(client *http.Client, url string) (map[string]any, error) {
	res, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %d", url, res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 128<<20))
	if err != nil {
		return nil, err
	}
	var v map[string]any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	return v, nil
}

func readJSONFile(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(stripJSONC(string(raw))), &v); err != nil {
		return nil
	}
	return v
}

func writeJSONFile(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

// stripJSONC removes // and /* */ comments, respecting string contexts.
func stripJSONC(text string) string {
	var out strings.Builder
	inString := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		n := byte(0)
		if i+1 < len(text) {
			n = text[i+1]
		}
		if inString {
			out.WriteByte(c)
			if c == '\\' {
				out.WriteByte(n)
				i++
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch {
		case c == '"':
			inString = true
			out.WriteByte(c)
		case c == '/' && n == '/':
			for i < len(text) && text[i] != '\n' {
				i++
			}
			out.WriteByte('\n')
		case c == '/' && n == '*':
			i += 2
			for i < len(text) && !(text[i] == '*' && i+1 < len(text) && text[i+1] == '/') {
				i++
			}
			i++
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func intFromAny(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func firstNonZero(a, b int64) int64 {
	if a != 0 {
		return a
	}
	return b
}
