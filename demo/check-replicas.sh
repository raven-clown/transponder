#!/usr/bin/env bash
# Checks the demo with two replicas on Postgres (docker-compose.replicas.yml) from outside:
# both replicas serve calls from one store, the key "trial" runs out of its budget on both
# with the spend counted once, and a route made through the admin API on one replica is
# served by the other within 5 seconds. Run ./check.sh too for the rest of the demo.
set -euo pipefail

cd "$(dirname "$0")"
first="http://127.0.0.1:${DEMO_GATEWAY_PORT:-8080}"
second="http://127.0.0.1:${DEMO_GATEWAY_2_PORT:-8081}"
prometheus="http://127.0.0.1:${DEMO_PROMETHEUS_PORT:-9090}"
admin="Authorization: Bearer tp_demo_admin"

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

# on_postgres <gateway> succeeds when the replica's store is Postgres and healthy.
on_postgres() {
  curl -fsS -H "$admin" "$1/admin/v1/status" | grep -q '"store":{"kind":"postgres","healthy":true}'
}

# prometheus_has <promql> succeeds when the query has a result.
prometheus_has() {
  curl -fsS "$prometheus/api/v1/query" --data-urlencode "query=$1" | grep -q '"result":\[{'
}

# trial_used <gateway> prints what the key "trial" has used of its daily budget, as that
# replica sees it.
trial_used() {
  curl -fsS -H "Authorization: Bearer tp_demo_trial" "$1/v1/usage" | grep -o '"used_usd":"[^"]*"' | cut -d'"' -f4
}

# budget_spent_on_both succeeds when both replicas refuse a call of "trial" with 402 and see
# the same spend, no more than the budget. Each replica counting on its own would let the key
# spend its budget once per replica.
budget_spent_on_both() {
  local body='{"model":"fast","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}'
  for gateway in "$first" "$second"; do
    [ "$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer tp_demo_trial" -H "Content-Type: application/json" \
      -d "$body" "$gateway/v1/chat/completions")" = 402 ] || return 1
  done
  local one two
  one=$(trial_used "$first") && two=$(trial_used "$second") || return 1
  [ -n "$one" ] && [ "$one" = "$two" ] && awk -v used="$one" 'BEGIN { exit !(used <= 0.002) }'
}

wait_for 30 "the first replica runs on Postgres" on_postgres "$first"
wait_for 30 "the second replica runs on Postgres" on_postgres "$second"
wait_for 60 "Prometheus has answered calls from both replicas" prometheus_has \
  'count(sum by (instance) (transponder_requests_total{code="200"}) > 0) == 2'
wait_for 240 "the budget of trial ran out on both replicas, counted once" budget_spent_on_both

# A route made on the first replica, listed by the second.
name="replica-check-$(date +%s)-$RANDOM"
# route_id reads the id of the route $name from a route or a list of routes on stdin.
route_id() { grep -o "\"id\":\"[^\"]*\",\"position\":[0-9]*,\"match\":\"$name\"" | head -n 1 | cut -d'"' -f4; }
# Set before the route is made, so it is removed however the script ends; with no id from
# the answer, it is looked up by name.
id=""
remove_route() {
  [ -n "$id" ] || id=$(curl -fsS -H "$admin" "$first/admin/v1/routes" | route_id) || true
  [ -z "$id" ] || curl -fsS -o /dev/null -X DELETE -H "$admin" "$first/admin/v1/routes/$id" || true
}
trap remove_route EXIT
created=$(curl -fsS -X POST -H "$admin" -H "Content-Type: application/json" "$first/admin/v1/routes" \
  -d "{\"match\":\"$name\",\"targets\":[{\"provider\":\"steady\",\"model\":\"gpt-4o-mini\"}]}")
id=$(route_id <<<"$created") || true
served=""
for ((i = 0; i < 10; i++)); do
  if curl -fsS -H "Authorization: Bearer tp_demo_alice" "$second/v1/models" | grep -q "\"id\":\"$name\""; then
    served=1
    break
  fi
  sleep 0.5
done
[ -n "$served" ] || { echo "FAILED: the second replica did not list route $name, made on the first, within 5s" >&2; exit 1; }
echo "ok: a route made on the first replica is served by the second within 5s"

echo "the replicas work"
