package service_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"document-srv/internal/adapter/export"
	"document-srv/internal/adapter/llm"
	"document-srv/internal/adapter/storage"
	"document-srv/internal/domain"
	"document-srv/internal/service"
	httptransport "document-srv/internal/transport/http"
)

// In-memory test doubles for repository, tx, and job queue.

type noopTx struct{}

func (noopTx) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

type memQueue struct {
	mu   sync.Mutex
	jobs []service.ExtractJobArgs
}

func (q *memQueue) EnqueueExtraction(_ context.Context, args service.ExtractJobArgs) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = append(q.jobs, args)
	return nil
}

type memRepo struct {
	mu           sync.RWMutex
	docs         map[string]*domain.Document // key: orgID + ":" + docID
	usage        []*domain.UsageRecord
	seenKey      map[string]bool
	budgetMicros map[domain.ID]int64
}

func newMemRepo() *memRepo {
	return &memRepo{
		docs:         make(map[string]*domain.Document),
		seenKey:      make(map[string]bool),
		budgetMicros: make(map[domain.ID]int64),
	}
}

func docKey(orgID, docID domain.ID) string { return string(orgID) + ":" + string(docID) }

func cloneDoc(d *domain.Document) *domain.Document {
	cp := *d
	cp.LineItems = append([]domain.LineItem(nil), d.LineItems...)
	cp.ValidationFlags = append([]domain.ValidationFlag(nil), d.ValidationFlags...)
	return &cp
}

func (r *memRepo) Create(_ context.Context, doc *domain.Document) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.docs[docKey(doc.OrganizationID, doc.ID)] = cloneDoc(doc)
	return nil
}

func (r *memRepo) GetByID(_ context.Context, orgID, docID domain.ID) (*domain.Document, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.docs[docKey(orgID, docID)]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return cloneDoc(d), nil
}

func (r *memRepo) List(_ context.Context, orgID domain.ID, filter service.ListFilter) ([]*domain.Document, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*domain.Document
	for _, d := range r.docs {
		if d.OrganizationID != orgID {
			continue
		}
		if filter.Status != nil && d.Status != *filter.Status {
			continue
		}
		out = append(out, cloneDoc(d))
	}
	return out, nil
}

func (r *memRepo) UpdateStatus(_ context.Context, orgID, docID domain.ID, from []domain.DocumentStatus, to domain.DocumentStatus, failureReason *string, attemptCount int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.docs[docKey(orgID, docID)]
	if !ok {
		return domain.ErrNotFound
	}
	allowed := false
	for _, f := range from {
		if d.Status == f {
			allowed = true
			break
		}
	}
	if !allowed {
		return domain.ErrInvalidTransition
	}
	d.Status = to
	d.FailureReason = failureReason
	d.AttemptCount = attemptCount
	return nil
}

func (r *memRepo) SaveExtraction(_ context.Context, doc *domain.Document) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.docs[docKey(doc.OrganizationID, doc.ID)]
	if !ok {
		return domain.ErrNotFound
	}
	if cur.Status == domain.StatusNeedsReview || cur.Status == domain.StatusApproved {
		return domain.ErrInvalidTransition
	}
	r.docs[docKey(doc.OrganizationID, doc.ID)] = cloneDoc(doc)
	return nil
}

func (r *memRepo) UpdateReview(_ context.Context, doc *domain.Document) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.docs[docKey(doc.OrganizationID, doc.ID)]
	if !ok {
		return domain.ErrNotFound
	}
	if cur.Status != domain.StatusNeedsReview {
		return domain.ErrInvalidTransition
	}
	r.docs[docKey(doc.OrganizationID, doc.ID)] = cloneDoc(doc)
	return nil
}

func (r *memRepo) ListForExport(_ context.Context, orgID domain.ID, filter service.ExportFilter) ([]*domain.Document, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*domain.Document
	for _, d := range r.docs {
		if d.OrganizationID != orgID {
			continue
		}
		if filter.Status != nil && d.Status != *filter.Status {
			continue
		}
		out = append(out, cloneDoc(d))
	}
	return out, nil
}

func (r *memRepo) Record(_ context.Context, rec *domain.UsageRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := string(rec.OrganizationID) + ":" + rec.IdempotencyKey
	if r.seenKey[key] {
		return nil
	}
	r.seenKey[key] = true
	cp := *rec
	r.usage = append(r.usage, &cp)
	return nil
}

func (r *memRepo) TotalsByDocument(_ context.Context, orgID, docID domain.ID) (domain.UsageTotals, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var totals domain.UsageTotals
	totals.CostCurrency = "USD"
	for _, u := range r.usage {
		if u.OrganizationID == orgID && u.DocumentID == docID {
			totals.PromptTokens += u.PromptTokens
			totals.CompletionTokens += u.CompletionTokens
			totals.TotalTokens += u.TotalTokens
			totals.CostMicros += u.CostMicros
			totals.CostCurrency = u.CostCurrency
			totals.AttemptCount++
		}
	}
	return totals, nil
}

func (r *memRepo) MonthlyBudget(_ context.Context, orgID domain.ID, monthStart, monthEnd time.Time) (service.BudgetStatus, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	budget := r.budgetMicros[orgID]
	if budget == 0 {
		budget = 50_000_000 // $50 default
	}
	var spent int64
	for _, u := range r.usage {
		if u.OrganizationID == orgID && !u.CreatedAt.Before(monthStart) && u.CreatedAt.Before(monthEnd) {
			spent += u.CostMicros
		}
	}
	return service.BudgetStatus{BudgetMicros: budget, SpentMicros: spent}, nil
}

func TestVerticalSliceUploadToExport(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := newMemRepo()
	store := storage.NewMemoryStore()
	queue := &memQueue{}

	validator, err := llm.NewSchemaValidator(llm.ExtractionJSONSchema)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}

	pdfBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "sample_invoice.pdf"))
	if err != nil {
		t.Fatalf("read sample pdf: %v", err)
	}
	mismatchJSON, err := os.ReadFile(filepath.Join("..", "..", "testdata", "expected", "mismatched_receipt.json"))
	if err != nil {
		t.Fatalf("read mismatched fixture: %v", err)
	}

	// Fake LLM returns a receipt with a deliberate total mismatch (1000 + 200 != 1300).
	fakeLLM := llm.NewFakeExtractor(validator, llm.FakeResponse{
		RawJSON:          mismatchJSON,
		PromptTokens:     500,
		CompletionTokens: 150,
		CostMicros:       2100,
		CostCurrency:     "USD",
	})

	idSeq := 0
	newID := func() domain.ID {
		idSeq++
		return domain.ID(fmt.Sprintf("00000000-0000-4000-8000-%012d", idSeq))
	}
	now := func() time.Time { return time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC) }

	uploadSvc := service.NewUploadService(noopTx{}, repo, store, queue, newID, now, logger)
	processSvc := service.NewProcessService(noopTx{}, repo, repo, store, fakeLLM, llm.ExtractionJSONSchema, newID, now, logger)
	reviewSvc := service.NewReviewService(repo, repo, store, 5*time.Minute, newID, now)
	exportSvc := service.NewExportService(repo, export.NewCSVExporter(), export.NewXLSXExporter())

	router := httptransport.NewRouterWithOptions(httptransport.NewHandlers(uploadSvc, reviewSvc, exportSvc), httptransport.RouterOptions{
		Logger:      logger,
		RateLimiter: httptransport.NewRateLimiter(100, 100),
		ReadyCheck:  func(context.Context) error { return nil },
	})
	const orgA = "11111111-1111-4111-8111-111111111111"
	const orgB = "22222222-2222-4222-8222-222222222222"

	// 1. Upload sample_invoice.pdf via HTTP
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "sample_invoice.pdf")
	_, _ = fw.Write(pdfBytes)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/documents", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set(httptransport.OrgIDHeader, orgA)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("upload status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var uploaded map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &uploaded)
	docID := domain.ID(uploaded["id"].(string))
	if uploaded["status"] != "pending" {
		t.Fatalf("expected pending, got %v", uploaded["status"])
	}
	if len(queue.jobs) != 1 || queue.jobs[0].DocumentID != docID {
		t.Fatalf("expected 1 enqueued job for %s, got %+v", docID, queue.jobs)
	}

	// 2. Worker processes job twice -> idempotent: LLM called once, usage recorded once.
	job := queue.jobs[0]
	for attempt := 1; attempt <= 2; attempt++ {
		err := processSvc.Process(context.Background(), service.ProcessInput{
			OrganizationID: job.OrganizationID,
			DocumentID:     job.DocumentID,
			IdempotencyKey: fmt.Sprintf("job:1:attempt:%d", attempt),
			Attempt:        attempt,
			MaxAttempts:    3,
		})
		if err != nil {
			t.Fatalf("process attempt %d: %v", attempt, err)
		}
	}
	if fakeLLM.Calls() != 1 {
		t.Fatalf("expected idempotent single LLM call, got %d", fakeLLM.Calls())
	}

	// 3. Tenant isolation: Org B cannot read Org A's document.
	req = httptest.NewRequest(http.MethodGet, "/v1/documents/"+docID.String(), nil)
	req.Header.Set(httptransport.OrgIDHeader, orgB)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-org access, got %d", rec.Code)
	}

	// 4. Org A inspects extracted document: needs_review, TOTAL_MISMATCH flag, usage recorded.
	req = httptest.NewRequest(http.MethodGet, "/v1/documents/"+docID.String(), nil)
	req.Header.Set(httptransport.OrgIDHeader, orgA)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var fetched struct {
		Status          string                  `json:"status"`
		ValidationFlags []domain.ValidationFlag `json:"validation_flags"`
		Usage           struct {
			TotalTokens  int   `json:"total_tokens"`
			CostMicros   int64 `json:"cost_micros"`
			AttemptCount int   `json:"attempt_count"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &fetched)
	if fetched.Status != "needs_review" {
		t.Fatalf("status = %s, want needs_review", fetched.Status)
	}
	if len(fetched.ValidationFlags) == 0 || fetched.ValidationFlags[0].Code != "TOTAL_MISMATCH" {
		t.Fatalf("expected TOTAL_MISMATCH flag, got %+v", fetched.ValidationFlags)
	}
	if fetched.Usage.TotalTokens != 650 || fetched.Usage.CostMicros != 2100 || fetched.Usage.AttemptCount != 1 {
		t.Fatalf("unexpected usage: %+v", fetched.Usage)
	}

	// 5. Approving with unresolved TOTAL_MISMATCH fails (409).
	req = httptest.NewRequest(http.MethodPost, "/v1/documents/"+docID.String()+"/approve", bytes.NewBufferString(`{}`))
	req.Header.Set(httptransport.OrgIDHeader, orgA)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 approving with mismatch, got %d", rec.Code)
	}

	// 6. User corrects total_minor to 1200 -> clears error flag.
	updateBody := `{
		"kind": "receipt",
		"currency": "EUR",
		"vendor_name": "City Espresso Bar",
		"vendor_tax_id": null,
		"invoice_number": "RCP-8842",
		"issue_date": "2026-12-10",
		"due_date": null,
		"subtotal_minor": 1000,
		"tax_minor": 200,
		"discount_minor": 0,
		"total_minor": 1200,
		"line_items": [
			{"description": "Latte", "quantity": "2", "unit_price_minor": 500, "tax_minor": 200, "amount_minor": 1000}
		]
	}`
	req = httptest.NewRequest(http.MethodPut, "/v1/documents/"+docID.String(), bytes.NewBufferString(updateBody))
	req.Header.Set(httptransport.OrgIDHeader, orgA)
	req.Header.Set(httptransport.ReviewerHeader, "alice")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 7. Approve now succeeds.
	req = httptest.NewRequest(http.MethodPost, "/v1/documents/"+docID.String()+"/approve", bytes.NewBufferString(`{}`))
	req.Header.Set(httptransport.OrgIDHeader, orgA)
	req.Header.Set(httptransport.ReviewerHeader, "alice")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 8. Export CSV for Org A contains corrected 12.00 EUR row; Org B gets empty CSV (header only).
	req = httptest.NewRequest(http.MethodGet, "/v1/documents/export?format=csv", nil)
	req.Header.Set(httptransport.OrgIDHeader, orgA)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("csv export status = %d", rec.Code)
	}
	csvRows, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil || len(csvRows) != 2 {
		t.Fatalf("expected 2 CSV rows, got %d (err=%v)", len(csvRows), err)
	}
	if csvRows[1][8] != "EUR" || csvRows[1][12] != "12.00" || csvRows[1][16] != "1200" {
		t.Fatalf("unexpected exported row: %+v", csvRows[1])
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/documents/export?format=csv", nil)
	req.Header.Set(httptransport.OrgIDHeader, orgB)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	orgBRows, _ := csv.NewReader(rec.Body).ReadAll()
	if len(orgBRows) != 1 {
		t.Fatalf("expected header-only CSV for Org B, got %d rows", len(orgBRows))
	}

	// 9. Export XLSX for Org A produces valid workbook with Documents & Line Items sheets.
	req = httptest.NewRequest(http.MethodGet, "/v1/documents/export?format=xlsx", nil)
	req.Header.Set(httptransport.OrgIDHeader, orgA)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("xlsx export status = %d", rec.Code)
	}
	wb, err := excelize.OpenReader(rec.Body)
	if err != nil {
		t.Fatalf("open exported xlsx: %v", err)
	}
	defer func() { _ = wb.Close() }()
	sheetRows, err := wb.GetRows("Documents")
	if err != nil || len(sheetRows) != 2 {
		t.Fatalf("expected 2 Documents rows in xlsx, got %d (err=%v)", len(sheetRows), err)
	}

	// 10. Short-lived download link works for Org A, denied for Org B.
	req = httptest.NewRequest(http.MethodGet, "/v1/documents/"+docID.String()+"/download-url", nil)
	req.Header.Set(httptransport.OrgIDHeader, orgA)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("download-url status = %d, body = %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/v1/documents/"+docID.String()+"/download-url", nil)
	req.Header.Set(httptransport.OrgIDHeader, orgB)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-org download-url, got %d", rec.Code)
	}

	// 11. Readiness endpoint & security headers.
	req = httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz status = %d", rec.Code)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing X-Content-Type-Options header")
	}
}

func TestMonthlyLLMBudgetExceededBlocksExtraction(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := newMemRepo()
	repo.budgetMicros["org-budget"] = 1000
	store := storage.NewMemoryStore()
	queue := &memQueue{}
	fakeLLM := llm.NewFakeExtractor(nil, llm.FakeResponse{})

	now := func() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC) }
	idSeq := 0
	newID := func() domain.ID {
		idSeq++
		return domain.ID(fmt.Sprintf("b-%d", idSeq))
	}

	// Seed prior spend this month equal to the cap.
	_ = repo.Record(context.Background(), &domain.UsageRecord{
		ID:             "prior-1",
		OrganizationID: "org-budget",
		DocumentID:     "old-doc",
		IdempotencyKey: "k-1",
		CostMicros:     1000,
		CostCurrency:   "USD",
		CreatedAt:      now().Add(-24 * time.Hour),
	})

	uploadSvc := service.NewUploadService(noopTx{}, repo, store, queue, newID, now, logger)
	processSvc := service.NewProcessService(noopTx{}, repo, repo, store, fakeLLM, llm.ExtractionJSONSchema, newID, now, logger)

	doc, err := uploadSvc.Upload(context.Background(), service.UploadInput{
		OrganizationID: "org-budget",
		Filename:       "inv.pdf",
		Content:        bytes.NewReader([]byte("%PDF-1.4 test")),
	})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	err = processSvc.Process(context.Background(), service.ProcessInput{
		OrganizationID: "org-budget",
		DocumentID:     doc.ID,
		Attempt:        1,
		MaxAttempts:    3,
	})
	if !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}
	if fakeLLM.Calls() != 0 {
		t.Fatalf("LLM must not be called when budget is exceeded, got %d calls", fakeLLM.Calls())
	}
	after, _ := repo.GetByID(context.Background(), "org-budget", doc.ID)
	if after.Status != domain.StatusFailed {
		t.Fatalf("expected failed status, got %s", after.Status)
	}
}

func TestProcessMarksFailedAfterMaxAttempts(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := newMemRepo()
	store := storage.NewMemoryStore()
	queue := &memQueue{}

	fakeLLM := llm.NewFakeExtractor(nil, llm.FakeResponse{
		Err:              errors.New("upstream timeout"),
		PromptTokens:     50,
		CompletionTokens: 0,
		CostMicros:       100,
	})
	idSeq := 0
	newID := func() domain.ID {
		idSeq++
		return domain.ID(fmt.Sprintf("id-%d", idSeq))
	}
	now := time.Now

	uploadSvc := service.NewUploadService(noopTx{}, repo, store, queue, newID, now, logger)
	processSvc := service.NewProcessService(noopTx{}, repo, repo, store, fakeLLM, llm.ExtractionJSONSchema, newID, now, logger)

	doc, err := uploadSvc.Upload(context.Background(), service.UploadInput{
		OrganizationID: "org-1",
		Filename:       "invoice.pdf",
		Content:        bytes.NewReader([]byte("%PDF-1.4 test")),
	})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	// Attempt 1 of 2: stays pending for retry.
	err = processSvc.Process(context.Background(), service.ProcessInput{
		OrganizationID: "org-1",
		DocumentID:     doc.ID,
		Attempt:        1,
		MaxAttempts:    2,
	})
	if err == nil {
		t.Fatal("expected error on attempt 1")
	}
	after1, _ := repo.GetByID(context.Background(), "org-1", doc.ID)
	if after1.Status != domain.StatusPending {
		t.Fatalf("expected pending after retryable failure, got %s", after1.Status)
	}

	// Attempt 2 of 2: transitions to failed with failure_reason.
	err = processSvc.Process(context.Background(), service.ProcessInput{
		OrganizationID: "org-1",
		DocumentID:     doc.ID,
		Attempt:        2,
		MaxAttempts:    2,
	})
	if err == nil {
		t.Fatal("expected error on attempt 2")
	}
	after2, _ := repo.GetByID(context.Background(), "org-1", doc.ID)
	if after2.Status != domain.StatusFailed || after2.FailureReason == nil {
		t.Fatalf("expected failed with reason, got status=%s reason=%v", after2.Status, after2.FailureReason)
	}
	totals, _ := repo.TotalsByDocument(context.Background(), "org-1", doc.ID)
	if totals.AttemptCount != 2 || totals.CostMicros != 200 {
		t.Fatalf("expected 2 usage records totaling 200 micros, got %+v", totals)
	}
}
