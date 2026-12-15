# InferGate

[![CI](https://github.com/boscostix/InferGate/actions/workflows/ci.yml/badge.svg)](https://github.com/boscostix/InferGate/actions/workflows/ci.yml)

InferGate routes text chat requests to a standalone mock, OpenAI or Ollama through an OpenAI-compatible HTTP API. **Iteration 8** adds reproducible load measurements and automated fault injection. The gateway includes Prometheus metrics, a Grafana dashboard, JSON request logs, optional OpenTelemetry tracing and a multi-replica Helm deployment.

```mermaid
flowchart LR
    Client --> Gateway[Go HTTP gateway]
    Gateway --> PostgreSQL[Tenant policies and usage]
    Gateway --> Registry[Model and provider registry]
    Registry --> Routing[Routing policy]
    Routing --> Redis[Shared quota reservations and optional cache]
    Routing --> Mock[Standalone mock]
    Routing --> OpenAI
    Routing --> Ollama
```

## Quick start

From the repository root, run `make docker-up` with Docker Compose v2 or later. This starts the gateway, two configurable mocks, Redis, PostgreSQL, Prometheus and Grafana. Published ports bind to host loopback. PostgreSQL stays idle until you enable tenant mode. No credentials, model downloads or external API calls are required.

For native development with Go 1.27.1, run `make mock` and `make run` in separate terminals.

```sh
curl -fsS http://127.0.0.1:8080/v1/models
curl -fsS http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"Hello"}],"max_tokens":3,"temperature":0.7,"stream":false}'
```

The default alias `auto` resolves to `mock-model`. The example returns three simulated tokens and `finish_reason` set to `length`. Every non-streaming completion includes a generated ID, a Unix timestamp, the resolved model, choices and usage.

- `GET /v1/models` lists aliases with at least one enabled chat provider.
- `POST /v1/chat/completions` requires a model and one or more text messages with role `system`, `user` or `assistant`. Temperature is optional and ranges from 0 to 2. The default output cap is 4096 tokens. Use a smaller positive `max_tokens` to reduce it. Omit `stream` for a single JSON response or enable streaming below.
- Errors contain `error.type` and `error.message`. Status codes include 400 for invalid requests, 401 for failed authentication, 403 for forbidden operations, 404 for unknown aliases, 429 for rate limiting, 500 for internal failures, 503 for overload or unavailable providers and 504 for upstream timeouts.
- `GET /healthz` and `GET /readyz` report process state independently of upstream availability. Both remain public.

Stop Compose with `make docker-down` or native processes with Ctrl+C. On SIGINT or SIGTERM the gateway stops accepting traffic and allows active requests up to 30 seconds to finish.

## Observe and deploy

After sending a chat, open [InferGate Operations](http://127.0.0.1:3000/d/infergate-operations) or [Prometheus targets](http://127.0.0.1:9090/targets). Run `./scripts/check-monitoring.sh` to verify the scrape through Grafana. Keep the unauthenticated `GET /metrics` route and both UIs private.

See the [operations guide](docs/operations.md) for metric definitions, JSON logs, optional Jaeger and Ollama profiles, and [Helm](deploy/helm/infergate) settings. The [kind smoke test](docs/kind.md) exercises scaling, shared quotas and graceful stream termination in a disposable Kubernetes cluster.

## Tenant mode

The default development stack keeps the earlier shared-key behavior. To try authenticated tenants, use a separate Compose project and an unused port. The following example needs Docker Compose, OpenSSL, Bash, curl and jq. Keep the generated credentials for subsequent starts with the same volumes.

```sh
export COMPOSE_FILE=docker-compose.yml:docker-compose.tenants.yml
export COMPOSE_PROJECT_NAME=infergate-tenants
export INFERGATE_SERVER_PORT=8090
export INFERGATE_PROMETHEUS_PORT=9091
export INFERGATE_GRAFANA_PORT=3001
export INFERGATE_DB_PASSWORD=$(openssl rand -hex 32)
export INFERGATE_ADMIN_KEY=$(openssl rand -hex 32)
export INFERGATE_CACHE_ENABLED=true
make docker-up
./scripts/check-tenancy.sh
```

The check creates a test tenant, sends an opted-in request twice, verifies one provider attempt and one cache hit, then revokes its key. `make docker-down` stops the stack and retains its PostgreSQL and Redis volumes. The database role password is initialized on the first start only. Keep secrets outside source control. Use TLS and restrict admin access when deploying outside local development.

For a native gateway set `INFERGATE_TENANCY_ENABLED=true`, `DATABASE_URL`, `INFERGATE_ADMIN_KEY` and `INFERGATE_REDIS_ADDRESS`. PostgreSQL must grant the gateway role permission to create tables in its target schema. The gateway applies [migrations](migrations) at startup. Failure to connect or migrate prevents startup. Tenant mode always enables Redis quotas and ignores the legacy shared gateway credential. An admin key needs at least 32 characters and a separate value from all gateway and provider keys.

### Provision an API key

With the tenant stack running, use the admin key to create a tenant. Save the returned client key securely as it is only issued once.

```sh
base="http://127.0.0.1:$INFERGATE_SERVER_PORT"
admin="Authorization: Bearer $INFERGATE_ADMIN_KEY"
tenant_id=$(curl -fsS -H "$admin" -H 'Content-Type: application/json' \
  -d '{"name":"demo","allowed_models":["auto"],"requests_per_minute":60,"tokens_per_minute":20000,"routing_policy":"adaptive"}' \
  "$base/admin/v1/tenants" | jq -er .id)
credential=$(curl -fsS -H "$admin" -X POST "$base/admin/v1/tenants/$tenant_id/keys")
client_key=$(jq -er .key <<<"$credential")
key_id=$(jq -er .id <<<"$credential")
curl -fsS -H "Authorization: Bearer $client_key" -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"Hello"}],"max_tokens":32}' \
  "$base/v1/chat/completions"
curl -fsS -H "$admin" "$base/admin/v1/usage?tenant_id=$tenant_id"
curl -fsS -H "$admin" -X DELETE "$base/admin/v1/keys/$key_id"
```

| Admin route | Behavior |
| --- | --- |
| `POST /admin/v1/tenants` | Require a name and an explicit `allowed_models` list. An empty list denies every alias. Default to enabled and the configured rates and strategy. |
| `GET /admin/v1/tenants` | List tenant policies in `data`. |
| `PATCH /admin/v1/tenants/{id}` | Change one or more policy fields. Set `status` to `enabled` or `disabled`. An optional `monthly_budget_microusd` is metadata only. Set it to null to clear it. |
| `POST /admin/v1/tenants/{id}/keys` | Return the new key's `id` and one-time `key` value. |
| `DELETE /admin/v1/keys/{id}` | Revoke the key on all replicas for subsequent requests. |
| `GET /admin/v1/usage` | Aggregate known lifetime token usage and costs by tenant. Optionally filter by `tenant_id`. Review incomplete requests, unknown usage and unpriced attempts before interpreting totals. |
| `GET /admin/v1/providers` | List provider IDs, types, weights, enabled flags and concurrency limits. |
| `GET /admin/v1/providers/{id}/health` | Run a lightweight probe on an enabled provider. |

Both `/v1` routes require a tenant key in this mode. The model list respects the tenant's alias allowlist. Chat responses include an `X-Request-ID` that you can use to look up recorded requests in PostgreSQL. Costs are estimated per attempt, including retries. Configure both `input_microusd_per_million` and `output_microusd_per_million` on a provider, each an integer from 0 through 4,000,000,000. For example, 1,500,000 means $1.50 per million tokens. Missing prices leave costs unknown. See [accounting behavior](docs/decisions/0008-tenants.md) and [measured overhead](docs/accounting-measurement.md).

### Exact response caching

Enable `cache.enabled` in tenant mode and add `X-InferGate-Cache: allow` to an eligible non-streaming request. Omit this header or send `Cache-Control: no-store` to bypass reads and writes. The response header reports `hit`, `miss` or `bypass`. Cache lookup requires authorization and sufficient request and token quota. Hits retain the request charge, refund the current token reservation and create no additional provider attempt.

The cache isolates each tenant, provider, effective upstream address, model, revision, messages and generation options. Update the provider's `revision` when replacing a model under the same name. Only complete responses with finish reason `stop` are stored. Redis contains generated text, which may be sensitive. Enable this feature only when reuse of a prior response is acceptable.

## Stream a completion

Use `curl -N` to display each Server-Sent Event as it arrives.

```sh
curl -fsSN http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"Hello"}],"stream":true}'
```

Read each `data:` JSON object and concatenate `choices[0].delta.content` in order. A chunk can contain only the assistant role or the finish reason. The request ID, creation time and resolved model stay constant. Success ends with a finish reason followed by `data: [DONE]`. Treat any stream missing this marker as incomplete. Before the first event, failures use the usual JSON error response. After output starts, failures end the stream and produce a structured warning. Closing the client cancels the active upstream request.

## Connect a real provider

Use the native gateway for these steps. Copy `configs/gateway.example.yaml` to `configs/local.yaml` and set `enabled: true` for the desired provider. Keep `auto` pointed at the mock unless you want those requests sent elsewhere.

| Alias | Provider | Setup |
| --- | --- | --- |
| `local` | [Ollama](https://docs.ollama.com/api/chat) | Start Ollama on port 11434. Set the local endpoint model to a tag from `ollama list`. |
| `gpt` | [OpenAI](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create) | Supply `OPENAI_API_KEY` through the environment and select an available chat model. Requests can incur charges. |

For shared-key mode, set a separate `INFERGATE_API_KEY` in the gateway environment, then start with `INFERGATE_CONFIG=configs/local.yaml make run`. Send the gateway key with both API calls using `-H "Authorization: Bearer $INFERGATE_API_KEY"` and change the request model to the desired alias. Keep credentials out of YAML and source control. Setting the gateway key also protects mock-only deployments.

## Standalone mock

Copy [mock.example.yaml](configs/mock.example.yaml) to `configs/mock.local.yaml` and run `INFERGATE_MOCK_CONFIG=configs/mock.local.yaml make mock`. The default listener is 127.0.0.1 on port 8081. Use `INFERGATE_MOCK_ADDR` to change it and `INFERGATE_MOCK_URL` to point the gateway at the new address.

The mock estimates prompt usage by counting words. You can tune latency, first-token delay, tokens per second and output length. Failure, rate limit, unavailable and timeout probabilities select mutually exclusive 500, 429, 503 and delayed 504 outcomes. Their sum must stay at or below one. To exercise gateway deadlines, use a mock timeout longer than the gateway request timeout. Equal seeds reproduce outcomes in request arrival order.

To test slow streams or interrupted connections, set `slow_probability` or `disconnect_probability` in the native mock configuration. Restart the mock, then send the streaming example through the native gateway.

## Provider routing

The gateway selects one endpoint from the requested alias after filtering for enabled status, capabilities, health and available capacity. Set `routing.default_strategy` in YAML or override it with `INFERGATE_ROUTING_DEFAULT_STRATEGY` at startup.

| Strategy | Selection rule |
| --- | --- |
| `round_robin` | Cycle through eligible endpoints per alias |
| `weighted_round_robin` | Distribute requests in proportion to positive provider weights |
| `least_outstanding` | Minimize in-flight requests divided by provider capacity |
| `latency_aware` | Prefer low time to first token for streams and low total latency for standard responses |
| `adaptive` (default) | Minimize a weighted sum of latency, estimated cost, utilization and recent errors |

`routing.ewma_alpha` controls the weight of each new observation in (0, 1]. The default is 0.2. A missing latency uses `default_latency` (500 ms). Both latency-based policies sample the least recently used eligible endpoint every `exploration_interval` selections (default 20, minimum 2). Set `estimated_cost` per provider to a non-negative estimate in a common unit, such as dollars per million tokens. A zero value counts as free. The four `adaptive_weights` must be non-negative and sum to one.

The gateway starts background probes at startup and repeats them every `health_check_interval` (10 seconds by default, zero disables probes). A failed probe excludes a provider until a probe succeeds. Upstream 429 or 503 responses independently suppress selection for `unavailable_duration` (5 seconds by default).

### Retry and failover

The gateway can try another healthy provider mapped to the same alias on HTTP 408, 429, 500, 502, 503 or 504, or on failure to establish a connection. Each provider is tried at most once, even if the alias maps multiple models on it. A single-provider setup therefore makes one attempt. If no alternative can run, the gateway returns the last failure.

The `resilience` section defaults to three total attempts (`max_attempts`), including the initial call. The first retry waits 50–100 ms. Each subsequent delay doubles up to `max_backoff` (2 seconds), with jitter between half and all of the current cap. Set `initial_backoff` to change the first cap. All attempts and waits share the original request deadline and stop on cancellation. A provider's `Retry-After` header only applies to that provider.

**Retries may incur duplicate inference charges.** Use `max_attempts: 1` to disable failover. The default `retry_ambiguous: false` prevents replay after a lost connection following dispatch or a malformed successful response. Setting it to true allows another provider in those cases before the first downstream write. Once any SSE event is committed, even a role-only event, a failure terminates the stream without a success marker. No provider can restart that stream.

### Circuit recovery

Each replica tracks one circuit per provider across all aliases. Five consecutive failures **or** a failure rate of at least 50% over 10 or more observations in 30 seconds opens the circuit. The settings are under `resilience.circuit_breaker` in the example configuration. The consecutive threshold applies independently of the time window. Timeouts and provider failures count. Caller cancellations, downstream write errors, local overload and client errors are ignored. Rate limiting suppresses the provider without tripping its circuit.

The default cooldown is 15 seconds. It replaces the shorter local suppression when the circuit opens. A provider's explicit `Retry-After` on 429 or 503 and a failed active probe can extend exclusion. Successful health probes cannot reset a circuit. After cooldown up to two real requests can test recovery. Any trial failure reopens the circuit. After at least one success and all outstanding trials finish without a provider failure, the circuit closes and clears its history.

### Try weighted routing

Run `make build && ./scripts/check-routing.sh` with Bash, curl and jq. The script starts the [two-provider example](configs/routing.example.yaml) on loopback ports 18080–18082. It sends eight requests through `auto`, verifies that weights 3 and 1 produce six `mock-a` and two `mock-b` completions, then stops the three processes. Leave `INFERGATE_MOCK_URL` unset when running the example manually so the two mocks retain their distinct addresses.

Run `./scripts/check-routing.sh failover` after building to force all primary completions to return HTTP 500. The script verifies that the secondary handles all eight requests and that the gateway stops sending work to the primary after five failures.

## Shared request and token quotas

Compose enables quotas at 600 requests and 100,000 tokens per minute by default. Override the rate limit environment variables below before running `make docker-up`. The Redis service stays on the private network and keeps append-only data in a named volume across `make docker-down`.

For a native gateway, start Redis and run `INFERGATE_RATE_LIMITING_ENABLED=true INFERGATE_REDIS_ADDRESS=127.0.0.1:6379 make run`. Native quotas are off by default so existing local configurations keep working. The [example YAML](configs/gateway.example.yaml) includes the new settings. All replicas must use the same Redis primary, tenant ID and limits. Shared-key mode uses a configured tenant ID. Tenant mode resolves the UUID and limits from the authenticated tenant.

Each chat request consumes one request unit. The gateway estimates prompt size as one token per four UTF-8 bytes of message content, rounded up per message. It adds `max_tokens` or the configured output cap when omitted. Each additional attempt reserves its own tokens. Reported usage refunds unused capacity or incurs debt. Missing usage retains the full reservation. Standard responses include `X-InferGate-Usage-Source` set to `reported` or `unknown`. For streams, the gateway records unavailable usage in logs and Redis.

These token buckets permit an initial burst of one minute's quota followed by continuous refill. A rolling 60-second interval may include more than one bucket's capacity. Quota denials return HTTP 429 with `X-RateLimit-Limit-Requests` and `X-RateLimit-Limit-Tokens`. For a temporary deficit, `Retry-After` gives the wait in whole seconds assuming no intervening traffic. If a reservation exceeds the entire token bucket, reduce the prompt or output limit. Waiting cannot make it fit.

With enforcement enabled, unavailable Redis causes HTTP 503 before inference. Only `rate_limiting.fail_closed: true` is supported. For an authenticated Redis primary, supply `INFERGATE_REDIS_PASSWORD` through the native gateway environment.

## Configuration

The binary reads [gateway.example.yaml](configs/gateway.example.yaml) on startup. To customize it, copy it to `configs/local.yaml` and run the following command.

```sh
INFERGATE_CONFIG=configs/local.yaml INFERGATE_SERVER_PORT=9090 make run
```

Environment variables override YAML values. Unknown YAML fields, multiple documents and invalid settings fail startup.

| YAML key | Environment override | Example | Accepted values |
| --- | --- | --- | --- |
| server.host | INFERGATE_SERVER_HOST | 127.0.0.1 | IP address or localhost |
| server.port | INFERGATE_SERVER_PORT | 8080 | 1–65535 |
| server.request_timeout | INFERGATE_SERVER_REQUEST_TIMEOUT | 120s | Positive Go duration |
| server.write_timeout | INFERGATE_SERVER_WRITE_TIMEOUT | 10s | Positive duration per streaming write and flush |
| server.max_concurrent_requests | INFERGATE_SERVER_MAX_CONCURRENT_REQUESTS | 1000 | Positive count per gateway replica |
| server.max_queue_size | INFERGATE_SERVER_MAX_QUEUE_SIZE | 100 | Non-negative count, zero disables waiting |
| server.queue_timeout | INFERGATE_SERVER_QUEUE_TIMEOUT | 2s | Positive maximum wait for a gateway slot |
| server.shutdown_timeout | INFERGATE_SERVER_SHUTDOWN_TIMEOUT | 30s | Positive Go duration |
| tenancy.enabled | INFERGATE_TENANCY_ENABLED | false | Boolean |
| tenancy.timeout | YAML only | 3s | Positive duration per database operation |
| cache.enabled | INFERGATE_CACHE_ENABLED | false | Boolean, requires tenant mode |
| cache.ttl | INFERGATE_CACHE_TTL | 5m | At least 1 ms |
| rate_limiting.enabled | INFERGATE_RATE_LIMITING_ENABLED | false | Boolean |
| rate_limiting.tenant_id | INFERGATE_RATE_LIMITING_TENANT_ID | default | 1–128 ASCII letters, digits, underscores or hyphens |
| rate_limiting.default_rpm | INFERGATE_RATE_LIMITING_DEFAULT_RPM | 600 | 1–1,000,000,000 |
| rate_limiting.default_tpm | INFERGATE_RATE_LIMITING_DEFAULT_TPM | 100000 | 1–1,000,000,000 |
| redis.address | INFERGATE_REDIS_ADDRESS | 127.0.0.1:6379 | Host and port |
| redis.timeout | INFERGATE_REDIS_TIMEOUT | 500ms | Positive duration per Redis operation |
| telemetry.prometheus_enabled | INFERGATE_TELEMETRY_PROMETHEUS_ENABLED | true | Expose `GET /metrics` |
| telemetry.tracing_enabled | INFERGATE_TELEMETRY_TRACING_ENABLED | false | Export OTLP/HTTP spans |
| Ollama providers’ enabled flags | INFERGATE_OLLAMA_ENABLED | YAML value | Boolean override for all Ollama providers |
| telemetry.log_level | INFERGATE_TELEMETRY_LOG_LEVEL | info | debug, info, warn, error |

Streaming and standard chat requests share the same slots. Gateway requests beyond capacity can wait up to the queue timeout, subject to the total request deadline. Each provider has its own positive `max_concurrency` setting (100 in the example), shared across model aliases. A full gateway queue, an expired queue wait or saturation of every available provider returns HTTP 503 with `error.type` set to `overloaded`. Health probes and model discovery remain available.

The limits section sets the maximum request size (1 MiB by default) and output tokens. Configure provider URLs without the API route suffix. Credentialed providers require HTTPS. Model endpoints refer to provider IDs.

Compose uses [gateway.yaml](deploy/docker/gateway.yaml), binds to all interfaces inside the container and publishes only on host loopback. It accepts the port override for the host port and forwards the log level and gateway key. The internal port stays at 8080.

## Development

| Command | Purpose |
| --- | --- |
| `make build` | Compile both commands to `bin/` |
| `make run` | Build and start the gateway in the foreground |
| `make mock` | Run the standalone mock |
| `make test` | Run all tests using local HTTP servers |
| `make test-race` | Run tests with the Go race detector and a C compiler |
| `make lint` | Run go vet and a pinned golangci-lint through go run |
| `make format` | Format Go sources |
| `make docker-up` | Build and wait for healthy services |
| `make docker-down` | Remove Compose containers and network |

To exercise shared quotas against a local test Redis, run the following command. Without the environment variable, Redis integration cases skip. Each test uses a unique tenant and expiring keys. CI runs them with a dedicated Redis service.

```sh
INFERGATE_TEST_REDIS_ADDRESS=127.0.0.1:6379 go test -race -count=1 -v ./internal/ratelimit ./internal/api
```

`TestSharedQuota` sends 100 concurrent requests across two independent gateway handlers and Redis clients. Both the five-request bucket and the 15-token bucket with three tokens per request must admit exactly five upstream calls in the initial burst.

To include tenant and accounting tests, also set `INFERGATE_TEST_DATABASE_URL` to a disposable PostgreSQL database and run `make test-race`. Tests create tables and leave generated test rows.

GitHub Actions runs these checks on pushes and pull requests, including live probes against the container.

## Decisions and roadmap

- [HTTP service lifecycle](docs/decisions/0001-http.md)
- [Startup configuration](docs/decisions/0002-config.md)
- [Provider selection and authentication](docs/decisions/0003-providers.md)
- [Streaming and concurrency](docs/decisions/0004-streaming.md)
- [Replica-local routing](docs/decisions/0005-routing.md)
- [Provider failure isolation](docs/decisions/0006-resilience.md)
- [Distributed quotas and settlement](docs/decisions/0007-quotas.md)
- [Tenant authorization and accounting](docs/decisions/0008-tenants.md)

Observability and cloud-native deployment are planned for iteration 7.


## Performance and reliability measurements

Run `make benchmark-build` and follow the [benchmark commands and methodology](benchmarks/README.md) for gateway overhead, streaming, replica scaling, shared quotas, routing, cache and soak experiments. The suite uses controllable mock inference servers and real Redis/PostgreSQL for stateful paths. Results include environment details and raw measurements. Read the [measured results](benchmarks/RESULTS.md) for observed throughput, quota correctness, routing comparisons and the completed thirty-minute soak.

Run `make reliability` for isolated dependency outages, provider failures, replica termination, stream interruption and backpressure checks. The [fault matrix](tests/reliability/README.md) maps each scenario to its regression test. CI executes this suite alongside the Go race detector. The thirty-minute soak and throughput runs are explicit local experiments.
