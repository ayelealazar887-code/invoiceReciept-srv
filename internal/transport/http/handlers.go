package http

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"document-srv/internal/domain"
	"document-srv/internal/service"
)

type Handlers struct {
	upload *service.UploadService
	review *service.ReviewService
	export *service.ExportService
}

func NewHandlers(upload *service.UploadService, review *service.ReviewService, export *service.ExportService) *Handlers {
	return &Handlers{
		upload: upload,
		review: review,
		export: export,
	}
}

func (h *Handlers) Upload(w http.ResponseWriter, r *http.Request) {
	orgID := orgIDFromContext(r.Context())

	// Cap multipart request body slightly above the max file size to allow form overhead.
	r.Body = http.MaxBytesReader(w, r.Body, domain.MaxUploadSizeBytes+(1<<20))
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", "upload body exceeds limit or invalid multipart form")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "multipart field 'file' is required")
		return
	}
	defer func() { _ = file.Close() }()

	doc, err := h.upload.Upload(r.Context(), service.UploadInput{
		OrganizationID: orgID,
		Filename:       header.Filename,
		SizeBytes:      header.Size,
		Content:        file,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toDocumentDTO(doc, nil))
}

func (h *Handlers) List(w http.ResponseWriter, r *http.Request) {
	orgID := orgIDFromContext(r.Context())
	var filter service.ListFilter
	if rawStatus := strings.TrimSpace(r.URL.Query().Get("status")); rawStatus != "" {
		st := domain.DocumentStatus(rawStatus)
		if !st.IsValid() {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid status filter")
			return
		}
		filter.Status = &st
	}
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		if n, err := strconv.Atoi(rawLimit); err == nil {
			filter.Limit = n
		}
	}
	if rawOffset := r.URL.Query().Get("offset"); rawOffset != "" {
		if n, err := strconv.Atoi(rawOffset); err == nil {
			filter.Offset = n
		}
	}

	docs, err := h.review.List(r.Context(), orgID, filter)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	out := make([]documentDTO, len(docs))
	for i, d := range docs {
		out[i] = toDocumentDTO(d, nil)
	}
	writeJSON(w, http.StatusOK, map[string]any{"documents": out})
}

func (h *Handlers) Get(w http.ResponseWriter, r *http.Request) {
	orgID := orgIDFromContext(r.Context())
	docID := domain.ID(chi.URLParam(r, "id"))

	res, err := h.review.Get(r.Context(), orgID, docID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toDocumentDTO(res.Document, &res.Usage))
}

func (h *Handlers) Update(w http.ResponseWriter, r *http.Request) {
	orgID := orgIDFromContext(r.Context())
	docID := domain.ID(chi.URLParam(r, "id"))

	var req updateDocumentRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid JSON body: "+err.Error())
		return
	}
	fields, err := req.toExtractedFields()
	if err != nil {
		writeDomainError(w, err)
		return
	}

	doc, err := h.review.Update(r.Context(), service.ReviewUpdateInput{
		OrganizationID: orgID,
		DocumentID:     docID,
		Reviewer:       strings.TrimSpace(r.Header.Get(ReviewerHeader)),
		Fields:         fields,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toDocumentDTO(doc, nil))
}

func (h *Handlers) Approve(w http.ResponseWriter, r *http.Request) {
	orgID := orgIDFromContext(r.Context())
	docID := domain.ID(chi.URLParam(r, "id"))

	var req approveDocumentRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid JSON body")
			return
		}
	}

	doc, err := h.review.Approve(r.Context(), service.ApproveInput{
		OrganizationID:      orgID,
		DocumentID:          docID,
		Reviewer:            strings.TrimSpace(r.Header.Get(ReviewerHeader)),
		AcknowledgeWarnings: req.AcknowledgeWarnings,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toDocumentDTO(doc, nil))
}

func (h *Handlers) DownloadURL(w http.ResponseWriter, r *http.Request) {
	orgID := orgIDFromContext(r.Context())
	docID := domain.ID(chi.URLParam(r, "id"))

	res, err := h.review.DownloadURL(r.Context(), orgID, docID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"url":        res.URL,
		"expires_at": res.ExpiresAt,
	})
}

func (h *Handlers) Export(w http.ResponseWriter, r *http.Request) {
	orgID := orgIDFromContext(r.Context())
	format := decodeExportFormat(strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format"))))

	var docIDs []domain.ID
	if rawIDs := strings.TrimSpace(r.URL.Query().Get("ids")); rawIDs != "" {
		for _, part := range strings.Split(rawIDs, ",") {
			if id := strings.TrimSpace(part); id != "" {
				docIDs = append(docIDs, domain.ID(id))
			}
		}
	}

	// Render into buffer so errors return clean JSON instead of a half-written spreadsheet.
	var buf bytes.Buffer
	meta, err := h.export.Export(r.Context(), service.ExportInput{
		OrganizationID: orgID,
		Format:         format,
		DocumentIDs:    docIDs,
	}, &buf)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	w.Header().Set("Content-Type", meta.ContentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+meta.Filename+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}
