# Working on InferGate

- Work on the requested iteration. Add packages when they have working behavior and tests.
- Keep process setup in cmd/gateway, HTTP routes in internal/api and configuration in internal/config.
- Preserve request cancellation and bounded shutdown. Test lifecycle changes with a real listener.
- Use structured slog fields. Keep credentials, authorization headers, prompts and model outputs out of logs and fixtures.
- Update the example YAML, validation, tests and README together when settings change.
- Run `make format`, `make lint`, `make test`, `make test-race` and `make build`. For deployment changes, run `make docker-up`, check both probes and run `make docker-down`.
- Document significant trade-offs in docs/decisions. Report only measured performance results.
