# Reliability scenarios

Run `./scripts/check-reliability.sh` from the repository root with Docker, Go and Python 3. It builds a race-enabled gateway, starts isolated PostgreSQL and Redis containers, and starts two controllable upstream listeners and gateway replicas. Resources use random ports and temporary storage and are removed on exit. No external credentials are needed.

| Injected fault | Required observation |
| --- | --- |
| HTTP 500 | Compatible provider completes the request |
| HTTP 429 | Failover succeeds and the rejected provider is suppressed |
| Provider listener closes | Healthy provider continues serving |
| Provider exceeds deadline | HTTP 504, then circuit exclusion with no new upstream call |
| Provider latency reverses | At least 16 of the final 24 selections favor each newly faster provider |
| Gateway process terminates | Surviving process serves 24 concurrent completions |
| Redis pauses | HTTP 503 with zero upstream execution, recovery after unpause |
| PostgreSQL pauses | HTTP 503 with zero upstream execution, recovery after unpause |
| Mid-stream disconnection | Existing `TestStreamCommitBoundary` terminates without replay |
| Client disconnects | Existing `TestRepeatedStreamDisconnect` cancels upstream work |
| Capacity exhausted | Existing `TestConcurrentLimits` and `TestAdmissionQueue` bound admission |
| Slow downstream | Existing `TestStalledClient` enforces write deadlines |
| Duplicate reconciliation | Real Redis `TestAtomicDebitsAndDuplicateRefund` applies one refund |

The runner also checks that race reports and generated credentials are absent from gateway logs. Tests reuse the gateway's existing listener regressions and Redis integration cases so their assertions remain part of normal development checks. Pausing PostgreSQL intentionally breaks active connections, which can produce server diagnostic messages during recovery.
