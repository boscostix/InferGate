# 0007 · Reserve request and token capacity on a shared Redis primary

Accepted for iteration 5.

## Identity and atomicity

Gateway replicas share one configured tenant ID. Authentication and model validation run before admission. The gateway never trusts a client header for tenant identity. A future tenant registry can supply the authenticated ID and policy. Changing the ID starts a separate budget. Roll out identical limits to all replicas together. Mixing different limits in one namespace can yield inconsistent admission.

The Redis primary runs a Lua script using server time. Both balances and their last refill timestamp live in `infergate:{tenant}:buckets`. Each attempt uses a new gateway-generated random ID in `infergate:{tenant}:reservation:ID`. The common hash tag keeps the keys together. The client currently targets one Redis primary.

A bucket holds one minute of its configured rate and refills continuously up to that capacity. A unit costs 60,000 integral credits. Each elapsed millisecond adds the configured per-minute rate in credits, preserving fractional refill even at 1 RPM. Negative elapsed time never causes a second refill. The script checks both balances before debiting either. No local fallback is allowed. If Redis cannot confirm admission, the gateway returns 503 and releases the selected route without reporting a provider failure. Admission commands have a bounded timeout and no automatic retry after an ambiguous result.

## Reservation lifecycle

The first attempt charges one request and reserves estimated prompt tokens plus the requested output cap. Every subsequent provider attempt reserves another full token estimate. Retries share the original RPM charge. The tokenizer approximation rounds the UTF-8 byte count of each message's text up in groups of four. It excludes roles and chat formatting, can miss model-specific costs, and can substantially misestimate multilingual text or code.

The settlement script consumes a pending reservation once. It records reported totals, restores unused capacity up to the bucket cap, or subtracts any excess. A negative token balance blocks further admissions until enough refill accrues. The gateway asks OpenAI for stream usage and consumes the mock finish event or Ollama's final counts. Unknown usage retains the entire estimate, including on failed attempts, interrupted streams, or connection errors. The gateway does not assume an upstream did zero work. Provider totals outside the supported 1–1,000,000,000 range are treated as unknown.

Settlement has a separate Redis timeout so cancellation does not discard counters already obtained. If settlement fails, the gateway logs a warning and does not replay the inference. A lost adjustment can leave an overcharge or an unrecorded overage. Pending records expire one minute after the configured request lifetime. Completed records remain for two minutes. Neither expiry refunds tokens. Duplicate and late settlements ignore completed or missing records. Idle buckets expire only after natural refill could restore full capacity, even in debt. This bounds orphaned state after a gateway crash.

## Operational limits

Limits apply to chat requests only. Health, readiness and model discovery do not depend on Redis. The gateway can start while Redis is unavailable. All replicas requiring quotas must use the same durable Redis state. Use a dedicated primary with eviction disabled. Losing or flushing that data resets budgets, and the gateway cannot distinguish a new namespace from lost state. Configure network isolation for the native Redis connection. The optional password is supplied by environment only.
