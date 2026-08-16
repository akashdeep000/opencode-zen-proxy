# opencode-zen-proxy

Self-hosted, zero-dependency Go proxy exposing opencode's **free** Zen
models (`big-pickle`, `deepseek-v4-flash-free`, …) as an OpenAI-compatible
API. Every request egresses through a v6pool SOCKS/HTTP proxy with
**per-request IPv6 rotation**, so Zen's per-IP rate limits and trial
budgets never bind.

## Why

- Zen free models are IP-quota'd; a fixed IP exhausts the budget.
- v6pool (`http://akash:1314@localhost:3128`) hands out a fresh IPv6 per
  request — rotation is free: Zen's prompt cache is content-keyed and
  IP-independent (measured: 200K-token first hit 11.7s vs rotating 6.6s
  vs sticky repeat 7.2s, all cached).
- A proxy sits in front so opencode only sees one stable endpoint.

## Verified context limits (2026-08-16, live probes)

| Model | Context | Input | Source |
| --- | --- | --- | --- |
| `big-pickle` | 1,048,576 | 1,048,576 | probe: 1.06M → 400 "context length (1048576 tokens)" |
| `deepseek-v4-flash-free` | 1,048,576 | 1,048,576 | probe: 900K → 200, 1.06M → 400 |

models.dev advertises 200K for both — that is metadata, not enforced.
The proxy instead serves hardcoded verified limits and falls back to
models.dev for everything else (24h best-effort cache).

Note: `big-pickle` is a *router* model — under load Zen may pin a session
to a smaller free backend. Probes across 4 fresh sessions all hit a
1,048,576 backend; `gen-config` advertises the verified 1M.

## Quick start

### Local binary

```sh
make build                # -> bin/opencode-zen-proxy
UPSTREAM_PROXY=http://akash:1314@localhost:3128 ./bin/opencode-zen-proxy
```

Runs on `127.0.0.1:8787` (HOST/PORT env to override).

### Docker

```sh
make docker-up            # docker compose up -d --build (host networking)
make docker-logs
make docker-down
```

`docker-compose.yml` uses `network_mode: host` so the proxy reaches v6pool
on `127.0.0.1:3128`. `docker-run.sh` offers run/stop/restart/logs.

v6pool itself runs best as a host daemon — install it once with the
official installer ([github.com/akashdeep000/v6pool](https://github.com/akashdeep000/v6pool)):

```sh
git clone https://github.com/akashdeep000/v6pool.git && cd v6pool
sudo ./install.sh   # /etc/v6pool/config.yaml + systemd unit (auto-detects
                    # interface + /64 prefix and picks the pool mode)
```

Or run the whole stack in compose: `cp docker-compose.example.yml
docker-compose.yml` (example adds a v6pool service; stop any v6pool already
bound to 3128/1080 first).

## Endpoints

- `GET /v1/models` — free models with merged limits (verified win over
  models.dev metadata).
- `POST /v1/chat/completions` — body passthrough, streaming (SSE)
  supported; rejects paid models with 422; rate-limit/usage errors
  surface as 429 with `Retry-After` (seconds until UTC midnight).
- `GET /status` — JSON metrics: requests_total, by_model, by_status,
  rate_limited, upstream_latency, sessions, rotation, uptime.
- `GET /healthz` — 200 if upstream reachable.

## Config (env)

| Env | Default | Meaning |
| --- | --- | --- |
| `HOST` | `127.0.0.1` | bind address |
| `PORT` | `8787` | bind port |
| `PROXY_TOKEN` | — | optional bearer auth (else open) |
| `UPSTREAM_PROXY` | — | v6pool URL with user:pass; required for rotation |
| `PROXY_STICKY` | `0` | `1` → per-client `akash-session-<uuid>` pinned IP |
| `OPENCODE_ZEN_URL` | `https://opencode.ai/zen/v1` | upstream base |
| `ALIAS_MODELS` | — | prefix aliases, e.g. `myrouter=big-pickle` |
| `OPENCODE_VERSION` | `1.18.11` | User-Agent + model effort handling |
| `CORS_ORIGINS` | `*` | comma-separated allowed origins |
| `VERSION` | `dev` | build stamp (via `-ldflags -X main.version=…`) |

Sticky mode exists as insurance only — rotation is the default and costs
nothing (see Why). Sessions (`x-opencode-session`) are stable per client
IP so Zen's trial/sticky providers stick.

## gen-config

Writes the opencode `provider` entries into your `opencode.json`:

```sh
./bin/opencode-zen-proxy gen-config --config ~/.config/opencode/opencode.json
```

- `-models-url` defaults to `http://127.0.0.1:8787/v1/models` (proxy's
  verified limits); `-cache` points at the 24h models.dev cache.
- Adds `opencode-zen-local` / `opencode-zen-cloud` providers with
  context/input/output limits, effort variants (`:high/:max/:low` etc.)
  and paid-model fallback for output limits.
- Backs up the original to `<config>.bak` before writing; JSONC comments
  preserved.

## Makefile

`build` `cross` (linux-amd64 + linux-arm64 for Termux) `run` `test` `fmt`
`vet` `docker` `docker-up` `docker-down` `docker-logs` `clean`.

## Architecture

```
opencode ──► opencode-zen-proxy (Go, stdlib only)
                ├─ zen package: model registry, verified limits, header mimicry
                ├─ upstream: v6pool rotation (fresh CONNECT per request)
                └─ /status metrics
                        └─► opencode.ai/zen/v1 through v6pool (fresh IPv6)
```