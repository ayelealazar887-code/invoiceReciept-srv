-- Add per-organization monthly LLM spending cap (integer micro-units; 1_000_000 = $1.00 USD).
-- Default cap is $50.00 USD / month.

ALTER TABLE organizations
    ADD COLUMN IF NOT EXISTS monthly_llm_budget_micros BIGINT NOT NULL DEFAULT 50000000
    CHECK (monthly_llm_budget_micros >= 0);

CREATE INDEX IF NOT EXISTS idx_document_usage_org_created
    ON document_usage_records (organization_id, created_at DESC);
