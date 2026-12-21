package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"document-srv/internal/domain"
)

type DownloadURLResult struct {
	URL       string
	ExpiresAt time.Time
}

type DocumentWithUsage struct {
	Document *domain.Document
	Usage    domain.UsageTotals
}

type ReviewUpdateInput struct {
	OrganizationID domain.ID
	DocumentID     domain.ID
	Reviewer       string
	Fields         domain.ExtractedFields
}

type ApproveInput struct {
	OrganizationID      domain.ID
	DocumentID          domain.ID
	Reviewer            string
	AcknowledgeWarnings bool
}

type ReviewService struct {
	docs       DocumentRepository
	usage      UsageRepository
	store      ObjectStore
	presignTTL time.Duration
	newID      IDGenerator
	now        Clock
}

func NewReviewService(docs DocumentRepository, usage UsageRepository, store ObjectStore, presignTTL time.Duration, newID IDGenerator, now Clock) *ReviewService {
	if presignTTL <= 0 {
		presignTTL = 5 * time.Minute
	}
	return &ReviewService{
		docs:       docs,
		usage:      usage,
		store:      store,
		presignTTL: presignTTL,
		newID:      newID,
		now:        now,
	}
}

// DownloadURL returns a short-lived signed link for the document's private bucket object.
func (s *ReviewService) DownloadURL(ctx context.Context, orgID, docID domain.ID) (DownloadURLResult, error) {
	if orgID.IsEmpty() {
		return DownloadURLResult{}, domain.ErrMissingOrgID
	}
	if s.store == nil {
		return DownloadURLResult{}, fmt.Errorf("object store not configured")
	}
	doc, err := s.docs.GetByID(ctx, orgID, docID)
	if err != nil {
		return DownloadURLResult{}, err
	}
	urlStr, err := s.store.PresignGet(ctx, doc.StorageKey, s.presignTTL)
	if err != nil {
		return DownloadURLResult{}, fmt.Errorf("presign download url: %w", err)
	}
	return DownloadURLResult{
		URL:       urlStr,
		ExpiresAt: s.now().UTC().Add(s.presignTTL),
	}, nil
}

func (s *ReviewService) Get(ctx context.Context, orgID, docID domain.ID) (*DocumentWithUsage, error) {
	if orgID.IsEmpty() {
		return nil, domain.ErrMissingOrgID
	}
	doc, err := s.docs.GetByID(ctx, orgID, docID)
	if err != nil {
		return nil, err
	}
	totals, err := s.usage.TotalsByDocument(ctx, orgID, docID)
	if err != nil {
		return nil, fmt.Errorf("load usage totals: %w", err)
	}
	return &DocumentWithUsage{Document: doc, Usage: totals}, nil
}

func (s *ReviewService) List(ctx context.Context, orgID domain.ID, filter ListFilter) ([]*domain.Document, error) {
	if orgID.IsEmpty() {
		return nil, domain.ErrMissingOrgID
	}
	if filter.Limit <= 0 || filter.Limit > 100 {
		filter.Limit = 50
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	return s.docs.List(ctx, orgID, filter)
}

func (s *ReviewService) Update(ctx context.Context, in ReviewUpdateInput) (*domain.Document, error) {
	if in.OrganizationID.IsEmpty() {
		return nil, domain.ErrMissingOrgID
	}
	doc, err := s.docs.GetByID(ctx, in.OrganizationID, in.DocumentID)
	if err != nil {
		return nil, err
	}
	if doc.Status != domain.StatusNeedsReview {
		return nil, fmt.Errorf("%w: can only edit documents in needs_review (current: %s)", domain.ErrInvalidTransition, doc.Status)
	}

	doc.ApplyFields(in.Fields)
	for i := range doc.LineItems {
		if doc.LineItems[i].ID.IsEmpty() {
			doc.LineItems[i].ID = s.newID()
		}
	}
	ts := s.now().UTC()
	if rev := strings.TrimSpace(in.Reviewer); rev != "" {
		doc.ReviewedBy = &rev
	}
	doc.ReviewedAt = &ts
	doc.UpdatedAt = ts

	if err := s.docs.UpdateReview(ctx, doc); err != nil {
		return nil, fmt.Errorf("update review: %w", err)
	}
	return doc, nil
}

func (s *ReviewService) Approve(ctx context.Context, in ApproveInput) (*domain.Document, error) {
	if in.OrganizationID.IsEmpty() {
		return nil, domain.ErrMissingOrgID
	}
	doc, err := s.docs.GetByID(ctx, in.OrganizationID, in.DocumentID)
	if err != nil {
		return nil, err
	}
	if err := doc.Approve(in.Reviewer, s.now(), in.AcknowledgeWarnings); err != nil {
		return nil, err
	}
	if err := s.docs.UpdateReview(ctx, doc); err != nil {
		return nil, fmt.Errorf("approve document: %w", err)
	}
	return doc, nil
}
