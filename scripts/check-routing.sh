#!/usr/bin/env bash
# Exercise the two-provider configuration using only local mock servers.
set -euo pipefail
cd "$(dirname "$0")/.."
unset INFERGATE_MOCK_URL INFERGATE_MOCK_CONFIG INFERGATE_ROUTING_DEFAULT_STRATEGY
unset INFERGATE_API_KEY INFERGATE_SERVER_HOST INFERGATE_SERVER_PORT

pids=()
cleanup() {
  for pid in "${pids[@]}"; do
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
}
trap cleanup EXIT

wait_ready() {
  for _ in {1..50}; do
    kill -0 "$1"
    if curl --max-time 1 -fs "http://127.0.0.1:$2/healthz" >/dev/null; then
      return
    fi
    sleep 0.1
  done
  echo "Service on port $2 failed to start" >&2
  exit 1
}

for port in 18081 18082; do
  INFERGATE_MOCK_ADDR="127.0.0.1:$port" ./bin/mock-provider &
  pids+=("$!")
  wait_ready "$!" "$port"
done
INFERGATE_CONFIG=configs/routing.example.yaml ./bin/gateway &
pids+=("$!")
wait_ready "$!" 18080

primary=0
secondary=0
for _ in {1..8}; do
  model=$(curl --max-time 5 -fsS http://127.0.0.1:18080/v1/chat/completions \
    -H 'Content-Type: application/json' \
    -d '{"model":"auto","messages":[{"role":"user","content":"x"}],"max_tokens":1}' |
    jq -er '.model')
  case "$model" in
    mock-a) ((primary+=1)) ;;
    mock-b) ((secondary+=1)) ;;
    *) echo 'Unexpected model' >&2; exit 1 ;;
  esac
done
printf 'mock-a %d, mock-b %d\n' "$primary" "$secondary"
[[ $primary == 6 && $secondary == 2 ]]
