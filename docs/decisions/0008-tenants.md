# 0008 · Authorize per request and persist per attempt

Accepted for iteration 6. This supersedes the static tenant assumption in decision 0007 for deployments that enable tenant mode.

## Isolation and key handling

Tenant mode requires a separate admin bearer secret and PostgreSQL. Requests to both inference routes resolve the client credential from PostgreSQL. The server generates each key with 32 bytes from crypto/rand, prepends `ig_` and returns it once. An indexed prefix identifies a candidate row. A constant-time comparison checks the SHA-256 digest. A fast digest is suitable for these high-entropy random keys. This scheme is unsuitable for passwords chosen by humans.

Each authenticated request uses a snapshot of the tenant policy. Revocations, disabled tenants, new quotas and model access changes apply on the next authentication, including before cache access. A database outage denies new authenticated calls. The client cannot select its own tenant ID. Tenants share the replica's upstream health, circuit breakers and provider slots. Strategy rotations are scoped by policy and alias. Independent request and token balances in Redis use the authenticated tenant UUID. Updating limits affects future operations without wiping existing balances.

The optional Compose stack initializes a non-superuser role with its own PostgreSQL schema. The gateway serializes migrations across replicas with a transaction-scoped advisory lock. The migration and its version marker commit together. Changing existing migrations in place would not update an initialized database. Add a new numbered migration and version check for future changes.

## Usage and failure handling

After authorization, model resolution and gateway admission, the gateway opens a pending request before dispatch. A quota denial or unavailable provider can therefore leave a failed request with no attempts. Rejected credentials, invalid input and gateway admission failures never start an accounting record. A request can have multiple attempts, each with a unique sequence number, provider, resolved model, latency and outcome. Streams add time to the first nonempty content delta. No request messages or output text are stored in PostgreSQL.

Each completed provider attempt is written synchronously before any retry. A lost attempt write stops failover. The gateway can still return a completed response and marks the request `accounting_incomplete` if the final write succeeds. A process crash or final write outage can leave a request pending. The usage API counts both states as `incomplete_requests`, including in-flight requests. An attempt that failed to persist can leave costs understated. There is no exactly-once delivery guarantee. See the [local measurement](../accounting-measurement.md).

When the provider supplies a valid input and output split, estimated cost is the sum of each token count times its configured microUSD price per million tokens, divided by one million and rounded half up per attempt. Costs are stored as integer microUSD. Separate validation bounds prevent multiplication overflow. Missing usage retains a conservative Redis quota charge. Missing or inconsistent splits produce nullable token and cost fields. The usage API aggregates known values and includes counts of unknown usage and unpriced attempts. Monthly budgets are metadata only. This accounting is an operational estimate.

## Response caching

Opt in at both the deployment and request levels. The gateway first authorizes the model, selects an eligible route and reserves capacity. The Redis lookup key is a SHA-256 digest of a canonical Go JSON struct containing tenant UUID, provider ID, kind, effective origin, revision, resolved model, requested alias, ordered messages and normalized generation options. The stored envelope repeats the lookup key so entries moved under other keys are rejected. Use distinct provider revisions whenever deployed model behavior changes.

Only one completed assistant choice with finish reason `stop` and nonempty text qualifies. Streams, failures, truncation and filtered output bypass storage. A hit returns a newly stamped response, releases the unused provider slot and refunds that attempt's token reservation. The RPM charge remains. The request is marked `cached` without creating a provider attempt for the hit. Earlier failed attempts remain recorded. Cache read failures behave as misses and cache write failures do not trigger another inference. Quota admission always fails closed independently.

Redis stores response contents until expiry. Even a hashed lookup key cannot prevent generated text from repeating sensitive input. Disable caching for sensitive traffic. Restrict access to Redis and its persistence files. Logical TTL expiration does not guarantee immediate removal from backups.
