# Local cost of tenant authentication and accounting

At [bd74934](https://github.com/boscostix/InferGate/commit/bd749343749daf3f1ee5a4906fbbbb7463326aaa), median end-to-end latency rose from **1.400 ms to 4.489 ms** with tenant mode enabled. This 3.089 ms difference includes authentication, policy checks and synchronous PostgreSQL writes. The test did not isolate the duration of each SQL statement.

## Results

Each round sent 200 requests to each gateway. Values are milliseconds except for the elapsed time column. The last row pools all 1,000 measurements per mode.

| Round | Shared key median | Shared key p95 | Tenant median | Tenant p95 | Elapsed (s) |
| --- | ---: | ---: | ---: | ---: | ---: |
| 1 | 1.937 | 11.820 | 6.469 | 35.539 | 3.605 |
| 2 | 1.713 | 5.771 | 5.584 | 17.643 | 1.972 |
| 3 | 1.427 | 3.447 | 4.543 | 13.723 | 1.518 |
| 4 | 1.262 | 2.711 | 3.818 | 12.379 | 1.289 |
| 5 | 1.257 | 2.101 | 3.992 | 5.798 | 1.183 |
| Pooled | 1.400 | 5.879 | 4.489 | 19.747 | 9.567 |

All 2,000 measured calls and 50 warm-up calls returned HTTP 200 and reported two tokens. The fresh PostgreSQL database contained 1,025 requests and 1,025 attempts, including the 25 tenant-mode warm-up calls.

## Method

- Apple M1 Pro, eight CPU cores, 16 GiB RAM, macOS 14.6.1 on arm64, Go 1.27.1. Docker Engine 29.6.2 had eight virtual CPUs and 7.75 GiB RAM available.
- Two native gateway processes built with `go build -trimpath`, one per mode. Both used adaptive routing, Redis quotas at 50,000 RPM and 500,000 TPM in separate namespaces, and the same local mock. The baseline used a static bearer key. The tenant gateway used a generated client key, PostgreSQL authentication, model authorization and synchronous request and attempt records.
- Redis 7.4.12 and PostgreSQL 17.6 ran in separate local Docker containers with default server settings, fresh storage and loopback port mappings. The mock used the example settings with first-token delay reduced to zero, no failures and one output token per call. No caching or streaming.
- A Python 3.12.6 client kept one HTTP/1.1 connection to each gateway. It sent a 74-byte JSON body to `POST /v1/chat/completions` with alias `auto`, one user message containing one ASCII letter and `max_tokens` set to 1. Only one call was outstanding at a time. The client alternated which mode went first in each pair and sent the next request immediately after parsing the previous response.
- Warm-up lasted 0.235 s. A monotonic timer measured each request through complete JSON decoding. The p95 is the nearest-rank percentile. The first round was slower in both modes and remains in the results.

This local experiment measures a short successful path with minimal generation time. It does not establish production latency, concurrent throughput or a spending guarantee.
