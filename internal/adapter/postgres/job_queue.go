package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"document-srv/internal/domain"
	"document-srv/internal/service"
)

const ExtractDocumentJobKind = "extract_document"

// RiverExtractArgs wraps the extraction payload as a River job kind.
type RiverExtractArgs struct {
	OrganizationID domain.ID `json:"organization_id"`
	DocumentID     domain.ID `json:"document_id"`
}

func (RiverExtractArgs) Kind() string { return ExtractDocumentJobKind }

// RiverJobQueue implements service.JobQueue using River's transactional enqueue (InsertTx).
type RiverJobQueue struct {
	client      *river.Client[pgx.Tx]
	maxAttempts int
}

func NewRiverJobQueue(client *river.Client[pgx.Tx], maxAttempts int) *RiverJobQueue {
	if maxAttempts < 1 {
		maxAttempts = 3
	}
	return &RiverJobQueue{
		client:      client,
		maxAttempts: maxAttempts,
	}
}

func (q *RiverJobQueue) EnqueueExtraction(ctx context.Context, args service.ExtractJobArgs) error {
	jobArgs := RiverExtractArgs{
		OrganizationID: args.OrganizationID,
		DocumentID:     args.DocumentID,
	}
	opts := &river.InsertOpts{
		MaxAttempts: q.maxAttempts,
		UniqueOpts: river.UniqueOpts{
			ByArgs: true,
		},
	}

	if tx, ok := TxFromContext(ctx); ok {
		if _, err := q.client.InsertTx(ctx, tx, jobArgs, opts); err != nil {
			return fmt.Errorf("river insert tx: %w", err)
		}
		return nil
	}
	if _, err := q.client.Insert(ctx, jobArgs, opts); err != nil {
		return fmt.Errorf("river insert: %w", err)
	}
	return nil
}
