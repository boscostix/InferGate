#!/usr/bin/env bash
# Run against the local tenant overlay with cache enabled and a mock provider.
set -euo pipefail
base="http://127.0.0.1:${INFERGATE_SERVER_PORT:-8080}"
admin() {
  curl -fsS --max-time 10 -H "Authorization: Bearer ${INFERGATE_ADMIN_KEY:?}" \
    -H 'Content-Type: application/json' "$base/admin/v1/$1" "${@:2}"
}

id=$(admin tenants -d '{"name":"smoke","allowed_models":["auto"]}' | jq -er '.id')
credential=$(admin "tenants/$id/keys" -X POST)
key_id=$(jq -er '.id' <<<"$credential")
key=$(jq -er '.key' <<<"$credential")
trap 'admin "keys/$key_id" -X DELETE >/dev/null' EXIT

for state in miss hit; do
  curl -fsS --max-time 10 -D - -o /dev/null "$base/v1/chat/completions" \
    -H "Authorization: Bearer $key" -H 'X-InferGate-Cache: allow' \
    -H 'Content-Type: application/json' \
    -d '{"model":"auto","messages":[{"role":"user","content":"x"}],"max_tokens":32}' |
    grep -i "^x-infergate-cache: $state" >/dev/null
done
admin "usage?tenant_id=$id" |
  jq -e '.data[0] | .requests == 2 and .provider_attempts == 1 and .cache_hits == 1 and .incomplete_requests == 0'
