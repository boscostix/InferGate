# 0004 · Stream in the request goroutine and bound admission

Accepted for iteration 2.

The mock and OpenAI adapters read SSE events. The Ollama adapter converts newline-delimited JSON to the same ordered deltas. A synchronous callback writes and flushes each chunk before the next application read. Each input line and assembled SSE payload is bounded at 256 KiB. Malformed or truncated input ends the request. A terminal marker requires a valid finish. After the first chunk the gateway can only signal failure by closing without that marker. It records a warning with request ID, provider and reason, excluding content.

A per-write deadline bounds downstream stalls. Between flushes the overall request deadline applies. Client cancellation propagates through the request context to the shared HTTP transport. Each adapter owns a reusable pool with connection and idle limits tied to its concurrency limit. Dial and TLS handshake timeouts are capped at 5 and 10 seconds respectively. The request timeout bounds header waits and the full response.

A gateway semaphore limits the total number of active and waiting requests before decoding their bodies. A second semaphore controls active inference after validation. Reading the bounded body before waiting lets the HTTP/1.1 server detect client disconnects while queued. Queue deadlines and the request deadline both apply. Rejected HTTP/1.x uploads close the connection so the rejection can be sent immediately.

Each adapter holds its own semaphore through response consumption, including streaming writes. Saturated providers reject work immediately so requests waiting for a busy provider cannot fill gateway slots. Selection remains deterministic and no failover occurs. These limits apply to each replica independently.
