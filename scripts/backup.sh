#!/usr/bin/env bash
# Daily encrypted backup of PostgreSQL and uploaded files (MinIO/S3 volume).
# Copies encrypted archives + SHA-256 checksums off-server and prunes old local backups.
#
# Required env vars (or source from /opt/document-srv/backup.env):
#   AGE_RECIPIENT   - age public key (e.g. age1...) used to encrypt backups
#   OFFSITE_REMOTE  - rclone remote destination (e.g. b2:my-bucket/document-srv-backups)
# Optional:
#   BACKUP_DIR      - local staging directory (default: /opt/document-srv/backups)
#   RETENTION_DAYS  - local retention in days (default: 14)
#   ENV_FILE        - compose env file (default: .env.prod)
#   MIN_FREE_GB     - abort & alert if free disk below threshold (default: 5)
#   ALERT_WEBHOOK_URL - optional webhook for failure alerts

set -euo pipefail

APP_DIR="${APP_DIR:-/opt/document-srv}"
BACKUP_DIR="${BACKUP_DIR:-${APP_DIR}/backups}"
RETENTION_DAYS="${RETENTION_DAYS:-14}"
ENV_FILE="${ENV_FILE:-${APP_DIR}/.env.prod}"
MIN_FREE_GB="${MIN_FREE_GB:-5}"
TIMESTAMP="$(date -u +%Y%m%dT%H%M%SZ)"
WORKDIR="${BACKUP_DIR}/${TIMESTAMP}"
COMPOSE=(docker compose -f "${APP_DIR}/docker-compose.yml" -f "${APP_DIR}/docker-compose.prod.yml" --env-file "${ENV_FILE}")

alert() {
  local msg="$1"
  echo "[backup] ERROR: ${msg}" >&2
  if [[ -n "${ALERT_WEBHOOK_URL:-}" ]]; then
    curl -fsS -m 10 -X POST -H 'Content-Type: application/json' \
      -d "{\"text\":\"[document-srv backup] ${msg}\"}" "${ALERT_WEBHOOK_URL}" >/dev/null || true
  fi
}

cleanup() {
  rm -rf "${WORKDIR}"
}
trap 'rc=$?; if [[ $rc -ne 0 ]]; then alert "backup failed (exit ${rc}) at ${TIMESTAMP}"; fi; cleanup' EXIT

: "${AGE_RECIPIENT:?AGE_RECIPIENT (age public key) is required}"
: "${OFFSITE_REMOTE:?OFFSITE_REMOTE (e.g. rclone remote:bucket/path) is required}"

# Load non-secret defaults like POSTGRES_DB / POSTGRES_USER from ENV_FILE if present.
if [[ -f "${ENV_FILE}" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "${ENV_FILE}"
  set +a
fi
POSTGRES_DB="${POSTGRES_DB:-documents}"
POSTGRES_USER="${POSTGRES_USER:-postgres}"

mkdir -p "${WORKDIR}"

# Guard against filling the server disk during backup.
free_gb="$(df -BG --output=avail "${BACKUP_DIR}" | tail -1 | tr -dc '0-9')"
if [[ "${free_gb}" -lt "${MIN_FREE_GB}" ]]; then
  alert "low disk space: ${free_gb}GB free (< ${MIN_FREE_GB}GB)"
  exit 1
fi

echo "[backup] Dumping PostgreSQL database ${POSTGRES_DB}..."
"${COMPOSE[@]}" exec -T postgres pg_dump \
  -U "${POSTGRES_USER}" \
  -d "${POSTGRES_DB}" \
  --format=custom \
  --no-owner \
  --no-privileges \
  | age -r "${AGE_RECIPIENT}" -o "${WORKDIR}/postgres.dump.age"

echo "[backup] Archiving uploaded files volume..."
docker run --rm \
  -v document-srv_storage_data:/data:ro \
  alpine:3.21 tar -C /data -czf - . \
  | age -r "${AGE_RECIPIENT}" -o "${WORKDIR}/storage.tar.gz.age"

echo "[backup] Writing SHA-256 checksums..."
(cd "${WORKDIR}" && sha256sum postgres.dump.age storage.tar.gz.age > SHA256SUMS)

echo "[backup] Moving finalized archive into ${BACKUP_DIR}/archive-${TIMESTAMP}.tar..."
tar -C "${WORKDIR}" -cf "${BACKUP_DIR}/archive-${TIMESTAMP}.tar" postgres.dump.age storage.tar.gz.age SHA256SUMS
chmod 600 "${BACKUP_DIR}/archive-${TIMESTAMP}.tar"

echo "[backup] Copying encrypted backup off-server to ${OFFSITE_REMOTE}..."
rclone copyto "${BACKUP_DIR}/archive-${TIMESTAMP}.tar" "${OFFSITE_REMOTE}/archive-${TIMESTAMP}.tar"

echo "[backup] Pruning local backups older than ${RETENTION_DAYS} days..."
find "${BACKUP_DIR}" -maxdepth 1 -name 'archive-*.tar' -type f -mtime "+${RETENTION_DAYS}" -delete

echo "[backup] Completed successfully: archive-${TIMESTAMP}.tar"
