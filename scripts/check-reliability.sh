#!/usr/bin/env bash
# Require Docker and Go. Creates only temporary services and storage.
set -euo pipefail
cd "$(dirname "$0")/.."
python3 tests/reliability/run.py
# Existing real-listener regressions complete the fault matrix. Synctest cases
# advance deadlines deterministically while retaining concurrent scheduling.
go test -race -count=1 ./internal/api ./internal/routing ./internal/ratelimit ./cmd/gateway ./tests/reliability \
  -run 'Test(Failover|StreamCommitBoundary|RepeatedStreamDisconnect|StalledClient|ConcurrentLimits|AdmissionQueue|QueuedDisconnect|SlowReaderCutoff|LatencyAware|EWMASamples|CircuitRecovery|Shutdown)$'
