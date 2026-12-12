# InferGate

[![CI](https://github.com/boscostix/InferGate/actions/workflows/ci.yml/badge.svg)](https://github.com/boscostix/InferGate/actions/workflows/ci.yml)

InferGate is a Go project for routing LLM inference requests through one OpenAI-compatible API. **Iteration 0** provides the HTTP service, startup validation, JSON logs, health probes and graceful shutdown. Inference requests and provider integrations are planned for iteration 1.

```mermaid
flowchart LR
    YAML[Configuration file] --> Config[Validate settings]
    Env[Environment overrides] --> Config
    Config --> Server[Go HTTP server]
    Server --> Chi[Chi router]
    Chi --> Health[GET /healthz]
    Chi --> Ready[GET /readyz]
```

## Quick start

From the repository root, use Go 1.27.1 and Make.

```sh
make run
```

Or use Docker with Compose v2 and run `make docker-up`. Either option listens on the host at 127.0.0.1 port 8080. No credentials or databases are needed.

In another terminal, check both endpoints.

```sh
curl -fsS http://127.0.0.1:8080/healthz
# {"status":"healthy","version":"0.1.0"}
curl -fsS http://127.0.0.1:8080/readyz
# {"status":"ready","version":"0.1.0"}
```

Stop with Ctrl+C or `make docker-down`. On SIGINT or SIGTERM, readiness changes to HTTP 503 and the listener closes. Active requests have up to 30 seconds to finish. Probes sent after the listener closes cannot connect.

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
| server.shutdown_timeout | INFERGATE_SERVER_SHUTDOWN_TIMEOUT | 30s | Positive Go duration |
| telemetry.log_level | INFERGATE_TELEMETRY_LOG_LEVEL | info | debug, info, warn, error |

Compose uses the bundled file, binds to all interfaces inside the container and publishes only on host loopback. It accepts the port override for the host port and forwards the log level. The internal port stays at 8080.

## Development

| Command | Purpose |
| --- | --- |
| `make build` | Compile to `bin/gateway` |
| `make run` | Build and start in the foreground |
| `make test` | Run configuration, probe and HTTP shutdown tests |
| `make test-race` | Run tests with the Go race detector and a C compiler |
| `make lint` | Run go vet and a pinned golangci-lint through go run |
| `make format` | Format Go sources |
| `make docker-up` | Build and wait for a healthy container |
| `make docker-down` | Remove the Compose container and network |

GitHub Actions runs these checks on pushes and pull requests, including live probes against the container.

## Decisions and roadmap

- [HTTP service lifecycle](docs/decisions/0001-http.md)
- [Startup configuration](docs/decisions/0002-config.md)

This development service exposes only the two probes. Readiness currently reflects process state. Future iterations add providers, streaming, routing, fault tolerance, quotas, tenant accounting, observability and benchmarks.
