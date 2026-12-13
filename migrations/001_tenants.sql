CREATE TABLE tenants (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    status text NOT NULL CHECK (status IN ('enabled','disabled')),
    allowed_models text[] NOT NULL,
    requests_per_minute bigint NOT NULL CHECK (requests_per_minute BETWEEN 1 AND 1000000000),
    tokens_per_minute bigint NOT NULL CHECK (tokens_per_minute BETWEEN 1 AND 1000000000),
    routing_policy text NOT NULL,
    monthly_budget_microusd bigint CHECK (monthly_budget_microusd >= 0),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE api_keys (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id uuid NOT NULL REFERENCES tenants(id),
    key_prefix text NOT NULL UNIQUE,
    key_hash text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);
CREATE INDEX api_keys_tenant ON api_keys(tenant_id);

CREATE TABLE requests (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id uuid NOT NULL REFERENCES tenants(id),
    requested_model text NOT NULL,
    status text NOT NULL,
    latency_ms bigint NOT NULL DEFAULT 0 CHECK (latency_ms >= 0),
    time_to_first_token_ms bigint CHECK (time_to_first_token_ms >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz
);
CREATE INDEX requests_tenant_time ON requests(tenant_id, created_at);

CREATE TABLE provider_attempts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    request_id uuid NOT NULL REFERENCES requests(id),
    attempt_number integer NOT NULL CHECK (attempt_number > 0),
    provider_id text NOT NULL,
    resolved_model text NOT NULL,
    input_tokens bigint CHECK (input_tokens >= 0),
    output_tokens bigint CHECK (output_tokens >= 0),
    estimated_cost_microusd bigint CHECK (estimated_cost_microusd >= 0),
    usage_source text NOT NULL CHECK (usage_source IN ('reported','unknown')),
    status text NOT NULL,
    latency_ms bigint NOT NULL CHECK (latency_ms >= 0),
    created_at timestamptz NOT NULL,
    UNIQUE(request_id, attempt_number)
);
CREATE INDEX attempts_provider_time ON provider_attempts(provider_id, created_at);
