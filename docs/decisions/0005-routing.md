# 0005 · Reserve capacity and track routing feedback per replica

Accepted for iteration 3. This supersedes the first-match policy in decision 0003.

Each replica keeps its own provider occupancy, endpoint timing estimates and per-alias selection state. The registry resolves exact aliases, enabled providers and capabilities. After gateway admission the router filters out unhealthy, temporarily unavailable, quota-exhausted, circuit-open and saturated candidates. It reserves capacity under the same lock as selection. Network calls and downstream writes run outside that lock. The reservation spans the whole provider call, including stream consumption.

Static policies use least recent selection, smooth weighted credits or normalized in-flight load. The latency and adaptive policies explore periodically so idle endpoints can recover. A stream's first nonempty content delta supplies its first-token measurement. Successful responses update total elapsed time separately. Streaming measurements exclude downstream callback time. Each endpoint uses exponentially weighted moving averages for latency and recent error probability. Errors start at zero. Canceled requests, downstream write failures, invalid requests and local overload do not penalize providers.

Adaptive scoring divides latency and estimated cost by the corresponding maxima among eligible candidates. A zero maximum contributes zero. Utilization and error rate already lie between zero and one. The lowest weighted sum wins. Least recent use breaks score ties. Cost is an operator estimate used for ordering. It cannot support billing.

Independent health checks use a separate HTTP pool. Providers start eligible until a probe fails. Responses indicating rate limits or unavailability trigger a temporary exclusion for subsequent selections. The router exposes independent circuit and quota flags for future owners. Full breaker transitions, retries and distributed quota enforcement are deferred.

This design avoids a remote coordination call per request. With N replicas, total provider concurrency can reach N times a local limit. No cross-replica fairness or global capacity bound is implied. Tenant quotas will require shared enforcement through Redis. Consider aggregated routing statistics and global capacity enforcement if measurements warrant them.
