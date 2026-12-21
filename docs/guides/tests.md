# Testing Guide

This guide covers how to run, verify, and extend unit tests, PostgreSQL integration tests, database migration tests, and CI quality checks for `document-srv` (`invoiceReciept-srv`).

---

## 1. Test Suite Overview

There are **6 test files (17 tests)**. Postgres integration tests automatically skip when `DATABASE_URL` is unset.

| Package / File | Type | Requires DB | Tests |
| --- | --- | --- | --- |
| `internal/domain/validation_test.go` | Unit | No | `TestMoneyArithmeticAndFormatting`, `TestValidateDocumentBalanced`, `TestValidateDocumentDetectsMismatches`, `TestValidateUploadMagicBytes` |
| `internal/adapter/export/export_test.go` | Unit | No | `TestCSVExporter`, `TestXLSXExporter` |
| `internal/adapter/llm/schema_test.go` | Unit | No | `TestSchemaValidatorAcceptsValidAndNullFields`, `TestSchemaValidatorRejectsBadPayloads`, `TestFakeExtractorReturnsSchemaInvalidError`, `TestPromptInjectionFraming` |
| `internal/transport/http/middleware_test.go` | Unit | No | `TestRateLimiterBlocksBurstOverflowAndRefills`, `TestReadyzReflectsDependencyState` |
| `internal/service/vertical_slice_test.go` | End-to-end (in-memory fakes) | No | `TestVerticalSliceUploadToExport`, `TestMonthlyLLMBudgetExceededBlocksExtraction`, `TestProcessMarksFailedAfterMaxAttempts` |
| `internal/adapter/postgres/postgres_integration_test.go` | Integration | **Yes** (`DATABASE_URL`) | `TestPostgresIntegrationOrgIsolationAndTransactionalEnqueue`, `TestPostgresMigrationsIdempotencyAndConstraints` |

---

## 2. Quick Start

### Start the dev Docker stack

```sh
make up
# or directly:
docker compose up -d postgres storage storage-init mailpit api worker
```

Verify the API is ready:

```sh
make ready
# -> {"status":"ready"}
```

### Run unit tests only (no database required)

Locally (requires Go 1.27+):

```sh
make test-short
# or:
go test -short -count=1 ./...
```

Inside the running `api` container:

```sh
docker compose exec -T api go test -count=1 ./...
```

> **Note:** Postgres tests skip automatically when `DATABASE_URL` is not set. Inside the `api` container, `DATABASE_URL` is set to the dev `documents` database by `docker-compose.override.yml` — use a dedicated test database when running migration tests (see Section 3).

### Run with `-race`

- **Linux / macOS / CI (`ubuntu-latest`):**
  ```sh
  make test
  # -> go test -race -count=1 ./...
  ```
- **Docker `Dockerfile.dev` (`golang:1.27-alpine`):** `gcc`/`musl-dev` are not installed, so omit `-race` inside the dev container (CI runs `-race` on every push and PR).

---

## 3. Running Postgres Integration & Migration Tests (Isolated DB)

Always run migration tests against a temporary database so you do not alter the live dev `documents` database.

### Bash / Linux / macOS

```sh
set -euo pipefail
TEST_DB=documents_migration_test
DSN="postgres://postgres:postgres@postgres:5432/${TEST_DB}?sslmode=disable"

# 1. Create a fresh temporary database
docker compose exec -T postgres psql -U postgres -d postgres \
  -c "DROP DATABASE IF EXISTS ${TEST_DB};" \
  -c "CREATE DATABASE ${TEST_DB};"

# 2. Verify migrate command runs cleanly twice (idempotency)
docker compose exec -T -e "DATABASE_URL=${DSN}" api go run ./cmd/migrate
docker compose exec -T -e "DATABASE_URL=${DSN}" api go run ./cmd/migrate

# 3. Run Postgres integration & migration tests
docker compose exec -T -e "DATABASE_URL=${DSN}" api go test -v -count=1 ./internal/adapter/postgres/...

# 4. Run the full suite against the test DB
docker compose exec -T -e "DATABASE_URL=${DSN}" api go test -count=1 ./...

# 5. Clean up
docker compose exec -T postgres psql -U postgres -d postgres \
  -c "DROP DATABASE IF EXISTS ${TEST_DB};"
```

### Windows PowerShell 5.1

```powershell
$testDb = "documents_migration_test"
$dsn = "postgres://postgres:postgres@postgres:5432/$testDb`?sslmode=disable"

docker compose exec -T postgres psql -U postgres -d postgres `
  -c "DROP DATABASE IF EXISTS $testDb;" `
  -c "CREATE DATABASE $testDb;"

docker compose exec -T -e "DATABASE_URL=$dsn" api go run ./cmd/migrate
docker compose exec -T -e "DATABASE_URL=$dsn" api go run ./cmd/migrate
docker compose exec -T -e "DATABASE_URL=$dsn" api go test -v -count=1 ./internal/adapter/postgres/...
docker compose exec -T -e "DATABASE_URL=$dsn" api go test -count=1 ./...

docker compose exec -T postgres psql -U postgres -d postgres `
  -c "DROP DATABASE IF EXISTS $testDb;"
```

### Running directly from your host machine

If you have Go 1.27+ installed locally and `postgres` is exposed on `127.0.0.1:5432`:

```sh
# Bash
DATABASE_URL="postgres://postgres:postgres@localhost:5432/documents_migration_test?sslmode=disable" \
  go test -race -v -count=1 ./...
```

```powershell
# PowerShell
$env:DATABASE_URL = "postgres://postgres:postgres@localhost:5432/documents_migration_test?sslmode=disable"
go test -v -count=1 ./...
Remove-Item Env:DATABASE_URL
```

---

## 4. What the Migration System & Tests Guarantee

`postgres.Migrate` (`internal/adapter/postgres/migrate.go`):
1. Acquires a session-level PostgreSQL advisory lock (`pg_advisory_lock`) on a dedicated connection so concurrent startups are serialized.
2. Creates `schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())` if it does not exist.
3. Applies each embedded `migrations/*.sql` file in sorted order inside its own transaction, skipping versions already recorded in `schema_migrations`.
4. Runs River's built-in `rivermigrate` (`DirectionUp`) under the same advisory lock.

`TestPostgresMigrationsIdempotencyAndConstraints` verifies:
- Running `postgres.Migrate` twice succeeds cleanly (idempotency).
- Every embedded `migrations/*.sql` file is recorded in `schema_migrations`.
- River migrations are recorded in `river_migration`.
- Redundant index `idx_document_line_items_org_doc` (dropped in `00003_drop_redundant_index.sql`) does not exist.
- `organizations.monthly_llm_budget_micros` defaults to `50000000`.
- `CHECK` constraints (`SQLSTATE 23514`):
  - `organizations.monthly_llm_budget_micros >= 0`
  - `documents.status IN ('pending', 'processing', 'needs_review', 'approved', 'failed')`
  - `documents.size_bytes > 0`
  - `documents.kind IN ('invoice', 'receipt', 'unknown')`
  - `document_line_items.position >= 0`
  - `document_usage_records.cost_micros >= 0`
- Composite tenant-scoped foreign keys (`SQLSTATE 23503`) block cross-org inserts into `document_line_items` and `document_usage_records`.
- `UNIQUE` constraints (`SQLSTATE 23505`):
  - `document_line_items (organization_id, document_id, position)`
  - `document_usage_records (organization_id, idempotency_key)`
- `ON DELETE CASCADE` removes child `document_line_items` and `document_usage_records` when a parent `documents` row is deleted.

### Useful manual DB inspection commands

```sh
# Open psql in the dev database
make shell-db

# Inspect applied app & River migrations
docker compose exec -T postgres psql -U postgres -d documents \
  -c "SELECT version, applied_at FROM schema_migrations ORDER BY version;" \
  -c "SELECT line, version FROM river_migration ORDER BY version;"

# List tables and indexes on a table
docker compose exec -T postgres psql -U postgres -d documents \
  -c "\dt" \
  -c "SELECT indexname FROM pg_indexes WHERE schemaname = 'public' AND tablename = 'document_line_items' ORDER BY indexname;"
```

---

## 5. Static Analysis, Lint & Security Checks

CI (`.github/workflows/ci-cd.yml`) runs these checks on pushes and pull requests to `main`:

| Check | Local command / `Makefile` target | CI step |
| --- | --- | --- |
| Vet | `make vet` / `go vet ./...` | `Lint & Test` |
| Lint | `make lint` / `golangci-lint run ./...` | `Lint & Test` (`golangci/golangci-lint-action@v10.0.0`, runs `v2.16.0`) |
| Tests | `make test` / `go test -race -count=1 ./...` | `Lint & Test` (Postgres 17 service container) |
| Go vulns | `make vuln` / `govulncheck ./...` | `Vulnerability Scan` |
| Image scan | `make docker-build` + Trivy | `Build & Push Image` (`aquasecurity/trivy-action@v0.36.0`) |

Run `vet`, `lint`, and `test` together locally:

```sh
make check
```

To run `golangci-lint` v2 via Docker without installing it locally:

```sh
docker run --rm -v "$(pwd):/app" -w /app golangci/golangci-lint:v2.16.0 golangci-lint run
```

---

## 6. Writing New Tests & Migrations

### Adding a migration
1. Add a sequentially numbered file under `migrations/`, e.g. `migrations/00004_description.sql`.
2. **Do not edit already-applied migration files** — add a new migration file instead.
3. Keep migrations backwards-compatible (add nullable columns first; drop old columns in a later release) so app rollbacks remain safe.
4. Use `IF NOT EXISTS` / `IF EXISTS` where practical so backfilling `schema_migrations` on existing databases succeeds cleanly.
5. Update `TestPostgresMigrationsIdempotencyAndConstraints` if you add new tables, defaults, constraints, or indexes.

### Adding a Postgres integration test
- Place it in `internal/adapter/postgres/` (package `postgres_test`).
- Guard with:
  ```go
  dsn := os.Getenv("DATABASE_URL")
  if dsn == "" {
      t.Skip("DATABASE_URL not set; skipping Postgres integration test")
  }
  ```
- Use unique UUIDs per test run and clean up created rows via `t.Cleanup(...)` so tests stay repeatable.
- Always close deferred resources while checking errors (`defer func() { _ = f.Close() }()`) so `golangci-lint` (`errcheck`) passes.

---

## 7. Troubleshooting

- **Postgres tests say `SKIP`:** `DATABASE_URL` is not set in your shell. Pass it explicitly or run against the Docker Postgres container (Section 3).
- **`air` did not reload after editing a file on Windows:** Docker Desktop bind mounts sometimes miss filesystem events. Run `docker compose exec -T api go run ./cmd/migrate` or `make restart` to apply changes.
- **`-race` fails inside `document-srv-api-1`:** `Dockerfile.dev` uses `golang:1.27-alpine` without `gcc`/`musl-dev`. Run without `-race` in the container, or run with `-race` locally on Linux/macOS or via CI.
- **`golangci-lint` says Go version mismatch:** This module targets Go `1.27.3`, which requires `golangci-lint` **v2** (and `golangci/golangci-lint-action@v10.0.0` in GitHub Actions).
- **Trivy action or GHCR tag failures in CI:**
  - `aquasecurity/trivy-action` tags require a leading `v` (currently `@v0.36.0`).
  - GHCR requires lowercase image names (`invoiceReciept-srv` must be lowercased in the workflow before build/push).
- **GitHub Actions check command:**
  ```sh
  gh run list --limit 5
  gh run view <RUN_ID> --log-failed
  ```
