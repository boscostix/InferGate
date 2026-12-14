# Independent cache and slow-reader measurements

These observations supplement the primary suite. Raw files include the source commit, hardware, Go version, replica count, workload and timing settings. All gateways, Redis and PostgreSQL ran locally. Other iteration 8 experiments ran on the same host, so scheduling variation contributes to these latencies.

## Exact cache

Run `python3 tests/reliability/measure_cache.py`. The runner creates disposable Redis and PostgreSQL containers and a native gateway with tenant authentication, quotas, accounting, telemetry and a five-minute exact cache. Its controlled HTTP upstream waits 180 ms and reports one input token and one output token. Every reply finishes with `stop` and the request cap is one token.

After one uncached warm-up and one cache fill, each of three rounds sends 30 bypassed requests and 30 explicitly opted-in requests, serially, with a new connection per request. The raw JSON contains every observed latency and cache header. All 180 measured calls succeeded with zero errors or rejections.

| Round | Bypass median ms | Bypass p95 ms | Hit median ms | Hit p95 ms |
| --- | ---: | ---: | ---: | ---: |
| 1 | 195.634 | 208.135 | 12.633 | 22.769 |
| 2 | 195.431 | 201.606 | 7.320 | 20.640 |
| 3 | 195.929 | 207.100 | 4.962 | 10.444 |

The opted-in measured calls made zero upstream requests. PostgreSQL recorded all 182 calls including warm-up, 92 actual provider attempts and 90 cache hits. Inspect `cache.json` for duration, payload size, server settings and raw samples. This test measures repeated identical requests to a deliberately delayed upstream.

## Downstream that stops reading

Run `go test -race -v -count=3 ./tests/reliability`. A client sends a complete upload, sets a 1 KiB socket receive buffer and stops reading. The upstream continuously emits 16,000-byte SSE content events. Each fresh gateway uses a 100 ms per-write deadline and a five-second request deadline.

Upstream cancellation arrived at 172.527, 163.661 and 170.048 ms. The retained Go heap after forced collection was 967,880, 947,504 and 1,007,672 bytes. Each case passed a three-second cancellation bound and a 16 MiB retained-growth bound. `slow-reader.txt` contains the test output and allocation deltas. `slow-reader.json` records source and environment details.

This test includes HTTP transport buffers, race instrumentation and the upstream in one Go process. Its heap observations describe that process. They do not isolate the deployed gateway's resident memory. The time before cancellation includes filling transport buffers before a write stalls.
