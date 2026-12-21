# System Overview

`document-srv` (`invoiceReciept-srv`) is a multi-tenant Go backend for ingesting invoices and receipts, extracting structured fields asynchronously, validating financial arithmetic without floating-point math, supporting human review and approval, and exporting approved records as CSV or XLSX spreadsheets.

---

## 1. End-to-End Flow

1. **Upload** — A client uploads a PDF, JPEG, PNG, or WebP file (up to 20 MiB) to `POST /v1/documents`.
   - The server verifies file size and magic bytes from actual file contents (not the client-declared `Content-Type` or extension), computes SHA-256, and stores the object in a private S3-compatible bucket under `orgs/{org_id}/documents/{doc_id}{ext}`.
   - Inside a single PostgreSQL transaction, it inserts a `pending` document row and enqueues a River extraction job. If the transaction fails, the uploaded object is deleted (best-effort cleanup).
2. **Async Extraction** — The worker (`cmd/worker`) picks up the job via River:
   - Skips documents already in `needs_review` or `approved` (idempotency guard).
   - Checks the organization's monthly LLM spending cap (`organizations.monthly_llm_budget_micros`, default `$50.00` = `50000000` micros). If exceeded, marks the document `failed` so retries cannot overspend.
   - Downloads the file from S3, calls the configured `LLMExtractor`, validates output against JSON Schema (`internal/adapter/llm/schema.go`), records token/cost usage (`document_usage_records` with per-org `idempotency_key`), runs exact financial validation, and transitions the document to `needs_review`.
   - On failure before `WORKER_MAX_ATTEMPTS`, retries; on terminal failure, marks the document `failed`.
3. **Human Review & Editing** — Reviewers list, inspect (with token/cost usage totals), download the original file via short-lived presigned URLs, and edit extracted fields/line items while the document is in `needs_review`. Every edit re-runs validation.
4. **Approval** — Moving a document from `needs_review` to `approved` re-validates it. If any `error`-severity validation flags exist, approval is rejected unless `acknowledge_warnings: true` is passed. Approved documents are immutable.
5. **Export** — Clients export **approved** documents for their organization (optionally filtered by `ids`) as CSV or XLSX (`Documents` and `Line Items` sheets). Exports are rendered into a buffer first so errors return clean JSON instead of partial spreadsheets.

---

## 2. Architecture

```mermaid
flowchart LR
    Client["Client / Browser"] --> Caddy["Caddy (HTTPS, CSP, 22MB limit)"]
    Caddy -->|"/api/*"| API["Go API (cmd/api :8080)"]
    Caddy -->|"/*"| Web["Next.js Web (web:3000)"]
    API -->|"tx: doc + River job"| PG[("PostgreSQL 17")]
    API -->|"PutObject / PresignGet"| S3[("S3 / MinIO (private bucket)")]
    Worker["Go Worker (cmd/worker)"] -->|"River queue"| PG
    Worker -->|"GetObject"| S3
    Worker -->|"structured extraction"| LLM["LLM Provider (LLMExtractor)"]
    Migrate["cmd/migrate (one-off)"] -->|"advisory lock + schema_migrations"| PG
```

### Binaries

| Binary | Entrypoint | Role |
| --- | --- | --- |
| `api` | `cmd/api/main.go` | HTTP server (Chi router), upload/review/export endpoints, rate limiting, insert-only River client, `/healthz` and `/readyz` probes. |
| `worker` | `cmd/worker/main.go` | Background River worker executing document extraction, budget enforcement, usage recording, and validation. |
| `migrate` | `cmd/migrate/main.go` | One-off migration runner applying embedded SQL migrations (tracked in `schema_migrations`, per-migration transactions) and River migrations under a Postgres advisory lock. |

### Package Layout

| Path | Responsibility |
| --- | --- |
| `internal/domain` | Core entities (`Document`, `LineItem`, `DocumentStatus`, `DocumentKind`), state machine transitions, money helpers (integer minor units), magic-byte upload validation, and exact validation rules. |
| `internal/service` | Business logic and port interfaces (`UploadService`, `ProcessService`, `ReviewService`, `ExportService`). No HTTP or SQL dependencies. |
| `internal/adapter/postgres` | `pgx/v5` + `sqlc` repositories, transaction manager, River job queue adapter, and `Migrate()` runner. |
| `internal/adapter/storage` | Private S3-compatible object store (`s3.go`) and in-memory store for tests (`memory.go`). |
| `internal/adapter/llm` | Prompt-injection-safe prompt wrapper (`prompt.go`), JSON Schema validator (`schema.go`), and `fake` extractor (`fake.go`). |
| `internal/adapter/export` | CSV (`csv.go`) and XLSX (`xlsx.go`) exporters. |
| `internal/transport/http` | Chi router, handlers, DTOs, `OrgMiddleware`, `SecurityHeadersMiddleware`, `SlogMiddleware`, token-bucket `RateLimiter`. |
| `internal/transport/worker` | River worker adapter bridging `ExtractJobArgs` to `ProcessService.Process`. |
| `internal/config` | Env var loader with Docker secret `*_FILE` precedence (`DATABASE_URL_FILE`, `S3_SECRET_KEY_FILE`, `SMTP_PASSWORD_FILE`, `ERROR_WEBHOOK_URL_FILE`). |
| `internal/observability` | Structured JSON `slog` reporter with optional error webhook notification. |
| `migrations` | Embedded SQL migrations (`00001_init.sql`, `00002_org_budget.sql`, `00003_drop_redundant_index.sql`). |
| `scripts` | Production ops scripts: encrypted backup (`backup.sh`), restore/verify (`restore.sh`), and cron alerting (`monitor.sh`). |

---

## 3. Document Lifecycle

```mermaid
stateDiagram-v2
    [*] --> pending: Upload (POST /v1/documents)
    pending --> processing: Worker picks up job
    pending --> failed: Budget exceeded / terminal failure
    processing --> needs_review: Extraction + schema check succeeded
    processing --> pending: Retryable failure
    processing --> failed: Terminal failure / budget exceeded
    needs_review --> needs_review: Reviewer edits (PUT /v1/documents/{id})
    needs_review --> approved: Approve (POST /v1/documents/{id}/approve)
    failed --> pending: Requeue
    approved --> [*]
```

---

## 4. HTTP API

All `/v1/*` routes require `X-Organization-ID` and are rate-limited per organization (default `10 req/s`, burst `20`, configurable via `RATE_LIMIT_RPS` / `RATE_LIMIT_BURST`). In production behind Caddy, routes are served under `/api/*` (Caddy strips `/api`).

| Method | Path | Purpose | Notes |
| --- | --- | --- | --- |
| `GET` | `/healthz` | Liveness probe | No external dependency checks. |
| `GET` | `/readyz` | Readiness probe | Pings PostgreSQL (2s timeout). |
| `POST` | `/v1/documents` | Upload invoice/receipt | Multipart form field `file`; max 20 MiB; PDF/JPEG/PNG/WebP by magic bytes; returns `202 Accepted`. |
| `GET` | `/v1/documents` | List org documents | Query params: `status`, `limit` (default `50`, max `100`), `offset`. |
| `GET` | `/v1/documents/{id}` | Get document + usage totals | Tenant-scoped; returns `404` for other orgs' documents. |
| `GET` | `/v1/documents/{id}/download-url` | Get short-lived download link | Presigned S3 GET URL (`PRESIGN_TTL`, default `5m`). |
| `PUT` | `/v1/documents/{id}` | Edit extracted fields/line items | Only allowed in `needs_review`; optional `X-User-ID` header; rejects unknown JSON fields; re-validates. |
| `POST` | `/v1/documents/{id}/approve` | Approve document | Only allowed in `needs_review`; optional `X-User-ID` and `{ "acknowledge_warnings": true }`. |
| `GET` | `/v1/documents/export` | Export approved documents | Query params: `format` (`csv` or `xlsx`), optional comma-separated `ids`. |

---

## 5. Database & Multi-Tenant Isolation

### Core tables
- `organizations` — tenant records and `monthly_llm_budget_micros` (`BIGINT NOT NULL DEFAULT 50000000 CHECK (>= 0)`).
- `documents` — metadata, extracted/reviewed fields (nullable = missing), `validation_flags` JSONB, `raw_extraction` JSONB, status/audit fields, and `UNIQUE (organization_id, id)`.
- `document_line_items` — line items with composite tenant-scoped FK `(organization_id, document_id) REFERENCES documents (organization_id, id) ON DELETE CASCADE` and `UNIQUE (organization_id, document_id, position)`.
- `document_usage_records` — LLM token/cost/latency records with composite tenant-scoped FK and `UNIQUE (organization_id, idempotency_key)`.
- `schema_migrations` — tracks applied `migrations/*.sql` filenames.
- `river_*` — job queue tables managed by River (`rivermigrate`, `main` versions `1`–`8`).

---

## 6. Design & Security Principles

- **Exact money math:** All monetary values are stored as integer minor units (`BIGINT`, e.g., `$12.34` → `1234`), and quantities are exact decimal strings (`NUMERIC(18, 6)`), never floats.
- **Never guess missing data:** Ambiguous or missing fields stay `NULL` and generate validation warnings rather than fabricated defaults.
- **Prompt-injection hardening:** `internal/adapter/llm/prompt.go` keeps the system prompt fixed and fences untrusted document text inside `<document_data>` delimiters.
- **Tenant isolation:** Queries scope by `organization_id`, storage keys are prefixed by `orgs/{org_id}/documents/`, and child tables enforce composite tenant foreign keys.
- **Private object storage:** Anonymous bucket access is disabled (`storage-init` runs `mc anonymous set none`); downloads use short-lived presigned URLs.
- **Hardened production runtime:** Non-root Alpine user, read-only root filesystems with `/tmp` tmpfs, `cap_drop: [ALL]`, `no-new-privileges`, internal Docker networks (`backend_private`, `app_internal`), and `*_FILE` Docker secrets.
- **Defensive HTTP headers:** `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy`, `Cache-Control: no-store`, plus Caddy HSTS and CSP in production.

---

## 7. Known Placeholders / Current Gaps

- **Auth middleware:** `OrgMiddleware` (`internal/transport/http/middleware.go`) currently reads `X-Organization-ID` directly and is documented to be replaced with JWT/session auth before production exposure.
- **Real LLM adapter:** `cmd/worker` currently only supports `LLM_PROVIDER=fake` (`internal/adapter/llm/fake.go`); a real provider adapter must be wired in to process live documents.
- **Frontend image:** `docker-compose.yml` references the placeholder `WEB_IMAGE` (`ghcr.io/your-org/document-srv-web:latest`).
- **CI production deploy secrets:** The `deploy` job in `.github/workflows/ci-cd.yml` requires `PROD_SSH_HOST`, `PROD_SSH_USER`, `PROD_SSH_KEY`, and `APP_DOMAIN` to be configured in GitHub.

---

## 8. Related Documentation

- [Deployment & Operations Guide](DEPLOY.md) — server setup, secrets, backups/restores, rollback, and budget updates.
- [Testing Guide](guides/tests.md) — running unit, integration, migration, lint, and security checks.
