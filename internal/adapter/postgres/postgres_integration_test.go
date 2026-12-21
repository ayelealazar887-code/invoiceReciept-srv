package postgres_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"document-srv/internal/adapter/postgres"
	"document-srv/internal/domain"
	"document-srv/internal/service"
	"document-srv/migrations"
)

func TestPostgresIntegrationOrgIsolationAndTransactionalEnqueue(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set; skipping Postgres integration test")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	if err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	orgA := uuid.New()
	orgB := uuid.New()
	for _, org := range []uuid.UUID{orgA, orgB} {
		if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, name) VALUES ($1, $2)`, org, "Test Org"); err != nil {
			t.Fatalf("insert org: %v", err)
		}
	}

	riverClient, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatalf("river client: %v", err)
	}
	repo := postgres.NewDocumentRepo(pool)
	tx := postgres.NewTxManager(pool)
	queue := postgres.NewRiverJobQueue(riverClient, 3)

	docID := domain.ID(uuid.NewString())
	now := time.Now().UTC()
	doc := &domain.Document{
		ID:               docID,
		OrganizationID:   domain.ID(orgA.String()),
		Status:           domain.StatusPending,
		Kind:             domain.KindUnknown,
		OriginalFilename: "test.pdf",
		ContentType:      "application/pdf",
		SizeBytes:        128,
		SHA256:           "0000000000000000000000000000000000000000000000000000000000000000",
		StorageKey:       "orgs/" + orgA.String() + "/documents/" + docID.String() + ".pdf",
		ValidationFlags:  []domain.ValidationFlag{},
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	err = tx.WithinTx(ctx, func(txCtx context.Context) error {
		if err := repo.Create(txCtx, doc); err != nil {
			return err
		}
		return queue.EnqueueExtraction(txCtx, service.ExtractJobArgs{
			OrganizationID: doc.OrganizationID,
			DocumentID:     doc.ID,
		})
	})
	if err != nil {
		t.Fatalf("transactional create+enqueue: %v", err)
	}

	// Org B cannot read Org A's document.
	if _, err := repo.GetByID(ctx, domain.ID(orgB.String()), docID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-org read, got %v", err)
	}

	// Org A reads it cleanly.
	got, err := repo.GetByID(ctx, domain.ID(orgA.String()), docID)
	if err != nil || got.ID != docID {
		t.Fatalf("expected doc for org A, got (%+v, %v)", got, err)
	}
}

func TestPostgresMigrationsIdempotencyAndConstraints(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set; skipping Postgres migration test")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	// Run Migrate twice to verify idempotency.
	if err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	if err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatalf("second migrate (idempotency): %v", err)
	}

	// Verify schema_migrations contains every embedded *.sql migration file.
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("read migrations fs: %v", err)
	}
	var expected []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			expected = append(expected, entry.Name())
		}
	}
	slices.Sort(expected)

	rows, err := pool.Query(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	var recorded []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			t.Fatalf("scan schema_migrations: %v", err)
		}
		recorded = append(recorded, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("schema_migrations rows err: %v", err)
	}
	if !slices.Equal(recorded, expected) {
		t.Fatalf("schema_migrations mismatch: got %v, want %v", recorded, expected)
	}

	// Verify redundant index was dropped.
	var idxExists bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'idx_document_line_items_org_doc'
		)
	`).Scan(&idxExists); err != nil {
		t.Fatalf("check redundant index: %v", err)
	}
	if idxExists {
		t.Fatal("expected redundant index idx_document_line_items_org_doc to be dropped")
	}

	// Verify River migrations were applied.
	var riverCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM river_migration`).Scan(&riverCount); err != nil {
		t.Fatalf("query river_migration: %v", err)
	}
	if riverCount == 0 {
		t.Fatal("expected river_migration rows to be present")
	}

	assertPGCode := func(name, wantCode string, err error) {
		t.Helper()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != wantCode {
			t.Fatalf("%s: expected SQLSTATE %s, got %v", name, wantCode, err)
		}
	}

	org1 := uuid.New()
	org2 := uuid.New()
	doc1 := uuid.New()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM documents WHERE organization_id IN ($1, $2)`, org1, org2)
		_, _ = pool.Exec(ctx, `DELETE FROM organizations WHERE id IN ($1, $2)`, org1, org2)
	})

	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, name) VALUES ($1, 'Org 1'), ($2, 'Org 2')`, org1, org2); err != nil {
		t.Fatalf("insert orgs: %v", err)
	}

	// Default monthly_llm_budget_micros = 50000000.
	var budget int64
	if err := pool.QueryRow(ctx, `SELECT monthly_llm_budget_micros FROM organizations WHERE id = $1`, org1).Scan(&budget); err != nil {
		t.Fatalf("query org budget: %v", err)
	}
	if budget != 50000000 {
		t.Fatalf("expected default budget 50000000, got %d", budget)
	}

	// CHECK constraints (SQLSTATE 23514).
	_, err = pool.Exec(ctx, `INSERT INTO organizations (id, name, monthly_llm_budget_micros) VALUES ($1, 'Bad', -1)`, uuid.New())
	assertPGCode("negative monthly_llm_budget_micros", "23514", err)

	_, err = pool.Exec(ctx, `
		INSERT INTO documents (id, organization_id, status, original_filename, content_type, size_bytes, sha256, storage_key)
		VALUES ($1, $2, 'bogus', 'a.pdf', 'application/pdf', 10, repeat('a', 64), 'k1')`, doc1, org1)
	assertPGCode("invalid documents.status", "23514", err)

	_, err = pool.Exec(ctx, `
		INSERT INTO documents (id, organization_id, status, original_filename, content_type, size_bytes, sha256, storage_key)
		VALUES ($1, $2, 'pending', 'a.pdf', 'application/pdf', 0, repeat('a', 64), 'k1')`, doc1, org1)
	assertPGCode("zero documents.size_bytes", "23514", err)

	_, err = pool.Exec(ctx, `
		INSERT INTO documents (id, organization_id, status, kind, original_filename, content_type, size_bytes, sha256, storage_key)
		VALUES ($1, $2, 'pending', 'contract', 'a.pdf', 'application/pdf', 10, repeat('a', 64), 'k1')`, doc1, org1)
	assertPGCode("invalid documents.kind", "23514", err)

	if _, err := pool.Exec(ctx, `
		INSERT INTO documents (id, organization_id, status, original_filename, content_type, size_bytes, sha256, storage_key)
		VALUES ($1, $2, 'pending', 'a.pdf', 'application/pdf', 100, repeat('a', 64), 'k1')`, doc1, org1); err != nil {
		t.Fatalf("insert valid doc: %v", err)
	}

	// Composite tenant-scoped FK (SQLSTATE 23503) & CHECK/UNIQUE on document_line_items.
	_, err = pool.Exec(ctx, `INSERT INTO document_line_items (id, organization_id, document_id, position) VALUES ($1, $2, $3, 0)`, uuid.New(), org2, doc1)
	assertPGCode("cross-org line item FK", "23503", err)

	_, err = pool.Exec(ctx, `INSERT INTO document_line_items (id, organization_id, document_id, position) VALUES ($1, $2, $3, -1)`, uuid.New(), org1, doc1)
	assertPGCode("negative line item position", "23514", err)

	if _, err := pool.Exec(ctx, `INSERT INTO document_line_items (id, organization_id, document_id, position) VALUES ($1, $2, $3, 0)`, uuid.New(), org1, doc1); err != nil {
		t.Fatalf("insert valid line item: %v", err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO document_line_items (id, organization_id, document_id, position) VALUES ($1, $2, $3, 0)`, uuid.New(), org1, doc1)
	assertPGCode("duplicate line item position", "23505", err)

	// Composite tenant-scoped FK & UNIQUE/CHECK on document_usage_records.
	_, err = pool.Exec(ctx, `
		INSERT INTO document_usage_records (id, organization_id, document_id, idempotency_key, provider, model, prompt_tokens, completion_tokens, total_tokens, cost_micros, latency_ms, status)
		VALUES ($1, $2, $3, 'idem-1', 'fake', 'm1', 1, 1, 2, 10, 5, 'succeeded')`, uuid.New(), org2, doc1)
	assertPGCode("cross-org usage record FK", "23503", err)

	if _, err := pool.Exec(ctx, `
		INSERT INTO document_usage_records (id, organization_id, document_id, idempotency_key, provider, model, prompt_tokens, completion_tokens, total_tokens, cost_micros, latency_ms, status)
		VALUES ($1, $2, $3, 'idem-1', 'fake', 'm1', 1, 1, 2, 10, 5, 'succeeded')`, uuid.New(), org1, doc1); err != nil {
		t.Fatalf("insert valid usage record: %v", err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO document_usage_records (id, organization_id, document_id, idempotency_key, provider, model, prompt_tokens, completion_tokens, total_tokens, cost_micros, latency_ms, status)
		VALUES ($1, $2, $3, 'idem-1', 'fake', 'm1', 1, 1, 2, 10, 5, 'succeeded')`, uuid.New(), org1, doc1)
	assertPGCode("duplicate usage idempotency_key", "23505", err)

	_, err = pool.Exec(ctx, `
		INSERT INTO document_usage_records (id, organization_id, document_id, idempotency_key, provider, model, prompt_tokens, completion_tokens, total_tokens, cost_micros, latency_ms, status)
		VALUES ($1, $2, $3, 'idem-2', 'fake', 'm1', 1, 1, 2, -1, 5, 'succeeded')`, uuid.New(), org1, doc1)
	assertPGCode("negative usage cost_micros", "23514", err)

	// ON DELETE CASCADE from documents -> line_items & usage_records.
	if _, err := pool.Exec(ctx, `DELETE FROM documents WHERE id = $1`, doc1); err != nil {
		t.Fatalf("delete doc: %v", err)
	}
	var lineItemCount, usageCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM document_line_items WHERE document_id = $1`, doc1).Scan(&lineItemCount); err != nil {
		t.Fatalf("count line items: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM document_usage_records WHERE document_id = $1`, doc1).Scan(&usageCount); err != nil {
		t.Fatalf("count usage records: %v", err)
	}
	if lineItemCount != 0 || usageCount != 0 {
		t.Fatalf("expected cascade delete (0, 0), got (%d, %d)", lineItemCount, usageCount)
	}
}
