# Deployment & Operations Guide

This guide covers running `document-srv` in production on a single Linux server (Ubuntu 24.04 LTS recommended).

Architecture overview:
- **Caddy** is the only container publishing ports (`80` and `443`). It obtains TLS certificates automatically, sets security headers, enforces upload size limits, routes `/api/*` to the Go API, and sends everything else to Next.js (`web`).
- **PostgreSQL** and **MinIO (S3-compatible storage)** run on an internal-only Docker network (`backend_private`) with no host ports exposed.
- **Secrets** live in root-readable files under `/opt/document-srv/secrets/` (Docker secrets `*_FILE`), never in git.
- **Migrations** run as a one-off container (`migrate`) before starting new `api`/`worker` versions.

---

## 1. First-Time Server Setup

1. **Provision & harden the server**
   - Create a non-root deploy user (e.g., `deploy`) with SSH key login only.
   - Enable the firewall, allowing only SSH, HTTP, and HTTPS:
     ```bash
     sudo ufw allow OpenSSH
     sudo ufw allow 80/tcp
     sudo ufw allow 443/tcp
     sudo ufw allow 443/udp
     sudo ufw enable
     ```
   - Point DNS `A`/`AAAA` records for `APP_DOMAIN` (e.g., `app.example.com`) to the server IP.

2. **Install Docker, `age`, and `rclone`**
   ```bash
   curl -fsSL https://get.docker.com | sudo sh
   sudo usermod -aG docker deploy
   sudo apt-get update && sudo apt-get install -y age rclone curl jq
   ```

3. **Create the directory layout**
   ```bash
   sudo mkdir -p /opt/document-srv/{secrets,backups,scripts}
   sudo chown -R deploy:deploy /opt/document-srv
   chmod 700 /opt/document-srv/secrets /opt/document-srv/backups
   ```
   Copy `docker-compose.yml`, `docker-compose.prod.yml`, `Caddyfile`, `.env.prod.example`, and `scripts/*.sh` to `/opt/document-srv/` and mark scripts executable:
   ```bash
   chmod +x /opt/document-srv/scripts/*.sh
   ```

4. **Create `.env.prod` (non-secret configuration)**
   ```bash
   cp /opt/document-srv/.env.prod.example /opt/document-srv/.env.prod
   chmod 600 /opt/document-srv/.env.prod
   # Edit APP_DOMAIN, ACME_EMAIL, APP_IMAGE, WEB_IMAGE, S3_*, SMTP_*
   ```

5. **Create Docker secret files (never commit these to git)**
   ```bash
   cd /opt/document-srv/secrets
   openssl rand -base64 32 | tr -d '\n' > postgres_password
   printf 'postgres://docapp:%s@postgres:5432/documents?sslmode=disable' "$(cat postgres_password)" > database_url
   openssl rand -base64 32 | tr -d '\n' > s3_secret_key
   printf '%s' 'REAL_SMTP_PASSWORD' > smtp_password
   printf '%s' 'https://your-error-tracker-webhook-or-empty' > error_webhook_url
   chmod 600 /opt/document-srv/secrets/*
   ```

6. **Start infrastructure and initialize the private bucket**
   ```bash
   cd /opt/document-srv
   COMPOSE="docker compose -f docker-compose.yml -f docker-compose.prod.yml --env-file .env.prod"
   $COMPOSE up -d postgres storage
   $COMPOSE run --rm storage-init
   ```
   `storage-init` creates the bucket with anonymous access explicitly disabled (`mc anonymous set none`). Downloads are served only via short-lived signed URLs from `GET /api/v1/documents/{id}/download-url`.

7. **Generate backup encryption keys**
   ```bash
   # Generate on a trusted offline workstation (keep private key OFF the server!):
   age-keygen -o document-srv-backup-key.txt
   # Store the PRIVATE key in your password manager / offline vault.
   # Place ONLY the PUBLIC key (age1...) in backup.env on the server.
   ```
   Configure `rclone config` on the server with an off-server remote (e.g., Backblaze B2, AWS S3, or Cloudflare R2).

8. **Schedule daily backups & alerting cron jobs**
   Create `/opt/document-srv/backup.env` (`chmod 600`):
   ```bash
   AGE_RECIPIENT="age1REPLACE_WITH_PUBLIC_KEY"
   OFFSITE_REMOTE="offsite:my-backup-bucket/document-srv"
   ALERT_WEBHOOK_URL="https://hooks.slack.com/services/REPLACE"
   ```
   Add to `crontab -e`:
   ```cron
   # Daily encrypted backup at 03:15 UTC
   15 3 * * * set -a; . /opt/document-srv/backup.env; set +a; /opt/document-srv/scripts/backup.sh >> /var/log/document-srv-backup.log 2>&1

   # Failed job & disk space alerts every 10 minutes
   */10 * * * * set -a; . /opt/document-srv/backup.env; set +a; /opt/document-srv/scripts/monitor.sh >> /var/log/document-srv-monitor.log 2>&1
   ```

---

## 2. Deploying a New Version

GitHub Actions (`.github/workflows/ci-cd.yml`) runs lint, tests, `govulncheck`, builds the Docker image tagged with the commit SHA, scans it with Trivy, and pushes to GHCR. Production deployment waits for **manual approval** in GitHub (`Settings -> Environments -> production`).

To deploy manually on the server:
```bash
cd /opt/document-srv
COMPOSE="docker compose -f docker-compose.yml -f docker-compose.prod.yml --env-file .env.prod"

# 1. Record current image for rollback
grep '^APP_IMAGE=' .env.prod | cut -d= -f2- > .previous_image

# 2. Update APP_IMAGE in .env.prod to the new commit SHA tag
sed -i 's|^APP_IMAGE=.*|APP_IMAGE=ghcr.io/your-org/document-srv:NEW_COMMIT_SHA|' .env.prod

# 3. Pull new images
$COMPOSE pull api worker migrate

# 4. Run migrations as a one-off step BEFORE starting new API/worker versions
$COMPOSE run --rm migrate

# 5. Start updated services (API and worker shut down gracefully within 30s)
$COMPOSE up -d --remove-orphans api worker caddy web

# 6. Verify health and readiness
curl -fsS https://app.example.com/api/healthz
curl -fsS https://app.example.com/api/readyz
```

---

## 3. Rolling Back

1. Restore the previous image tag:
   ```bash
   cd /opt/document-srv
   PREV="$(cat .previous_image)"
   sed -i "s|^APP_IMAGE=.*|APP_IMAGE=${PREV}|" .env.prod
   COMPOSE="docker compose -f docker-compose.yml -f docker-compose.prod.yml --env-file .env.prod"
   $COMPOSE pull api worker
   $COMPOSE up -d api worker
   ```
2. Verify readiness:
   ```bash
   curl -fsS https://app.example.com/api/readyz
   ```
3. **Database note:** Keep migrations backwards-compatible (add nullable columns first, drop old columns in a later release) so rolling back the app image does not require undoing a migration. If a migration truly must be reverted, restore from the pre-deploy backup (see Section 4).

---

## 4. Verifying and Restoring a Backup

### Test a backup safely (does NOT touch live data)
1. Copy an archive from off-server storage:
   ```bash
   rclone copyto offsite:my-backup-bucket/document-srv/archive-YYYYMMDDTHHMMSSZ.tar /tmp/test-restore.tar
   ```
2. Verify checksums, decryption, and tarball integrity:
   ```bash
   VERIFY_ONLY=1 AGE_IDENTITY=/tmp/document-srv-backup-key.txt \
     /opt/document-srv/scripts/restore.sh /tmp/test-restore.tar
   ```
3. Optionally restore into a scratch database to confirm full Postgres restore:
   ```bash
   TARGET_DB=documents_restore_test AGE_IDENTITY=/tmp/document-srv-backup-key.txt \
     /opt/document-srv/scripts/restore.sh /tmp/test-restore.tar
   # After confirming row counts, drop the scratch database:
   docker compose -f docker-compose.yml -f docker-compose.prod.yml --env-file .env.prod \
     exec -T postgres psql -U docapp -d postgres -c 'DROP DATABASE documents_restore_test;'
   ```
4. Delete `/tmp/document-srv-backup-key.txt` and `/tmp/test-restore.tar` from the server immediately after testing.

### Full production restore
```bash
# Stops api, worker, and storage, verifies checksums, restores Postgres & files, restarts services, prints row counts:
AGE_IDENTITY=/tmp/document-srv-backup-key.txt \
  /opt/document-srv/scripts/restore.sh /path/to/archive-YYYYMMDDTHHMMSSZ.tar

curl -fsS https://app.example.com/api/readyz
shred -u /tmp/document-srv-backup-key.txt
```

---

## 5. Monthly LLM Spending Limits

Each organization has `organizations.monthly_llm_budget_micros` (integer micro-units; `1_000_000` = `$1.00`, default `$50.00` = `50000000`). The worker checks current-month spend before every LLM call and permanently cancels the job (`failed` status) if the cap is reached so retries cannot overspend.

To adjust an org's limit:
```bash
docker compose -f docker-compose.yml -f docker-compose.prod.yml --env-file .env.prod \
  exec -T postgres psql -U docapp -d documents \
  -c "UPDATE organizations SET monthly_llm_budget_micros = 100000000 WHERE id = 'ORG_UUID';"
```
