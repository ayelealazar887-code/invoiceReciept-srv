-- name: RecordUsage :exec
INSERT INTO document_usage_records (
    id,
    organization_id,
    document_id,
    idempotency_key,
    provider,
    model,
    prompt_tokens,
    completion_tokens,
    total_tokens,
    cost_micros,
    cost_currency,
    latency_ms,
    status,
    error_message,
    created_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15
)
ON CONFLICT (organization_id, idempotency_key) DO NOTHING;

-- name: GetUsageTotalsByDocument :one
SELECT
    COALESCE(SUM(prompt_tokens), 0)::bigint AS prompt_tokens,
    COALESCE(SUM(completion_tokens), 0)::bigint AS completion_tokens,
    COALESCE(SUM(total_tokens), 0)::bigint AS total_tokens,
    COALESCE(SUM(cost_micros), 0)::bigint AS cost_micros,
    COALESCE(MAX(cost_currency), 'USD')::text AS cost_currency,
    COUNT(*)::bigint AS attempt_count
FROM document_usage_records
WHERE organization_id = $1 AND document_id = $2;

-- name: GetMonthlyBudgetUsage :one
SELECT
    o.monthly_llm_budget_micros::bigint AS budget_micros,
    COALESCE(SUM(u.cost_micros), 0)::bigint AS spent_micros
FROM organizations o
LEFT JOIN document_usage_records u
    ON u.organization_id = o.id
   AND u.created_at >= $2
   AND u.created_at < $3
WHERE o.id = $1
GROUP BY o.monthly_llm_budget_micros;
