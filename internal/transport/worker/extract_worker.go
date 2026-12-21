package worker

import (
	"context"
	"errors"
	"fmt"

	"github.com/riverqueue/river"

	"document-srv/internal/adapter/postgres"
	"document-srv/internal/domain"
	"document-srv/internal/service"
)

// ExtractWorker adapts River jobs to service.ProcessService without business logic.
type ExtractWorker struct {
	river.WorkerDefaults[postgres.RiverExtractArgs]
	processor *service.ProcessService
	reporter  service.ErrorReporter
}

func NewExtractWorker(processor *service.ProcessService, reporter service.ErrorReporter) *ExtractWorker {
	return &ExtractWorker{processor: processor, reporter: reporter}
}

func (w *ExtractWorker) Work(ctx context.Context, job *river.Job[postgres.RiverExtractArgs]) error {
	err := w.processor.Process(ctx, service.ProcessInput{
		OrganizationID: job.Args.OrganizationID,
		DocumentID:     job.Args.DocumentID,
		IdempotencyKey: fmt.Sprintf("river:%d:attempt:%d", job.ID, job.Attempt),
		Attempt:        job.Attempt,
		MaxAttempts:    job.MaxAttempts,
	})
	if err != nil {
		if w.reporter != nil {
			w.reporter.Report(ctx, err, map[string]any{
				"org_id":      job.Args.OrganizationID,
				"document_id": job.Args.DocumentID,
				"job_id":      job.ID,
				"attempt":     job.Attempt,
			})
		}
		// Never burn retries when an organization has hit its monthly LLM budget.
		if errors.Is(err, domain.ErrBudgetExceeded) {
			return river.JobCancel(err)
		}
	}
	return err
}
