#!/usr/bin/env bash
# Restore PostgreSQL and uploaded files from an encrypted backup created by scripts/backup.sh.
#
# Usage:
#   AGE_IDENTITY=/path/to/backup-key.txt ./scripts/restore.sh /path/to/archive-YYYYMMDDTHHMMSSZ.tar
#
# Optional:
#   APP_DIR=/opt/document-srv
#   ENV_FILE=/opt/document-srv/.env.prod
#   VERIFY_ONLY=1   # decrypt & verify checksums without overwriting live data
#   TARGET_DB=...   # restore into a separate scratch database to test restore safely

set -euo pipefail

if [[ $# -lt 1 ]]; then
  echo "Usage: AGE_IDENTITY=/path/to/key.txt $0 <archive-file.tar>" >&2
  exit 1
fi

ARCHIVE_PATH="$1"
APP_DIR="${APP_DIR:-/opt/document-srv}"
ENV_FILE="${ENV_FILE:-${APP_DIR}/.env.prod}"
VERIFY_ONLY="${VERIFY_ONLY:-0}"
COMPOSE=(docker compose -f "${APP_DIR}/docker-compose.yml" -f "${APP_DIR}/docker-compose.prod.yml" --env-file "${ENV_FILE}")

: "${AGE_IDENTITY:?AGE_IDENTITY (path to age private key) is required}"
if [[ ! -f "${ARCHIVE_PATH}" ]]; then
  echo "[restore] ERROR: archive not found: ${ARCHIVE_PATH}" >&2
  exit 1
fi
if [[ ! -f "${AGE_IDENTITY}" ]]; then
  echo "[restore] ERROR: age identity file not found: ${AGE_IDENTITY}" >&2
  exit 1
fi

if [[ -f "${ENV_FILE}" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "${ENV_FILE}"
  set +a
fi
POSTGRES_DB="${POSTGRES_DB:-documents}"
POSTGRES_USER="${POSTGRES_USER:-postgres}"
TARGET_DB="${TARGET_DB:-${POSTGRES_DB}}"

TMPDIR="$(mktemp -d)"
trap 'rm -rf "${TMPDIR}"' EXIT

echo "[restore] Unpacking ${ARCHIVE_PATH}..."
tar -C "${TMPDIR}" -xf "${ARCHIVE_PATH}"

echo "[restore] Verifying SHA-256 checksums..."
(cd "${TMPDIR}" && sha256sum -c SHA256SUMS)

echo "[restore] Decrypting backup artifacts..."
age -d -i "${AGE_IDENTITY}" -o "${TMPDIR}/postgres.dump" "${TMPDIR}/postgres.dump.age"
age -d -i "${AGE_IDENTITY}" -o "${TMPDIR}/storage.tar.gz" "${TMPDIR}/storage.tar.gz.age"

# Quick archive integrity check even in VERIFY_ONLY mode.
tar -tzf "${TMPDIR}/storage.tar.gz" >/dev/null
echo "[restore] Storage tarball integrity OK."

if [[ "${VERIFY_ONLY}" == "1" ]]; then
  echo "[restore] VERIFY_ONLY=1 — checksums and decryption succeeded; no data modified."
  exit 0
fi

if [[ "${TARGET_DB}" == "${POSTGRES_DB}" ]]; then
  echo "[restore] Stopping api and worker before live restore..."
  "${COMPOSE[@]}" stop api worker
fi

echo "[restore] Ensuring target database ${TARGET_DB} exists..."
"${COMPOSE[@]}" exec -T postgres psql -U "${POSTGRES_USER}" -d postgres -v ON_ERROR_STOP=1 -c \
  "SELECT 1 FROM pg_database WHERE datname = '${TARGET_DB}'" | grep -q 1 \
  || "${COMPOSE[@]}" exec -T postgres psql -U "${POSTGRES_USER}" -d postgres -v ON_ERROR_STOP=1 -c \
     "CREATE DATABASE \"${TARGET_DB}\";"

echo "[restore] Restoring PostgreSQL dump into ${TARGET_DB}..."
"${COMPOSE[@]}" exec -T postgres pg_restore \
  -U "${POSTGRES_USER}" \
  -d "${TARGET_DB}" \
  --clean \
  --if-exists \
  --no-owner \
  --no-privileges \
  < "${TMPDIR}/postgres.dump"

if [[ "${TARGET_DB}" == "${POSTGRES_DB}" ]]; then
  echo "[restore] Restoring uploaded files volume..."
  "${COMPOSE[@]}" stop storage
  docker run --rm \
    -v document-srv_storage_data:/data \
    -v "${TMPDIR}:/backup:ro" \
    alpine:3.21 sh -c 'rm -rf /data/* && tar -C /data -xzf /backup/storage.tar.gz'
  "${COMPOSE[@]}" start storage
  "${COMPOSE[@]}" start api worker
fi

echo "[restore] Running sanity check..."
"${COMPOSE[@]}" exec -T postgres psql -U "${POSTGRES_USER}" -d "${TARGET_DB}" -c \
  "SELECT 'organizations' AS tbl, COUNT(*) FROM organizations
   UNION ALL SELECT 'documents', COUNT(*) FROM documents
   UNION ALL SELECT 'document_line_items', COUNT(*) FROM document_line_items
   UNION ALL SELECT 'document_usage_records', COUNT(*) FROM document_usage_records;"

echo "[restore] Restore completed cleanly into ${TARGET_DB}."
