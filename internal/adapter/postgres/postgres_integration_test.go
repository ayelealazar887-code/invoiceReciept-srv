package postgres_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"document-srv/internal/adapter/postgres"
	"document-srv/internal/domain"
	"document-srv/internal/service"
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
