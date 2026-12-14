# Operate InferGate

## Local checks

Run `make docker-up` or `docker compose up --build` from the repository root. Send the [quick start chat](../README.md#quick-start), then run `./scripts/check-monitoring.sh` with Bash, curl and jq. The script waits for a successful request counter through Grafana's datasource proxy and runs every provisioned dashboard query.

| Loopback address | Purpose | Compose host port override |
| --- | --- | --- |
| [Gateway](http://127.0.0.1:8080/metrics) | Prometheus exposition | `INFERGATE_SERVER_PORT` |
| [Prometheus](http://127.0.0.1:9090/targets) | Gateway scrape every five seconds | `INFERGATE_PROMETHEUS_PORT` |
| [Grafana](http://127.0.0.1:3000/d/infergate-operations) | Operations dashboard with anonymous viewer access | `INFERGATE_GRAFANA_PORT` |
| [Jaeger](http://127.0.0.1:16686) | Optional trace search for service `infergate` | `INFERGATE_JAEGER_PORT` |

Keep these interfaces private. The gateway key protects inference routes only. Treat local monitoring data as disposable. Grafana reloads [dashboard definitions](../monitoring/grafana) from disk. If panels are empty, check the target and send several requests after the first successful scrape. Rates use a one-minute window and need two scrapes. A dash for success or latency means there are no usable observations.

The [Compose configuration](../deploy/docker/gateway.yaml) maps `auto` to two mock services. Point `INFERGATE_PRIMARY_CONFIG` and `INFERGATE_SECONDARY_CONFIG` at separate YAML files based on [mock.example.yaml](../configs/mock.example.yaml). Recreate the mocks after changes. To exercise provider distribution, set `INFERGATE_ROUTING_DEFAULT_STRATEGY=weighted_round_robin` before startup.

## Read the dashboard and logs

Each process exposes its own counters, histograms and gauges. Scrape individual pods in a cluster. Use the job name `infergate` for the target, CPU and memory panels. Each metric below has prefix `infergate_`.

| Metric | Interpretation |
| --- | --- |
| `requests_total` | Completed chat calls by strategy and status. Partial streams and cancellations use `partial` and `canceled` even if HTTP headers indicated success. |
| `request_duration_seconds`, `time_to_first_token_seconds` | End-to-end chat duration and time to the first non-empty streamed content. |
| `gateway_overhead_seconds` | Chat duration minus all provider call intervals. Stream forwarding time belongs to the provider interval. |
| `provider_attempts_total`, `provider_latency_seconds`, `provider_inflight_requests` | Starts, elapsed time and live calls per provider. Retries add attempts. |
| `provider_failures_total`, `provider_failovers_total` | Upstream failures by category, excluding disconnects and downstream writes. Failovers count retries by destination. |
| `circuit_breaker_state` | Per provider and replica, 0 closed, 1 open or 2 half-open. Brief transitions between scrapes can be missed. |
| `active_streams`, `rate_limit_rejections_total` | Streaming chats holding admission slots and local quota denials. |
| `tokens_consumed_total` | Reported upstream usage only. Unknown usage and cache hits add no tokens. |
| `cache_hits_total`, `cache_misses_total` | Served hits and unsuccessful eligible lookups. Bypassed requests increment neither counter. |
| `usage_persistence_failures_total` | Failed accounting writes. Investigate PostgreSQL and possible gaps in tenant history. |

Use `docker compose logs --no-log-prefix gateway | jq -R 'fromjson? | select(.event == "request_completed")'` to inspect JSON completion records. Match the generated `request_id` with the response's `X-Request-ID`. Logs include timing, strategy, last provider, attempt count, status and available usage. Tracing adds a trace ID. Keep provider IDs non-sensitive.

## Optional services

Enable local tracing in the same shell used for startup and shutdown.

```sh
export COMPOSE_PROFILES=tracing
export INFERGATE_TELEMETRY_TRACING_ENABLED=true
make docker-up
```

Send a streaming chat and search Jaeger after the batch exports. Depending on the request, spans cover authentication, quota reservation and reconciliation, cache lookup, selection, execution, connection acquisition, first content, streaming and usage persistence. Only W3C `traceparent` propagates to providers.

Native tracing uses OTLP/HTTP with a default base URL of `http://localhost:4318`. Set `OTEL_EXPORTER_OTLP_ENDPOINT` to a collector base URL or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` to the complete trace URL, including its path. Compose forwards the base URL and defaults to `http://jaeger:4318`. Use TLS outside the private development network.

To try local inference in a fresh shell, allow disk and memory for the model download.

```sh
export COMPOSE_PROFILES=ollama
export INFERGATE_OLLAMA_ENABLED=true
export INFERGATE_API_KEY=$(openssl rand -hex 32)
make docker-up
docker compose exec ollama ollama pull llama3.2
```

Use alias `local` and send `-H "Authorization: Bearer $INFERGATE_API_KEY"` with requests. To combine profiles use `COMPOSE_PROFILES=ollama,tracing` and both feature flags. Run `make docker-down` with the same profiles. Named volumes persist.

## Deploy with Helm

Start with the [kind walkthrough](kind.md) for a disposable cluster. For another cluster, supply an accessible gateway image, an independent Redis primary and a reachable provider. The [chart](../deploy/helm/infergate/values.yaml) installs gateway resources only. Create a Secret named `gateway-credentials` containing `INFERGATE_API_KEY` and any necessary upstream or Redis credentials. For example, render a release before installing it.

```sh
helm template infergate deploy/helm/infergate \
  --set image.repository=registry.example.org/infergate --set-string image.tag=release-7 \
  --set redis.address=redis:6379 --set mock.url=http://mock:8081 \
  --set existingSecret=gateway-credentials
```

Replace the example coordinates, then use `helm upgrade --install` in place of `helm template`. For tenant mode set `tenancy.enabled=true` and include `DATABASE_URL` for independent PostgreSQL and `INFERGATE_ADMIN_KEY` in the Secret. Set `gatewayConfigMap` to an existing ConfigMap with a `gateway.yaml` key for custom routing. Set `mock.url` to an empty string to preserve distinct mock origins. Roll out pods after changing external configuration or secrets.

The Service is ClusterIP. Optional `ingress.enabled=true` requires `ingress.host` and an existing Secret for authentication. Configure `ingress.className` and `ingress.tlsSecret` for your controller, disable buffering and allow long response times for SSE. Only `/v1` is routed. Restrict internal access to metrics, probes and administration. Configure your Prometheus installation to discover the annotated pods. Set `tracing.enabled` and `tracing.endpoint` for a separate OTLP collector.

The CPU autoscaler starts at three replicas and targets 70% of requested CPU, up to ten replicas. Install a resource metrics API such as metrics-server. For fixed capacity set `autoscaling.enabled=false` and choose `replicaCount`. Replicas must use the same Redis and quota identity. The disruption budget permits one unavailable pod during voluntary disruption. A five-second pre-stop delay allows endpoints to update before SIGTERM. Allow enough `shutdownSeconds` for your streams. The default is 30 seconds, with an extra 15 seconds in the pod termination budget. Clients must handle a missing final marker if a stream exceeds the deadline.

See the [design decisions](decisions/0009-observability.md) for telemetry and scaling trade-offs.
