#!/usr/bin/env bash
# Checks a running demo from outside: the gateway's metrics pass Prometheus's own linter,
# Prometheus has every number the dashboard shows, Grafana has the dashboard and Jaeger has
# the traces. Then it stops gpu-slow, checks that the pool serves calls without it, and starts
# it again. CI runs this after `docker compose up`; you can too.
set -euo pipefail

cd "$(dirname "$0")"
gateway="http://127.0.0.1:${DEMO_GATEWAY_PORT:-8080}"
prometheus="http://127.0.0.1:${DEMO_PROMETHEUS_PORT:-9090}"
grafana="http://127.0.0.1:${DEMO_GRAFANA_PORT:-3000}"
jaeger="http://127.0.0.1:${DEMO_JAEGER_PORT:-16686}"

# wait_for <seconds> <what> <command...> runs the command once a second until it succeeds.
wait_for() {
  local limit=$1 what=$2
  shift 2
  for ((i = 0; i < limit; i++)); do
    if "$@" >/dev/null 2>&1; then
      echo "ok: $what"
      return 0
    fi
    sleep 1
  done
  echo "FAILED after ${limit}s: $what" >&2
  return 1
}

# above_zero <promql> succeeds when the query has a result greater than zero.
above_zero() {
  curl -fsS "$prometheus/api/v1/query" --data-urlencode "query=($1) > 0" | grep -q '"result":\[{'
}

# upstream_up <provider> <0|1> succeeds when transponder_upstream_up{provider="..."} is that
# value on every replica: 1 while its health checks pass, 0 once they have failed.
upstream_up() {
  local agg=min
  [ "$2" = 0 ] && agg=max
  curl -fsS "$prometheus/api/v1/query" \
    --data-urlencode "query=$agg(transponder_upstream_up{provider=\"$1\"}) == $2" | grep -q '"result":\[{'
}

status() {
  curl -s -o /dev/null -w '%{http_code}' "$@"
}

# traced_with_usage <operation> succeeds when Jaeger has a trace of that operation whose
# spans carry tokens and cost.
traced_with_usage() {
  local traces
  traces=$(curl -fsS -G "$jaeger/api/v3/traces" \
    --data-urlencode "query.service_name=transponder" \
    --data-urlencode "query.operation_name=$1" \
    --data-urlencode "query.start_time_min=2000-01-01T00:00:00Z" \
    --data-urlencode "query.start_time_max=2100-01-01T00:00:00Z" \
    --data-urlencode "query.search_depth=20") || return 1
  grep -q '"gen_ai.usage.output_tokens"' <<<"$traces" && grep -q '"transponder.cost_usd"' <<<"$traces"
}

wait_for 60 "Prometheus has answered requests" above_zero 'sum(transponder_requests_total{code="200"})'
wait_for 60 "Prometheus has Responses API calls" above_zero 'sum(transponder_requests_total{endpoint="responses"})'
wait_for 30 "Prometheus has request durations" above_zero 'sum(transponder_request_duration_seconds_count)'
wait_for 30 "Prometheus has tokens" above_zero 'sum(transponder_tokens_total)'
wait_for 30 "Prometheus has cost" above_zero 'sum(transponder_cost_usd_total)'
wait_for 30 "Prometheus has provider latency" above_zero 'sum(transponder_upstream_duration_seconds_count)'
wait_for 120 "Prometheus has fallbacks" above_zero 'sum(transponder_fallbacks_total)'
wait_for 120 "Prometheus has calls over a rate" above_zero 'sum(transponder_limited_total{reason="rate_limited"})'
wait_for 180 "Prometheus has calls over a budget" above_zero 'sum(transponder_limited_total{reason="budget_exceeded"})'
wait_for 120 "Prometheus has calls refused by a route" above_zero 'sum(transponder_requests_total{code="403"})'

[ "$(status "$gateway/metrics")" = 401 ] || { echo "FAILED: /metrics on the gateway's port answers without a key" >&2; exit 1; }
echo "ok: /metrics on the gateway's port needs a key"

curl -fsS -H "Authorization: Bearer tp_demo_viewer" "$gateway/metrics" |
  docker compose exec -T prometheus promtool check metrics
echo "ok: promtool accepts the gateway's metrics"

wait_for 30 "Grafana has the dashboard" curl -fsS "$grafana/api/dashboards/uid/transponder"
wait_for 60 "Jaeger has traces from transponder" bash -c "curl -fsS '$jaeger/api/v3/services' | grep -q '\"transponder\"'"
wait_for 60 "Jaeger has Responses API calls with tokens and cost" traced_with_usage "POST /v1/responses"

# The pool: both servers serve calls of local-pool, and the bursts fill it until calls wait.
wait_for 180 "gpu-fast served calls" above_zero 'sum(transponder_upstream_duration_seconds_count{provider="gpu-fast"})'
wait_for 180 "gpu-slow served calls" above_zero 'sum(transponder_upstream_duration_seconds_count{provider="gpu-slow"})'
wait_for 180 "Prometheus has calls that waited for a slot" above_zero 'sum(transponder_queue_wait_seconds_count{route="local-pool"})'
wait_for 30 "the health checks find gpu-fast up" upstream_up gpu-fast 1
wait_for 30 "the health checks find gpu-slow up" upstream_up gpu-slow 1

# pool_call succeeds when a call to local-pool gets 200 from a server other than gpu-slow.
pool_call() {
  local headers
  headers=$(curl -fsS -o /dev/null -D - "$gateway/v1/chat/completions" -H "Authorization: Bearer tp_demo_alice" \
    -d '{"model":"local-pool","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}') || return 1
  grep -qi '^x-transponder-provider: ' <<<"$headers" && ! grep -qi '^x-transponder-provider: gpu-slow' <<<"$headers"
}

# Stop gpu-slow, and start it again however this script ends, so the demo goes on as before.
trap 'docker compose start gpu-slow >/dev/null 2>&1 || true' EXIT
docker compose stop gpu-slow >/dev/null 2>&1 || { echo "FAILED: docker compose stop gpu-slow" >&2; exit 1; }
echo "ok: gpu-slow stopped"
wait_for 60 "the health checks find gpu-slow down" upstream_up gpu-slow 0
for i in 1 2 3 4 5; do
  pool_call || { echo "FAILED: call $i to local-pool with gpu-slow down" >&2; exit 1; }
done
echo "ok: calls to local-pool succeed on the rest of the pool with gpu-slow down"
docker compose start gpu-slow >/dev/null 2>&1 || { echo "FAILED: docker compose start gpu-slow" >&2; exit 1; }
trap - EXIT
wait_for 60 "the health checks find gpu-slow up again" upstream_up gpu-slow 1

echo "the demo works"
