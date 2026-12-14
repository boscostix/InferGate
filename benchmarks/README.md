# Repeat the benchmark experiments

Build the native binaries from the repository root.

```sh
make build
go build -trimpath -o bin/benchload ./cmd/benchload
python3 scripts/run-benchmarks.py --duration 5 --output benchmarks/results/local-suite
python3 scripts/benchmark-stateful.py --output benchmarks/results/local-stateful
python3 scripts/run-benchmarks.py --soak 1800 --output benchmarks/results/local-soak
```

Use a new output folder for each run. The stateful suite requires Docker and downloads Redis 7.4-alpine and PostgreSQL 17.6-alpine when necessary. It creates isolated databases and random tenant namespaces, then removes the containers. The other suites use native gateway and mock subprocesses. Each runner closes its own subprocesses when it exits.

Run the [fault injection suite](../tests/reliability/README.md) with `./scripts/check-reliability.sh`. Its checks cover Redis and PostgreSQL outages, replica loss, rejected and failed provider calls, connection timeouts, latency changes, stream truncation, cancellation, backpressure and duplicate reconciliation.

## Workloads and interpretation

The direct-mock and gateway comparison sends the same one-token payload with 32 workers. The mock has zero first-token delay and no configured failure probability. The gateway uses validation, routing, concurrency controls, retries, Prometheus collection and error-level logging. A separate stateful experiment enables tenant authentication, PostgreSQL writes, Redis quotas and optional exact caching.

The scaling experiment uses 1, 2, 3, 5 and 10 gateway processes on the same host with 64 workers. It measures replica overhead within one shared CPU and memory budget. The shared-quota experiment independently verifies two gateways using the same Redis tenant and policy. Scale changes introduce no new token allowance.

Stream experiments use 100, 500 and 1,000 workers, 100 ms mock first-token delay and four output tokens at 20 tokens per second. Workers issue another request after consuming the previous response. The sampled active-stream gauge records actual overlap. Worker count alone does not establish how many streams were simultaneously active. The scaling and stream experiments have zero additional warm-up and retain all three five-second samples for scaling.

Routing comparisons use three providers with 100, 250 and 500 ms first-token delays, capacities 100, 200 and 300, weights 5, 3 and 2, and failure probabilities 1%, 2% and 5%. Each mock starts with seed 42 plus its provider index. All five policies receive the same repeated four-token streaming request with 16 workers. The changed phase reverses the first-token delays, then the outage phase stops the new fastest provider. Each policy runs three times with fresh gateway statistics and mock random seeds. Request scheduling and the number of completed requests differ among policies, so equal seeds do not imply identical provider failure sequences.

The three phases run consecutively for each policy. The changed phase retains observations learned during warm-up and stable traffic. Between phases the runner restarts mocks at the same addresses to change their configuration, so the changed phase includes that disruption. Requests are launched after the restarted mocks report healthy. The outage phase begins after the failed mock has stopped. The driver reports time to the first successful completion for recovery observation. This can include a request served by a surviving provider on its first attempt. Check failover counters to distinguish retries.

The cache experiment uses PostgreSQL tenant authentication and synchronous request and provider-attempt persistence. It uses a 100 ms first-token delay plus four tokens at 80 per second. After a two-second warm-up, three five-second measurements compare explicit cache permission against requests with no permission, at 16 workers. A cache hit still pays authentication, quota and request-accounting costs. The cached provider result reports historical usage, while persisted provider attempt counts and costs only grow on misses.

The soak uses eight workers capped at 20 starts per second for 1,800 seconds, 30 ms first-token delay and four generated tokens at 30 per second. The wrapper samples resident memory, CPU, goroutines and active streams every ten seconds and preserves the final Prometheus scrape. A three-second warm-up precedes the measured interval. Snapshot timestamps include startup and warm-up time.

## Result format

Reports include the gateway/runner commit, hardware and software details, request byte count, duration, concurrency, maximum arrival rate, HTTP statuses and success counts. No client credential is written to a report. Latency and TTFT statistics use successful responses and nearest-rank percentiles. Invalid JSON, malformed SSE, missing finish reasons and incomplete streams count as failures even if the HTTP status is 200.

Latency percentiles exclude rejected, failed and malformed responses, so interpret them with error rates and completion counts. Rate zero uses a fixed-worker closed loop. A positive rate caps request starts across all workers, and each worker still waits for its current call to finish. It has no external arrival queue. The completion rate divides successful completions by elapsed time including final draining. Per-request client timeouts are 30 seconds.

The benchmark driver retains two floating-point latency values per successful stream for exact quantiles. This memory belongs to the load generator. Gateway resource samples target the gateway process. High-throughput long runs should account for the generator's memory separately.

Prometheus snapshots expose bounded provider labels and counters. Compare before/after values for attempts, failovers, reported token totals, histogram buckets and cache counters. Sampled provider occupancy measures utilization relative to the configured capacity. The configured synthetic input/output prices allow estimated cost calculation from reported token counts. Unknown usage remains visible through failed attempts and accounting rows.

Initial throughput, overhead and concurrency figures in the project brief are engineering targets. Publish observed values with the machine details and error rates. GPU inference throughput requires separate measurements on actual model servers.
