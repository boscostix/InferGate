# 0003 · Resolve aliases before calling adapters

Accepted for iteration 1.

Clients choose an alias. The registry filters configured endpoints by enabled state and capabilities, preserving configuration order. The gateway selects the first match. Weights are validated and stored for future routing. No retry or failover occurs on an upstream error.

Adapters own upstream authorization, HTTP translation, health checks and error normalization. The OpenAI adapter maps the client token cap to max_completion_tokens. Ollama uses options.num_predict and reports usage via prompt_eval_count and eval_count. Neither receives incoming client credentials. Redirects are disabled to keep requests on the configured endpoint.

For local mock development, the gateway key is optional. Enabling a real provider requires a shared bearer key for both API routes. This protects access during development. Tenant identity and per-key policies remain future work.

The gateway now uses request contexts for completion deadlines so timeouts can return structured HTTP 504 errors. Streaming is currently available only on the mock server.
