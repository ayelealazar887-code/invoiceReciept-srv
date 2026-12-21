#!/usr/bin/env bash
# Lightweight cron alert script for failed jobs and low disk space.
# Schedule every 10 minutes via cron:
#   */10 * * * * /opt/document-srv/scripts/monitor.sh >> /var/log/document-srv-monitor.log 2>&1

set -euo pipefail

APP_DIR="${APP_DIR:-/opt/document-srv}"
ENV_FILE="${ENV_FILE:-${APP_DIR}/.env.prod}"
DISK_THRESHOLD_PCT="${DISK_THRESHOLD_PCT:-85}"
LOOKBACK_MINUTES="${LOOKBACK_MINUTES:-15}"
COMPOSE=(docker compose -f "${APP_DIR}/docker-compose.yml" -f "${APP_DIR}/docker-compose.prod.yml" --env-file "${ENV_FILE}")

alert() {
  local msg="$1"
  echo "[monitor] ALERT: ${msg}" >&2
  if [[ -n "${ALERT_WEBHOOK_URL:-}" ]]; then
    curl -fsS -m 10 -X POST -H 'Content-Type: application/json' \
      -d "{\"text\":\"[document-srv alert] ${msg}\"}" "${ALERT_WEBHOOK_URL}" >/dev/null || true
  fi
}

if [[ -f "${ENV_FILE}" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "${ENV_FILE}"
  set +a
fi
POSTGRES_DB="${POSTGRES_DB:-documents}"
POSTGRES_USER="${POSTGRES_USER:-postgres}"

# 1. Check root disk usage.
disk_pct="$(df --output=pcent / | tail -1 | tr -dc '0-9')"
if [[ "${disk_pct}" -ge "${DISK_THRESHOLD_PCT}" ]]; then
  alert "disk usage at ${disk_pct}% (threshold ${DISK_THRESHOLD_PCT}%) on $(hostname)"
fi

# 2. Check recently failed documents.
failed_docs="$("${COMPOSE[@]}" exec -T postgres psql -U "${POSTGRES_USER}" -d "${POSTGRES_DB}" -tAc \
  "SELECT COUNT(*) FROM documents WHERE status = 'failed' AND updated_at > now() - interval '${LOOKBACK_MINUTES} minutes';" \
  | tr -dc '0-9')"
if [[ "${failed_docs:-0}" -gt 0 ]]; then
  alert "${failed_docs} document(s) entered failed status in the last ${LOOKBACK_MINUTES}m"
fi

# 3. Check discarded River background jobs.
discarded_jobs="$("${COMPOSE[@]}" exec -T postgres psql -U "${POSTGRES_USER}" -d "${POSTGRES_DB}" -tAc \
  "SELECT COUNT(*) FROM river_job WHERE state = 'discarded' AND finalized_at > now() - interval '${LOOKBACK_MINUTES} minutes';" \
  | tr -dc '0-9')"
if [[ "${discarded_jobs:-0}" -gt 0 ]]; then
  alert "${discarded_jobs} River job(s) discarded in the last ${LOOKBACK_MINUTES}m"
fi
