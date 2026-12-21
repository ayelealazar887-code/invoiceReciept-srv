-- Remove redundant index that duplicates the UNIQUE (organization_id, document_id, position) constraint index.
DROP INDEX IF EXISTS idx_document_line_items_org_doc;
