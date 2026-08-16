#!/usr/bin/env bash
# docker-run.sh - run opencode-zen-proxy as a container, zero-config.
#
# Environment (same as docker-compose.yml): PORT, UPSTREAM_PROXY, PROXY_TOKEN,
# PROXY_STICKY, ALIAS_MODELS, OPENCODE_ZEN_URL, CORS_ORIGINS, IMAGE.
#
#   UPSTREAM_PROXY=http://akash:1314@127.0.0.1:3128 ./docker-run.sh
#
# Subcommands: run (default), stop, restart, logs
set -euo pipefail

IMAGE="${IMAGE:-opencode-zen-proxy:latest}"
NAME="${NAME:-opencode-zen-proxy}"
VERSION="${VERSION:-dev}"

usage() {
  echo "usage: $(basename "$0") [run|stop|restart|logs]" >&2
  exit 1
}

cmd="${1:-run}"

case "$cmd" in
  run)
    if [ -z "${UPSTREAM_PROXY:-}" ]; then
      echo "warning: UPSTREAM_PROXY unset - running direct (single egress IP," >&2
      echo "         Zen per-IP quotas will bind)." >&2
    fi
    args=(
      -d
      --name "$NAME"
      --restart unless-stopped
      --network host
      -e "HOST=${HOST:-127.0.0.1}"
      -e "PORT=${PORT:-8787}"
      -e "UPSTREAM_PROXY=${UPSTREAM_PROXY:-}"
      -e "PROXY_STICKY=${PROXY_STICKY:-}"
      -e "PROXY_TOKEN=${PROXY_TOKEN:-}"
      -e "ALIAS_MODELS=${ALIAS_MODELS:-}"
      -e "OPENCODE_ZEN_URL=${OPENCODE_ZEN_URL:-}"
      -e "CORS_ORIGINS=${CORS_ORIGINS:-}"
    )
    (
      cd "$(dirname "$0")"
      docker build -q --build-arg "VERSION=$VERSION" -t "$IMAGE" .
    ) >/dev/null
    docker rm -f "$NAME" >/dev/null 2>&1 || true
    docker run "${args[@]}" "$IMAGE"
    echo "opencode-zen-proxy started ($(docker inspect -f '{{.State.Status}}' "$NAME"))"
    echo "models: http://127.0.0.1:${PORT:-8787}/v1/models"
    echo "status: http://127.0.0.1:${PORT:-8787}/status"
    echo "stop:   $0 stop"
    ;;
  stop)
    docker rm -f "$NAME" >/dev/null 2>&1 || true
    echo "opencode-zen-proxy stopped"
    ;;
  restart)
    docker restart "$NAME" >/dev/null 2>&1 || {
      echo "error: no container named $NAME (start it with: $0 run)" >&2
      exit 1
    }
    echo "opencode-zen-proxy restarted"
    ;;
  logs)
    docker logs -f "$NAME"
    ;;
  *)
    usage
    ;;
esac