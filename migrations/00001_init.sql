-- Core schema for document-srv.
-- River job queue tables are applied via River's built-in rivermigrate package.

CREATE TABLE IF NOT EXISTS organizations (
    id         UUID PRIMARY KEY,
    name       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS documents (
    id                UUID PRIMARY KEY,
    organization_id   UUID NOT NULL REFERENCES organizations(id),
    status            TEXT NOT NULL
                      CHECK (status IN ('pending', 'processing', 'needs_review', 'approved', 'failed')),
    kind              TEXT NOT NULL DEFAULT 'unknown'
                      CHECK (kind IN ('invoice', 'receipt', 'unknown')),

    -- Source file metadata
    original_filename TEXT NOT NULL,
    content_type      TEXT NOT NULL,
    size_bytes        BIGINT NOT NULL CHECK (size_bytes > 0),
    sha256            CHAR(64) NOT NULL,
    storage_key       TEXT NOT NULL,

    -- Extracted / reviewed fields (NULL = missing, never guessed)
    currency          CHAR(3),
    vendor_name       TEXT,
    vendor_tax_id     TEXT,
    invoice_number    TEXT,
    issue_date        DATE,
    due_date          DATE,
    subtotal_minor    BIGINT,
    tax_minor         BIGINT,
    discount_minor    BIGINT,
    total_minor       BIGINT,

    -- Validation & audit
    validation_flags  JSONB NOT NULL DEFAULT '[]'::jsonb,
    raw_extraction    JSONB,
    failure_reason    TEXT,
    attempt_count     INT NOT NULL DEFAULT 0,
    reviewed_by       TEXT,
    reviewed_at       TIMESTAMPTZ,
    approved_at       TIMESTAMPTZ,

    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),

    -- Enables composite tenant-scoped FKs from child tables
    UNIQUE (organization_id, id)
);

CREATE INDEX IF NOT EXISTS idx_documents_org_status_created
    ON documents (organization_id, status, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_documents_org_sha256
    ON documents (organization_id, sha256);

CREATE TABLE IF NOT EXISTS document_line_items (
    id               UUID PRIMARY KEY,
    organization_id  UUID NOT NULL,
    document_id      UUID NOT NULL,
    position         INT NOT NULL CHECK (position >= 0),
    description      TEXT,
    quantity         NUMERIC(18, 6),
    unit_price_minor BIGINT,
    tax_minor        BIGINT,
    amount_minor     BIGINT,

    FOREIGN KEY (organization_id, document_id)
        REFERENCES documents (organization_id, id) ON DELETE CASCADE,
    UNIQUE (organization_id, document_id, position)
);

CREATE INDEX IF NOT EXISTS idx_document_line_items_org_doc
    ON document_line_items (organization_id, document_id, position);

CREATE TABLE IF NOT EXISTS document_usage_records (
    id                UUID PRIMARY KEY,
    organization_id   UUID NOT NULL,
    document_id       UUID NOT NULL,
    idempotency_key   TEXT NOT NULL,
    provider          TEXT NOT NULL,
    model             TEXT NOT NULL,
    prompt_tokens     INT NOT NULL CHECK (prompt_tokens >= 0),
    completion_tokens INT NOT NULL CHECK (completion_tokens >= 0),
    total_tokens      INT NOT NULL CHECK (total_tokens >= 0),
    cost_micros       BIGINT NOT NULL CHECK (cost_micros >= 0),
    cost_currency     CHAR(3) NOT NULL DEFAULT 'USD',
    latency_ms        INT NOT NULL CHECK (latency_ms >= 0),
    status            TEXT NOT NULL
                      CHECK (status IN ('succeeded', 'failed', 'schema_invalid')),
    error_message     TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),

    FOREIGN KEY (organization_id, document_id)
        REFERENCES documents (organization_id, id) ON DELETE CASCADE,
    UNIQUE (organization_id, idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_document_usage_org_doc
    ON document_usage_records (organization_id, document_id);
