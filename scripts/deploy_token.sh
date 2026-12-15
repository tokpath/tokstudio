#!/usr/bin/env bash
# Called by the exact-SHA test deployment workflow after successful release CI.
# Does not prune global images, modify database generations or delete volumes.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
[[ -f .env ]] || { echo "Prepare deployment .env and new installation credentials first." >&2; exit 1; }
export TOKENHUB_ENV=production
export TOKENHUB_RESET_PREVIEW_MINIO_VOLUME=0
export TOKENHUB_OFFICIAL_HOST=test.tokpath.com
export TOKENHUB_PUBLIC_BASE_URL=https://test.tokpath.com
export TOKENHUB_WEB_ORIGIN=https://test.tokpath.com
COMPOSE=(docker compose -f docker-compose.yml -f docker-compose.token.yml)
"${COMPOSE[@]}" config --quiet
# Source/data and Docker layers now live on different filesystems. Never
# mistake free space on the data disk for room to compile on the system disk.
docker_root="$(docker info --format '{{.DockerRootDir}}')"
for path in "$ROOT" "$docker_root"; do
  if [[ -z "$path" || "$(df -Pk "$path" | awk 'NR == 2 {print $4}')" -lt 3145728 ]]; then
    echo "Less than 3 GiB free or unknown space at $path." >&2
    exit 1
  fi
done
# A release can be preloaded before CI completes. Accept only the pair
# tagged for the exact checked-out commit, never a floating 'latest' image.
if [[ "${DEPLOY_SHA:-}" =~ ^[0-9a-f]{40}$ ]] &&
    [[ "$(git rev-parse HEAD)" == "$DEPLOY_SHA" ]] &&
    docker image inspect "tokenhub-backend:test-$DEPLOY_SHA" "tokstudio-test-web:release-$DEPLOY_SHA" >/dev/null 2>&1; then
  targets="$("${COMPOSE[@]}" config --format json | python3 -c '
import json,sys
c=json.load(sys.stdin)
print(c["services"]["api"]["image"], c["name"] + "-web")
')"
  read -r backend web <<< "$targets"
  [[ "$backend" == tokenhub-backend:local && "$web" == tokstudio-*-web && "$web" != tokstudio-production-web ]]
  docker image tag "tokenhub-backend:test-$DEPLOY_SHA" "$backend"
  docker image tag "tokstudio-test-web:release-$DEPLOY_SHA" "$web"
else
  if [[ "$(df -Pk "$docker_root" | awk 'NR == 2 {print $4}')" -lt 6291456 ]]; then
    echo "Less than 6 GiB on Docker disk. Preload the two release images before deploying." >&2
    exit 1
  fi
  "${COMPOSE[@]}" build api web
fi
"${COMPOSE[@]}" up -d postgres redis minio minio-init
# Sites with atg_cutover already installed still write per-grant balances.
# Wait for the same lock as db.Apply before inspecting committed state. If the
# migrator lost its connection, never infer rollback from the exit code alone.
writer_schema() {
  "${COMPOSE[@]}" exec -T postgres psql -XqAt -v ON_ERROR_STOP=1 -U tokenhub -d tokenhub_v2 \
    -c "SET lock_timeout='30s'" -c 'DO $$ BEGIN PERFORM pg_advisory_lock(8817260142); END $$;' \
    -c "SELECT CASE WHEN to_regclass('public.portal_installation') IS NULL THEN 'empty'
         WHEN to_regclass('public.ledger_grants') IS NOT NULL AND to_regclass('public.history_orders') IS NULL THEN 'legacy'
         WHEN to_regclass('public.ledger_grants') IS NULL AND to_regclass('public.history_orders') IS NOT NULL THEN 'current'
         ELSE 'unknown' END"
}
running="$("${COMPOSE[@]}" ps --status running -q api worker)"
paused=()
if [[ -n "$running" ]]; then
  previous="$(writer_schema)"
  if [[ "$previous" == legacy ]]; then
    while read -r id; do [[ -z "$id" ]] || paused+=("$id"); done <<< "$running"
    echo 'Stopping preview API and worker for the ATG balance cutover.'
    docker stop --time 60 "${paused[@]}"
  elif [[ "$previous" != current ]]; then
    echo 'Unable to identify the running writers. Check the preview database before deploying.' >&2
    exit 1
  fi
fi
# The migrator wraps schema, ownership and ledger changes in one transaction.
# Restart old containers only on confirmed rollback, never after a commit.
"${COMPOSE[@]}" run --rm migrate || {
  if [[ -n "${paused[*]:-}" && "$(writer_schema)" == legacy ]]; then
    docker start "${paused[@]}"
  fi
  exit 1
}
TOKENHUB_COMPOSE_NO_BUILD=1 bash "$ROOT/scripts/compose_up_with_minio_recovery.sh" -f docker-compose.yml -f docker-compose.token.yml

NOVA_CADDY="${NOVA_CADDY:-/root/workspace/nova/Caddyfile}"
CADDY_SNIPPET="$ROOT/deploy/caddy-test.tokpath.com.caddy"
if [[ -f "$CADDY_SNIPPET" && -f "$NOVA_CADDY" ]]; then
  if ! grep -qF 'test.tokpath.com' "$NOVA_CADDY"; then
    printf '\n' >> "$NOVA_CADDY"
    cat "$CADDY_SNIPPET" >> "$NOVA_CADDY"
    docker exec caddy caddy validate --config /etc/caddy/Caddyfile
    docker exec caddy caddy reload --config /etc/caddy/Caddyfile
  fi
fi
probe_dir="$(mktemp -d)"
trap 'rm -rf "$probe_dir"' EXIT
probe_200() {
  local status
  status="$(curl -sS --max-time 3 --noproxy "$TOKENHUB_OFFICIAL_HOST" \
    --resolve "$TOKENHUB_OFFICIAL_HOST:443:127.0.0.1" \
    -o "$probe_dir/$2" -w '%{http_code}' "$TOKENHUB_PUBLIC_BASE_URL$1")" && [[ "$status" == 200 ]]
}
check_public_routes() {
  probe_200 /healthz health.json && probe_200 /readyz ready.json && probe_200 / home.html || return 1
  python3 - "$probe_dir" <<'PY'
import json
import sys
from pathlib import Path

directory = Path(sys.argv[1])
try:
    for filename, expected in [("health.json", "ok"), ("ready.json", "ready")]:
        value = json.loads((directory / filename).read_text())
        if not isinstance(value, dict) or value.get("status") != expected:
            sys.exit(1)
    home = (directory / "home.html").read_text()
except (OSError, UnicodeError, ValueError):
    sys.exit(1)
sys.exit(0 if 'id="site-content"' in home and '/_next/' in home else 1)
PY
}
ready=0
for _ in $(seq 1 45); do
  if check_public_routes && "${COMPOSE[@]}" exec -T worker /worker --healthcheck; then
    ready=1
    break
  fi
  sleep 2
done
if [[ "$ready" != 1 ]]; then
  echo 'Preview did not become ready; inspect dependency status and durable job failures.' >&2
  "${COMPOSE[@]}" ps >&2
  exit 1
fi
"${COMPOSE[@]}" exec -T worker /worker --release-check
printf 'TokenHub selected revision is running at %s\n' "$TOKENHUB_PUBLIC_BASE_URL"
