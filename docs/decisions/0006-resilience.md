# 0006 · Isolate provider failures within one request budget

Accepted for iteration 4. This updates the single-attempt behavior in decisions 0003 and 0005.

## Circuit state

Each provider has one breaker per gateway process. The selection lock covers both a capacity reservation and any half-open trial reservation. No network operation or backoff holds this lock. The gateway records outcomes in completion order. Late completions release capacity, but only the current generation can update breaker statistics. Explicit provider retry deadlines survive generation changes.

A consecutive failure streak opens the circuit regardless of traffic volume. The rolling failure ratio can independently open it after the sample minimum. The time window uses 128 fixed buckets to bound memory independently of throughput. Expiring a bucket with its oldest sample can shorten retention by up to one bucket. Successful requests reset the streak. Request errors, cancellations, downstream failures, local overload and rate limits count toward neither threshold.

An open circuit excludes inference through cooldown. Recovery uses a bounded batch of real requests. A failure immediately reopens the circuit. An ignored outcome releases its slot. A batch closes the circuit only after at least one success and no outstanding trials. Lightweight health checks independently exclude unreachable endpoints. A successful health check cannot stand in for successful inference.

## Failover and billing

Keep the gateway admission slot throughout a request, releasing each provider reservation before waiting. Re-evaluate remaining compatible providers on each attempt. Every attempt consumes part of the same request deadline. Bounded jitter spreads retries across replicas. A provider's rate limit suppresses that provider independently of the backoff for a different provider.

An upstream can bill for work even if its response is lost. Explicit transient responses and failures before dispatch can fail over. After dispatch, a missing or malformed successful response requires operator opt-in to replay. This reduces risk but cannot guarantee exactly-once billing. Operators can set `resilience.max_attempts` to one to disable retries entirely. A stream is committed at its first downstream write, including role metadata. After that point the gateway only logs the partial failure and ends the stream without a success marker.
