#!/usr/bin/env bash
# Run after at least one successful chat against the Compose gateway.
set -euo pipefail
grafana="http://127.0.0.1:${INFERGATE_GRAFANA_PORT:-3000}"
prometheus="$grafana/api/datasources/proxy/uid/infergate-prometheus/api/v1/query"

query() {
  curl -fsS --max-time 5 --get --data-urlencode "query=$1" "$prometheus" |
    jq -e '.status == "success" and (.data.result | type == "array")' >/dev/null
}

for attempt in {1..30}; do
  if curl -fsS --max-time 5 --get --data-urlencode 'query=sum(infergate_requests_total{status="200",job="infergate"}) > 0 and on() (up{job="infergate"} == 1)' "$prometheus" |
      jq -e '.status == "success" and (.data.result | length > 0)' >/dev/null; then
    break
  fi
  if [[ $attempt == 30 ]]; then
    echo 'Grafana could not see a successful chat on a healthy target' >&2
    exit 1
  fi
  sleep 1
done

dashboard=$(curl -fsS --max-time 5 "$grafana/api/dashboards/uid/infergate-operations")
jq -e '.dashboard.panels | length >= 20 and all(.targets | length > 0)' <<<"$dashboard" >/dev/null
jq -er '.dashboard.panels[].targets[].expr' <<<"$dashboard" |
  while IFS= read -r expr; do
    query "$expr" || { echo "Dashboard query failed: $expr" >&2; exit 1; }
  done
echo 'Grafana can query the gateway scrape and all operations panels.'
