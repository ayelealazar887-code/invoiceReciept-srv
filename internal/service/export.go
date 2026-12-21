package service

import (
	"context"
	"fmt"
	"io"

	"document-srv/internal/domain"
)

type ExportInput struct {
	OrganizationID domain.ID
	Format         ExportFormat
	DocumentIDs    []domain.ID
}

type ExportMetadata struct {
	ContentType string
	Filename    string
}

type ExportService struct {
	docs      DocumentRepository
	exporters map[ExportFormat]Exporter
}

func NewExportService(docs DocumentRepository, exporters ...Exporter) *ExportService {
	reg := make(map[ExportFormat]Exporter, len(exporters))
	for _, e := range exporters {
		reg[e.Format()] = e
	}
	return &ExportService{docs: docs, exporters: reg}
}

// Export writes approved documents for the organization to w in the requested format.
func (s *ExportService) Export(ctx context.Context, in ExportInput, w io.Writer) (ExportMetadata, error) {
	if in.OrganizationID.IsEmpty() {
		return ExportMetadata{}, domain.ErrMissingOrgID
	}
	exp, ok := s.exporters[in.Format]
	if !ok {
		return ExportMetadata{}, fmt.Errorf("%w: unsupported export format %q", domain.ErrInvalidInput, in.Format)
	}

	approved := domain.StatusApproved
	docs, err := s.docs.ListForExport(ctx, in.OrganizationID, ExportFilter{
		Status:      &approved,
		DocumentIDs: in.DocumentIDs,
	})
	if err != nil {
		return ExportMetadata{}, fmt.Errorf("list documents for export: %w", err)
	}

	if err := exp.Write(ctx, docs, w); err != nil {
		return ExportMetadata{}, fmt.Errorf("render export: %w", err)
	}
	return ExportMetadata{
		ContentType: exp.ContentType(),
		Filename:    "documents." + exp.FileExtension(),
	}, nil
}
