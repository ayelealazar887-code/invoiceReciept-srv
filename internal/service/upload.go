package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"

	"document-srv/internal/domain"
)

type UploadInput struct {
	OrganizationID domain.ID
	Filename       string
	SizeBytes      int64
	Content        io.Reader
}

type UploadService struct {
	tx      TxRunner
	docs    DocumentRepository
	store   ObjectStore
	queue   JobQueue
	newID   IDGenerator
	now     Clock
	logger  *slog.Logger
	maxSize int64
}

func NewUploadService(
	tx TxRunner,
	docs DocumentRepository,
	store ObjectStore,
	queue JobQueue,
	newID IDGenerator,
	now Clock,
	logger *slog.Logger,
) *UploadService {
	if logger == nil {
		logger = slog.Default()
	}
	return &UploadService{
		tx:      tx,
		docs:    docs,
		store:   store,
		queue:   queue,
		newID:   newID,
		now:     now,
		logger:  logger,
		maxSize: domain.MaxUploadSizeBytes,
	}
}

// Upload validates type and size from actual file bytes, stores the blob,
// and atomically creates a pending document and enqueues its extraction job.
func (s *UploadService) Upload(ctx context.Context, in UploadInput) (*domain.Document, error) {
	if in.OrganizationID.IsEmpty() {
		return nil, domain.ErrMissingOrgID
	}
	if in.Content == nil {
		return nil, fmt.Errorf("%w: missing file content", domain.ErrInvalidInput)
	}
	cleanName := filepath.Base(strings.TrimSpace(in.Filename))
	if cleanName == "" || cleanName == "." || cleanName == string(filepath.Separator) {
		return nil, fmt.Errorf("%w: invalid filename", domain.ErrInvalidInput)
	}

	// Read up to maxSize+1 to enforce the size cap regardless of client-declared Content-Length.
	limited := io.LimitReader(in.Content, s.maxSize+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read upload: %w", err)
	}
	actualSize := int64(len(data))
	if actualSize > s.maxSize {
		return nil, fmt.Errorf("%w: exceeds %d bytes", domain.ErrFileTooLarge, s.maxSize)
	}

	sniffLen := min(len(data), 512)
	contentType, err := domain.ValidateUpload(cleanName, actualSize, data[:sniffLen])
	if err != nil {
		return nil, err
	}

	sum := sha256.Sum256(data)
	sumHex := hex.EncodeToString(sum[:])

	docID := s.newID()
	storageKey := buildStorageKey(in.OrganizationID, docID, cleanName)
	ts := s.now().UTC()

	doc := &domain.Document{
		ID:               docID,
		OrganizationID:   in.OrganizationID,
		Status:           domain.StatusPending,
		Kind:             domain.KindUnknown,
		OriginalFilename: cleanName,
		ContentType:      contentType,
		SizeBytes:        actualSize,
		SHA256:           sumHex,
		StorageKey:       storageKey,
		ValidationFlags:  []domain.ValidationFlag{},
		CreatedAt:        ts,
		UpdatedAt:        ts,
	}

	if err := s.store.Put(ctx, storageKey, contentType, bytes.NewReader(data), actualSize); err != nil {
		return nil, fmt.Errorf("store uploaded file: %w", err)
	}

	err = s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		if err := s.docs.Create(txCtx, doc); err != nil {
			return fmt.Errorf("create document: %w", err)
		}
		if err := s.queue.EnqueueExtraction(txCtx, ExtractJobArgs{
			OrganizationID: doc.OrganizationID,
			DocumentID:     doc.ID,
		}); err != nil {
			return fmt.Errorf("enqueue extraction job: %w", err)
		}
		return nil
	})
	if err != nil {
		// Best-effort cleanup so we don't leave an orphaned object in storage.
		if delErr := s.store.Delete(ctx, storageKey); delErr != nil {
			s.logger.WarnContext(ctx, "failed to clean up orphaned object after tx rollback",
				"storage_key", storageKey,
				"org_id", in.OrganizationID,
				"error", delErr,
			)
		}
		return nil, err
	}

	s.logger.InfoContext(ctx, "document uploaded",
		"org_id", doc.OrganizationID,
		"document_id", doc.ID,
		"content_type", doc.ContentType,
		"size_bytes", doc.SizeBytes,
	)
	return doc, nil
}

func buildStorageKey(orgID, docID domain.ID, filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	return fmt.Sprintf("orgs/%s/documents/%s%s", orgID, docID, ext)
}
