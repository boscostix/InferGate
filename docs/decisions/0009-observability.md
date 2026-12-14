# 0009. Collect per-process telemetry and scale stateless gateways

A private Prometheus registry per gateway keeps counters independent across listeners and tests. Metrics use configured provider IDs and bounded strategy, status and error classes. Request identifiers stay in JSON logs. Operators can correlate individual requests with accounting rows and optional traces without creating time series per user or exposing tenant activity in labels.

Chat timing starts before authentication. The gateway overhead histogram subtracts provider execution, including stream forwarding, so it cannot isolate all gateway CPU or distinguish provider delay from downstream backpressure. Use traces to investigate the stages of an individual slow request. Counter data can be lost on restart. PostgreSQL remains the source for tenant accounting.

OTLP/HTTP export is optional and uses a bounded asynchronous queue. Queue overflow can drop spans and shutdown limits the final flush to four seconds. This protects request availability during collector failure. Passing only traceparent keeps cross-service correlation while excluding baggage and vendor metadata.

The Helm deployment uses shared Redis quotas and independent PostgreSQL. Provider capacity, circuit breakers and adaptive routing estimates remain per replica. A CPU autoscaler is a starting point. Long-lived streams can hold capacity while using little CPU, so watch active streams, in-flight calls and admission errors before adjusting requests or adding custom scaling metrics. A disruption budget and delayed termination help existing connections finish. A dead pod cannot transfer a stream to another replica.
