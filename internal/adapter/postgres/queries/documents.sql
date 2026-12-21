-- name: CreateDocument :exec
INSERT INTO documents (
    id,
    organization_id,
    status,
    kind,
    original_filename,
    content_type,
    size_bytes,
    sha256,
    storage_key,
    validation_flags,
    created_at,
    updated_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
);

-- name: GetDocumentByID :one
SELECT
    id,
    organization_id,
    status,
    kind,
    original_filename,
    content_type,
    size_bytes,
    sha256,
    storage_key,
    currency,
    vendor_name,
    vendor_tax_id,
    invoice_number,
    issue_date,
    due_date,
    subtotal_minor,
    tax_minor,
    discount_minor,
    total_minor,
    validation_flags,
    raw_extraction,
    failure_reason,
    attempt_count,
    reviewed_by,
    reviewed_at,
    approved_at,
    created_at,
    updated_at
FROM documents
WHERE organization_id = $1 AND id = $2;

-- name: ListDocuments :many
SELECT
    id,
    organization_id,
    status,
    kind,
    original_filename,
    content_type,
    size_bytes,
    sha256,
    storage_key,
    currency,
    vendor_name,
    vendor_tax_id,
    invoice_number,
    issue_date,
    due_date,
    subtotal_minor,
    tax_minor,
    discount_minor,
    total_minor,
    validation_flags,
    raw_extraction,
    failure_reason,
    attempt_count,
    reviewed_by,
    reviewed_at,
    approved_at,
    created_at,
    updated_at
FROM documents
WHERE organization_id = $1
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
ORDER BY created_at DESC
LIMIT $2 OFFSET $3;

-- name: UpdateDocumentStatus :execrows
UPDATE documents
SET
    status = $3,
    failure_reason = $4,
    attempt_count = $5,
    updated_at = $6
WHERE organization_id = $1
  AND id = $2
  AND status = ANY($7::text[]);

-- name: SaveDocumentExtraction :execrows
UPDATE documents
SET
    status = 'needs_review',
    kind = $3,
    currency = $4,
    vendor_name = $5,
    vendor_tax_id = $6,
    invoice_number = $7,
    issue_date = $8,
    due_date = $9,
    subtotal_minor = $10,
    tax_minor = $11,
    discount_minor = $12,
    total_minor = $13,
    validation_flags = $14,
    raw_extraction = $15,
    failure_reason = NULL,
    attempt_count = $16,
    updated_at = $17
WHERE organization_id = $1
  AND id = $2
  AND status IN ('pending', 'processing', 'failed');

-- name: UpdateDocumentReview :execrows
UPDATE documents
SET
    status = $3,
    kind = $4,
    currency = $5,
    vendor_name = $6,
    vendor_tax_id = $7,
    invoice_number = $8,
    issue_date = $9,
    due_date = $10,
    subtotal_minor = $11,
    tax_minor = $12,
    discount_minor = $13,
    total_minor = $14,
    validation_flags = $15,
    reviewed_by = $16,
    reviewed_at = $17,
    approved_at = $18,
    updated_at = $19
WHERE organization_id = $1
  AND id = $2
  AND status = 'needs_review';

-- name: ListDocumentsForExport :many
SELECT
    id,
    organization_id,
    status,
    kind,
    original_filename,
    content_type,
    size_bytes,
    sha256,
    storage_key,
    currency,
    vendor_name,
    vendor_tax_id,
    invoice_number,
    issue_date,
    due_date,
    subtotal_minor,
    tax_minor,
    discount_minor,
    total_minor,
    validation_flags,
    raw_extraction,
    failure_reason,
    attempt_count,
    reviewed_by,
    reviewed_at,
    approved_at,
    created_at,
    updated_at
FROM documents
WHERE organization_id = $1
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
  AND (cardinality($2::uuid[]) = 0 OR id = ANY($2::uuid[]))
ORDER BY issue_date ASC NULLS LAST, created_at ASC;
