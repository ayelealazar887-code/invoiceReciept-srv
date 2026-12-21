-- name: DeleteLineItemsByDocument :exec
DELETE FROM document_line_items
WHERE organization_id = $1 AND document_id = $2;

-- name: InsertLineItem :exec
INSERT INTO document_line_items (
    id,
    organization_id,
    document_id,
    position,
    description,
    quantity,
    unit_price_minor,
    tax_minor,
    amount_minor
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9
);

-- name: ListLineItemsByDocument :many
SELECT
    id,
    organization_id,
    document_id,
    position,
    description,
    quantity,
    unit_price_minor,
    tax_minor,
    amount_minor
FROM document_line_items
WHERE organization_id = $1 AND document_id = $2
ORDER BY position ASC;

-- name: ListLineItemsByDocuments :many
SELECT
    id,
    organization_id,
    document_id,
    position,
    description,
    quantity,
    unit_price_minor,
    tax_minor,
    amount_minor
FROM document_line_items
WHERE organization_id = $1 AND document_id = ANY($2::uuid[])
ORDER BY document_id ASC, position ASC;
