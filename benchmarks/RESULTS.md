# Measured performance and reliability

Measurements ran on an Apple M1 Pro with eight cores and 16 GiB physical memory, macOS 14.6.1 arm64 and Go 1.27.1. Native gateway, mock and load-generator processes shared this machine. A separate existing Kubernetes control plane and the 20-request/s soak were active during short experiments. Results include that contention. Docker Engine 29.6.2 had eight virtual CPUs and 7.75 GiB RAM available.

## Near-zero-latency path

Three five-second measurements followed a two-second warm-up per mode. Both modes used 32 fixed workers and one-token mock responses. The direct-mock path produced median 45,150.6 (42,262.8–48,660.1) completions/s. The gateway produced **20,572.6 (19,737.9–20,622.1) completions/s**. All responses completed successfully. Gateway p95 latency ranged 3.715–3.911 ms.

Gateway overhead comes from the gateway histogram, computed from counter deltas and interpolated within its configured buckets. Measured p95 overhead was 0.489–0.492 ms. Independent end-to-end percentiles were not subtracted. This path disabled authentication, Redis quotas, PostgreSQL, tracing and caching. The stateful cache results below include authentication and persistence.

## Replica scaling

Three five-second runs per replica count, 64 fixed workers and zero additional warm-up. All requests completed successfully. Each replica shared one native mock and the same host resources.

| Replicas | Completion/s median (range) |
| --- | ---: |
| 1 | 23,666.9 (23,120.2–24,406.8) |
| 2 | 23,904.3 (15,043.8–24,866.0) |
| 3 | 16,033.0 (14,356.4–19,468.6) |
| 5 | 16,425.1 (14,674.3–19,217.6) |
| 10 | 21,770.5 (19,843.0–22,168.4) |

Additional replicas did not consistently improve throughput on this host. CPU sharing, driver work, connection scheduling and polling multiple metrics endpoints affect these results.

## Concurrent streams

Each five-second closed-loop experiment had 100 ms first-token delay and four tokens at 20/s, no warm-up. The provider and gateway limits were 2,000.

| Workers | Attempted | Successful | HTTP 503 | Transport errors | Peak sampled active streams |
| --- | ---: | ---: | ---: | ---: | ---: |
| 100 | 1,900 | 1,900 | 0 | 0 | 100 |
| 500 | 326,652 | 329 | 325,624 | 699 | 329 |
| 1000 | 317,274 | 824 | 313,164 | 3,286 | 684 |

The 100-worker case completed every response. Connection failures at 500 and 1,000 workers triggered provider-unavailable responses, followed by rapid closed-loop rejection attempts. These results do not establish 1,000 stable simultaneous streams. The configured worker count exceeds observed overlap.

## Routing comparison

Each policy ran three seeded sequences with 2 s warm-up, 5 s stable traffic, 5 s after swapping mock latencies and 5 s after stopping the newly fastest provider. 16 workers sent the same four-token streaming request. Providers began at 100/250/500 ms with capacities 100/200/300 and failure probabilities 1%/2%/5%. Raw configuration and Prometheus snapshots are included.

| Policy | Stable completions/s | Changed completions/s | Outage completions/s | Stable median TTFT (ms) | Changed median TTFT (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| round_robin | 46.3 (46.1–46.5) | 45.4 (45.4–45.4) | 35.3 (35.3–35.6) | 252.6 | 253.0 |
| weighted_round_robin | 56.3 (56.0–56.7) | 38.2 (38.1–38.3) | 33.4 (33.2–33.4) | 110.5 | 500.8 |
| least_outstanding | 48.7 (48.3–48.8) | 69.7 (69.3–70.7) | 41.3 (40.9–41.5) | 252.5 | 104.6 |
| latency_aware | 85.2 (84.0–85.4) | 65.0 (65.0–65.8) | 46.5 (45.1–47.2) | 102.8 | 103.7 |
| adaptive | 83.8 (83.6–85.8) | 57.1 (57.0–57.8) | 46.0 (45.9–46.1) | 102.8 | 252.2 |

Latency-aware routing gave higher stable completion rates than adaptive in two of three repeats and adapted faster to the reversed latencies. Least-outstanding performed best in the changed phase. Adaptive did not dominate these simpler policies. Every stable and changed call completed. One adaptive outage call returned 503, with all remaining outage calls completing. First successful post-outage completion ranged 295.2–304.5 ms. This measures client service availability after shutdown, including the successful provider latency.

Latency quantiles exclude failed/rejected calls. TTFT includes any response that emitted content, including a response that later failed. Inspect status counts alongside quantiles. Seeds define each provider’s failure sequence in arrival order. Policies with different completion rates consume different lengths of those sequences.

Provider distribution, attempts, failovers and latency histograms are in the before/after Prometheus snapshots. Occupancy is sampled every 200 ms. Streaming usage is unavailable when quota reservations are disabled in these runs, so reported-token counters remain zero. Provider prices are recorded but measured per-policy token cost is unknown. The stateful experiment provides reported usage and cost accounting.

For a per-policy comparison, the following full-budget cost estimate charges every observed provider attempt for one input and four output tokens. Provider input prices are 1/2/3 million microUSD per million tokens and output prices are 2/4/6 million. The formula is `sum(attempts[p] × (input_price[p] + 4 × output_price[p]) / 1,000,000)`. Divide by completed logical requests and take the median of three repeats. Failed attempts receive the entire estimated budget, so their unknown actual usage can be lower or higher. These estimates describe the configured synthetic workload. [Attempt counts and derived estimates](results/suite-measured-2026-12-14/estimated-costs.json)

| Policy | Stable estimate (microUSD/completion) | Changed estimate | Outage estimate |
| --- | ---: | ---: | ---: |
| round_robin | 18.57 | 18.40 | 14.06 |
| weighted_round_robin | 15.55 | 15.65 | 12.93 |
| least_outstanding | 17.53 | 24.48 | 16.66 |
| latency_aware | 10.73 | 23.45 | 18.76 |
| adaptive | 10.76 | 21.63 | 18.14 |

## Shared quotas and cache

Across two gateway processes using real Redis, each of three one-second bursts admitted exactly 10 requests at 10 RPM and 20 TPM, with no excess admissions. Rejections were HTTP 429. Admission atomically charged both buckets. The cached experiment used a fresh PostgreSQL 17.6 database, Redis 7.4, generated tenant credentials, synchronous accounting and a 100 ms mock plus four tokens at 80/s. Two-second warm-up and three five-second runs per mode used 16 workers.

| Cache consent | Completion/s median (range) | p50 latency range (ms) |
| --- | ---: | ---: |
| False | 102.8 (102.6–104.0) | 150.28–152.17 |
| True | 567.1 (554.0–626.7) | 22.17–25.64 |

All cache experiment calls completed. The final database held 11,242 logical requests, 1,710 provider attempts and 9,532 cache hits, with zero incomplete accounting records. Reported usage was 1,710 input and 6,840 output tokens and estimated cost 15,390 microUSD under configured synthetic prices. Warm-up requests are included in those database totals.

An independent serial cache experiment and slow-reader resource measurements are in [results/independent](results/independent). The slow-reader test observed cutoff after 163.661–172.527 ms with a 100 ms per-write deadline. Managed heap after forced GC was 0.95–1.01 MB. The kernel socket buffer can absorb data before a blocked write triggers its deadline.

## Thirty-minute soak

The measured interval lasted 1,800.140 s. All **35,972/35,972** streams completed, averaging 19.983 completions/s. Mean end-to-end latency was 136.514 ms, p95 was 140.704 ms and p99 was 147.989 ms. Median TTFT was 33.162 ms. Eight workers had a 20 starts/s cap, 30 ms mock first-token delay and four output tokens at 30/s. A three-second warm-up preceded the interval.

The 180 resource snapshots showed resident memory between 17.22 MB and 24.38 MB, ending at 19.35 MB. Goroutines ranged 15–30, with median 24 in both halves. The sampled values show stable resource use for this workload. Redis, PostgreSQL and caching were disabled. The load generator retained exact latency samples separately from the gateway process.

## Provenance and artifacts

The gateway and mock source correspond to ca237d9 throughout these measurements. No production gateway code changed during iteration 8. The soak began from runner 869eea3 with driver 04d3568. The controlled mock emitted valid SSE throughout, and the strict SSE regression was subsequently added in 6e8e833. The stateful run began at 1000dc3; the driver gained a first-completion timestamp field during that run without changing latency or success classification. The final comparative suite began at 253657b using driver 9fc4c33. Binary hashes are recorded for the comparative suite. A later trimpath rebuild changed build metadata while preserving that driver source.

Reports preserve attempted/completed totals, statuses, mean/p50/p95/p99 successful latency, first-content TTFT, durations, concurrency, payload byte counts, initial seeds and configuration. All main rate comparisons have three repeats. JSON reports are gzip-compressed to reduce repository size. Read them with Python gzip or `gzip -dc`. The [runner guide](README.md) specifies replay commands and limitations.

The suite exercised the 1–10 replica range, met the 5,000 completion/s goal on the minimal native path, and met the 10 ms p95 overhead target on that path. The successful streaming result is 100 workers. The 1,000-stream target remains unachieved on this configuration. The 30 minute soak and controlled zero-quota-violation goals passed.
