#!/usr/bin/env bash
# Called by the exact-SHA test deployment workflow after successful release CI.
# Does not prune global images, modify database generations or delete volumes.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
[[ -f .env ]] || { echo "Prepare deployment .env and new installation credentials first." >&2; exit 1; }
export TOKENHUB_ENV=production
export TOKENHUB_OFFICIAL_HOST=test.tokpath.com
export TOKENHUB_PUBLIC_BASE_URL=https://test.tokpath.com
export TOKENHUB_WEB_ORIGIN=https://test.tokpath.com
COMPOSE=(docker compose -f docker-compose.yml -f docker-compose.token.yml)
"${COMPOSE[@]}" config --quiet
if [[ "$(df -Pk "$ROOT" | awk 'NR == 2 { print $4 }')" -lt 3145728 ]]; then
  echo "Less than 3 GiB free; clean unused build artifacts explicitly before deploying." >&2
  exit 1
fi
# Build once. worker/migrate share api's image; include the optional backup
# image now so startup never initiates another build when that profile is on.
"${COMPOSE[@]}" build api web backup
"${COMPOSE[@]}" up -d postgres redis minio minio-init
# Re-run the explicit migrator on every selected build. It refuses a legacy DB
# and verifies immutable migration checksums before API or worker can start.
"${COMPOSE[@]}" run --rm migrate
TOKENHUB_COMPOSE_NO_BUILD=1 bash "$ROOT/scripts/compose_up_with_minio_recovery.sh" -f docker-compose.yml -f docker-compose.token.yml

NOVA_CADDY="${NOVA_CADDY:-/root/workspace/nova/Caddyfile}"
CADDY_SNIPPET="$ROOT/deploy/caddy-test.tokpath.com.caddy"
if [[ -f "$CADDY_SNIPPET" && -f "$NOVA_CADDY" ]]; then
  if ! grep -qF 'test.tokpath.com' "$NOVA_CADDY"; then
    printf '\n' >> "$NOVA_CADDY"
    cat "$CADDY_SNIPPET" >> "$NOVA_CADDY"
  fi
  docker exec caddy caddy validate --config /etc/caddy/Caddyfile
  docker exec caddy caddy reload --config /etc/caddy/Caddyfile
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
