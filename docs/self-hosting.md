# Serving your own models

This guide is for a team that runs open models on its own GPU servers and wants to give many people access to them through one API. By the end you have:

- one model name served by several vLLM, Ollama or llama.cpp servers, with the busiest server getting the fewest new calls
- a cloud model that takes over only when every server of your own has failed or is full
- a cap on each server, so none is sent more calls than it can batch, and a short queue in front of it
- servers that stop getting calls as soon as they stop answering, before a caller waits on them
- defaults and bounds for `max_tokens`, `temperature` and the like, set once for every caller
- an API key, a token allowance and a budget for each person or team
- two replicas of the gateway on one Postgres database

Every YAML block on this page is a whole config file. A test loads each of them with `transponder --config-test`, so they stay correct as transponder changes. Each key is described in full in the [configuration reference](configuration.md).

## Contents

- [One model on several servers](#one-model-on-several-servers)
- [A cloud model as the last tier](#a-cloud-model-as-the-last-tier)
- [Caps and the queue](#caps-and-the-queue)
- [Health checks](#health-checks)
- [Route params](#route-params)
- [Keys, budgets and token allowances](#keys-budgets-and-token-allowances)
- [Claude Code on your own models](#claude-code-on-your-own-models)
- [Two replicas on Postgres](#two-replicas-on-postgres)
- [Watching the pool](#watching-the-pool)

## One model on several servers

Start each server with the model, listening on an address the gateway can reach, and note the name it serves the model under and how many calls it batches at once. You need that number for the cap later.

```shell
# vLLM: listens on every address by default; serves the model as qwen3-32b, at most 16 sequences in one batch
vllm serve Qwen/Qwen3-32B --served-model-name qwen3-32b --max-num-seqs 16

# Ollama: listens on 127.0.0.1 unless OLLAMA_HOST says otherwise; 4 calls at once
OLLAMA_HOST=0.0.0.0 OLLAMA_NUM_PARALLEL=4 ollama serve
# then, in another shell, fetch the model it serves as qwen3:32b
ollama pull qwen3:32b

# llama.cpp: listens on 127.0.0.1 by default, and on 8080, as transponder does, so move both; 4 slots
llama-server -m qwen3-32b-q4_k_m.gguf --host 0.0.0.0 --port 8081 --parallel 4
```

Where Ollama already runs as a system service, `ollama serve` fails with the address in use: set `OLLAMA_HOST` and `OLLAMA_NUM_PARALLEL` in the service's environment instead, and restart it. Listen on the server's private address rather than `0.0.0.0` when it has a public one too.

Then give each server a provider and put them all in one route. Callers ask for `qwen3-32b`, and each target names the model the way its server knows it:

```yaml
providers:
  - {name: gpu1, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
  - {name: gpu2, type: vllm, base_url: "http://10.0.0.12:8000/v1"}
  - {name: mac1, type: ollama, base_url: "http://10.0.0.21:11434/v1"}
  - {name: cpu1, type: llamacpp, base_url: "http://10.0.0.31:8081/v1"}
routes:
  - match: qwen3-32b
    targets:
      - {provider: gpu1, tier: 1, weight: 4}
      - {provider: gpu2, tier: 1, weight: 4}
      - {provider: mac1, model: "qwen3:32b", tier: 1, weight: 1}
      - {provider: cpu1, tier: 2}
```

How the targets are picked:

- Lower tiers go first. `cpu1` is in tier 2, so it serves only when every tier-1 server has failed.
- Inside a tier, the target with the fewest calls running for its weight goes first: the lowest `(calls running + 1) / weight`, ties at random. Set the weight to how much each server can run at once compared with the others. Above, each vLLM server takes about four calls for every one on the Mac.
- Weight shares out calls that overlap. A call that arrives while nothing is running goes to the heaviest target, so with one call at a time `gpu1` or `gpu2` takes them all.
- Set `tier` on every target of a route or on none. A route with no tiers tries its targets in the order listed.
- A target that keeps failing goes last for a while (three failures in a row, 30 seconds, set by `settings.cooldown_failures` and `settings.cooldown`), and a failed call moves on to the next target, as described in [Fallback](../README.md#fallback).
- A stream that sends no first event within `settings.attempt_timeout`, 1 minute by default, moves on to the next target. A server that loads the model on its first call, as Ollama does after it unloads an idle one, can take longer: give its provider its own, such as `attempt_timeout: 3m`.

The same model in different formats, such as full weights on vLLM and a 4-bit GGUF on llama.cpp, does not answer exactly alike. Keep servers of one quality in one tier, and put a lower quality one in a tier of its own, as `cpu1` is above.

These types send the provider's `api_key` as a bearer token, and over plain `http` it crosses the network in the clear. If you start vLLM with `--api-key`, give the provider `api_key: ${VLLM_KEY}` and keep the servers on a private network.

Calls to `vllm`, `ollama`, `llamacpp` and `lmstudio` are recorded as free. Their tokens are still counted, which matters for [token allowances](#keys-budgets-and-token-allowances).

## A cloud model as the last tier

When every server of your own is down or full, a cloud model can serve instead of an error. Put it in the last tier:

```yaml
providers:
  - {name: gpu1, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
  - {name: gpu2, type: vllm, base_url: "http://10.0.0.12:8000/v1"}
  - {name: openai, type: openai, api_key: "${OPENAI_API_KEY}"}
routes:
  - match: qwen3-32b
    targets:
      - {provider: gpu1, tier: 1}
      - {provider: gpu2, tier: 1}
      - {provider: openai, model: gpt-4.1-mini, tier: 2}
```

- The cloud target is tried when both servers have failed on this call, or are at their cap (next section). A call never moves on after output has reached the caller.
- Its calls are priced, so they count against [budgets](#keys-budgets-and-token-allowances). With budgets on, every call on the route reserves at the cloud model's price before it runs, even one your own servers end up serving for free. `X-Transponder-Provider` on the answer and the `provider` of the usage record say which target served.
- Pick a cloud model that takes the same request fields as your own, or set [route params](#route-params) with it in mind. OpenAI's reasoning models, such as `gpt-5-mini`, refuse `temperature` and `max_tokens`.
- To keep a route on your own servers only, leave the cloud target out. A caller then gets the last server's error, or 429 `upstream_busy` when they were all full.

## Caps and the queue

A GPU server batches a fixed number of calls. Send it more and it queues them itself, where transponder cannot see them or move them to a server that is free. `max_concurrency` on a target caps the calls it runs at once, and `queue_timeout` on the route lets a call wait a while for a free slot instead of failing at once:

```yaml
providers:
  - {name: gpu1, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
  - {name: gpu2, type: vllm, base_url: "http://10.0.0.12:8000/v1"}
  - {name: openai, type: openai, api_key: "${OPENAI_API_KEY}"}
routes:
  - match: qwen3-32b
    queue_timeout: 20s
    max_queued: 200
    targets:
      - {provider: gpu1, tier: 1, weight: 2, max_concurrency: 16}
      - {provider: gpu2, tier: 1, weight: 1, max_concurrency: 8}
      - {provider: openai, model: gpt-4.1-mini, tier: 2}
```

- Set the cap to the server's batch size: `--max-num-seqs` for vLLM, `OLLAMA_NUM_PARALLEL` for Ollama, `--parallel` for llama.cpp.
- A call that finds a target full moves on to the next one without counting a failure against it, so a busy server never goes into cooldown. Above, a call that finds both servers full goes to `openai`.
- When every target a call has left is full, as when the route has no cloud tier or the cloud target failed too, the call waits up to `queue_timeout` for the first of them to free a slot. Waiting calls are served first in, first out. With `queue_timeout: 0s`, the default, or when the wait runs out, the caller gets 429 `upstream_busy` with `Retry-After: 1`, which the OpenAI and Anthropic SDKs retry. If a target failed on the way, the caller gets that failure instead. A full target whose provider could not take the request, such as a `/v1/messages` body the gateway cannot translate for these servers, is not waited for: the call moves on, or gets that refusal at once.
- With `max_queued: 200` and three replicas, up to 600 calls can wait on this route, even with shared slots in Postgres. Each replica rejects new calls that would wait once its own queue holds 200 calls.
- `settings.request_timeout`, 10 minutes by default, also ends the wait, with the same 429. Keep `queue_timeout` well under what your callers wait for before they give up.
- A slot is held from the start of an attempt to the end of its answer or stream, and is given back however the attempt ends, the caller leaving included.
- The slots belong to the provider and model, so two routes that send the same model to the same server share them. Give that target the same cap on every route that names it, or none on all of them. A route without a cap does not count its calls.
- Set caps once every replica runs a version that has them. An older replica serves the route uncapped.

### Caps with several replicas

Each replica counts its own slots, with Postgres as with SQLite and whatever `limits.store` is. Three replicas with `max_concurrency: 16` can send a server 48 calls at once. Divide the cap by the number of replicas: for three replicas in front of a server that batches 16, set `max_concurrency: 5`, and the server sees at most 15.

```yaml
store:
  postgres: postgres://transponder:${PGPASSWORD}@db.internal:5432/transponder?sslmode=require
secrets_key: ${SECRETS_KEY}
providers:
  - {name: gpu1, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
  - {name: gpu2, type: vllm, base_url: "http://10.0.0.12:8000/v1"}
routes:
  - match: qwen3-32b
    queue_timeout: 20s
    targets:
      # three replicas: 16 / 3 and 8 / 3, rounded down
      - {provider: gpu1, tier: 1, weight: 2, max_concurrency: 5}
      - {provider: gpu2, tier: 1, weight: 1, max_concurrency: 2}
```

Count the replicas that run at once during a rolling update too, or leave some room under the batch size for them.

Budgets, token allowances and rates are different: with Postgres they are shared by every replica, unless you set `limits.store: memory`, which keeps them in each process so that each replica allows the whole of each limit.

The queue is per replica too: a call waits on the replica it reached.

## Health checks

Without a health check, a dead server is found by the calls sent to it: each one waits for a connection error or a timeout, then falls back. A health check finds it first. Give the provider an `interval`:

```yaml
providers:
  - name: gpu1
    type: vllm
    base_url: "http://10.0.0.11:8000/v1"
    health_check: {interval: 10s}
  - name: gpu2
    type: vllm
    base_url: "http://10.0.0.12:8000/v1"
    health_check: {interval: 10s}
  - name: mac1
    type: ollama
    base_url: "http://10.0.0.21:11434/v1"
    health_check: {interval: 10s, path: /models}
routes:
  - match: qwen3-32b
    targets:
      - {provider: gpu1, tier: 1}
      - {provider: gpu2, tier: 1}
      - {provider: mac1, model: "qwen3:32b", tier: 2}
```

- Each replica sends `GET {base_url}{path}` every interval, with no key and none of the provider's `headers`. `path` defaults to `/models`, which vLLM, Ollama and llama.cpp all serve under `/v1`.
- Any answer below 500 passes, so a vLLM started with `--api-key` that answers 401 to the probe is up. No answer, a timeout or a 5xx fails. A probe gives up after the interval or 10 seconds, whichever is shorter.
- By default, two failed probes in a row mark the provider down, as `down_after` sets it. Its targets then go last in every route, whatever their tier, until one probe passes. A down provider is still tried when everything else has failed.
- `down_after` and `up_after` change those counts. A GPU server that drops a probe now and then under load stays up with `down_after: 3`, and one that answers before its model is loaded stays down until `up_after: 2` probes pass in a row.
- A provider starts up, so a gateway that starts before its servers serves the first calls.
- Probes start, stop and reset with the config: a provider added through the admin API is probed within one interval.

A server that is loading a model often refuses connections or answers 503, so it shows as down until it is ready, which is what you want.

## Route params

`params` on a route fills in what a caller leaves out and bounds what they send, so one caller cannot ask your servers for 32,000 tokens at temperature 2:

```yaml
providers:
  - {name: gpu1, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
  - {name: gpu2, type: vllm, base_url: "http://10.0.0.12:8000/v1"}
  - {name: openai, type: openai, api_key: "${OPENAI_API_KEY}"}
routes:
  - match: qwen3-32b
    params:
      max_tokens: {default: 1024, max: 4096}
      temperature: {default: 0.7, min: 0, max: 1.2}
      top_p: {max: 0.95}
    targets:
      - {provider: gpu1, tier: 1}
      - {provider: gpu2, tier: 1}
      - {provider: openai, model: gpt-4.1-mini, tier: 2}
```

- A field the caller did not send gets its `default`. A value above `max` or below `min` is set to that bound. Nothing is refused: a caller who asks for more is served with less.
- The fields are `max_tokens`, `temperature`, `top_p`, `top_k` and `reasoning_effort`. The [reference](configuration.md#route-params) lists which request fields of each API they act on.
- Params apply before limits estimate the call, so a default `max_tokens` is what token allowances reserve. A profile's `llm.max_output_tokens` applies after, so the lower of the two wins.

> [!WARNING]
> A default reaches every target of the route, fallback targets included. Set only fields that every target accepts. Above, `gpt-4.1-mini` takes `temperature` and `max_tokens`; OpenAI's reasoning models, such as `gpt-5-mini`, refuse both, so with one of those as the cloud tier, every call that falls back to it would fail. Leave such fields out of `params`, or give the cloud model a route of its own.

## Keys, budgets and token allowances

Each person or service gets an API key named after them. A key counts as `user:<key name>` and `key:<key name>`, and as `team:<name>` for each team it is given. Make keys from the command line, with the gateway's config:

```shell
transponder keys create --config transponder.yaml --name alice --team research
transponder keys create --config transponder.yaml --name ci-bot --team platform
transponder keys create --config transponder.yaml --name guest --expires-in 168h
```

`--expires-in` takes a Go duration and `--expires-at` an RFC 3339 time, for a key that should stop working on its own, such as a guest's for a week. `transponder keys list --config transponder.yaml` shows every key's name, role, teams, disabled flag, expiry and last four characters, and `transponder keys disable --name guest` switches one off at once, with `keys enable` to bring it back. These work on the store directly, so they still work when the admin API is down or no admin key is left.

or through the admin API, with an admin key:

```shell
curl localhost:8080/admin/v1/keys -H "Authorization: Bearer $ADMIN_KEY" \
  -d '{"name": "bob", "role": "member", "teams": ["research"]}'
```

Each prints the key's secret once. People who sign in with your OIDC provider need no key: their user id and teams come from the token's claims. See [Sign-in and roles](../README.md#sign-in-and-roles).

Then set what each of them may use:

```yaml
providers:
  - {name: gpu1, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
  - {name: gpu2, type: vllm, base_url: "http://10.0.0.12:8000/v1"}
  - {name: openai, type: openai, api_key: "${OPENAI_API_KEY}"}
routes:
  - match: qwen3-32b
    allow: ["team:research", "team:platform", "role:admin"]
    targets:
      - {provider: gpu1, tier: 1}
      - {provider: gpu2, tier: 1}
      - {provider: openai, model: gpt-4.1-mini, tier: 2}

budgets:
  - {subject: "user:*", period: monthly, limit_usd: 5}
  - {subject: "team:research", period: monthly, limit_usd: 200}

default_profile: member
profiles:
  - name: member
    limits:
      requests: {rate: 30/m, concurrency: 2}
      llm.tokens: {per_day: 200000, per_month: 3000000}
      llm.max_output_tokens: 4096
  - name: research
    limits:
      requests: {rate: 60/m, concurrency: 4}
      llm.tokens: {per_day: 1000000, per_month: 15000000}
      llm.max_output_tokens: 8192
  - name: batch
    limits:
      requests: {concurrency: 8}
      llm.tokens: {per_day: 5000000}
profile_bindings:
  - {subject: "team:research", profile: research}
  - {subject: "key:ci-bot", profile: batch}
```

- `allow` says who may call the route at all. Others get 403 `route_forbidden`.
- **Budgets** cap spend in USD, so they limit paid calls only: a call to a route whose targets are all free, such as `vllm` or `ollama`, is not refused by a budget. A call on a route with a cloud tier may end up paid, so it reserves the price of the route's dearest target before it runs, here `gpt-4.1-mini`, and settles at what the target that answered cost. Once a budget has no room for that reservation, calls on this route get 402 `budget_exceeded`, even those your own servers would have served. Above, the cloud fallback can cost each user $5 a month and the research team $200 together. To keep your own servers open to someone whose budget is spent, give them a route without the cloud tier, and share GPU time with token allowances.
- **Token allowances** (`llm.tokens`) count every call, your own servers included, so they are how you share GPU time. A spent allowance is 402 `quota_exceeded`.
- **`requests.concurrency`** caps the calls one caller runs at once, so one person's batch job cannot take every slot of the pool. Over it: 429 `concurrency_limited`.
- A caller gets the profile bound to their key, else to their user, else to the first of their teams that has one, else `default_profile`. Above, `alice` and `bob` get `research` from their team, `ci-bot` gets `batch` from its key before its team is looked at, and everyone else gets `member`.
- `GET /v1/usage` shows callers what they have left, and `GET /admin/v1/usage?group_by=user` shows you what each spent and used.

Budgets, profiles and bindings can also be made through the admin API, without a restart. See [Limits](../README.md#limits).

## Claude Code on your own models

Claude Code speaks the Anthropic API, and transponder translates it for a route of your own servers, tools and images included:

```shell
ANTHROPIC_BASE_URL=http://localhost:8080 ANTHROPIC_AUTH_TOKEN=$TRANSPONDER_KEY ANTHROPIC_MODEL=qwen3-32b claude
```

- Claude Code asks `POST /v1/messages/count_tokens` how full its context is. A route with no Anthropic target answers from a local estimate, marked `X-Transponder-Estimated: true`, instead of 404. It counts each image and document as 1000 tokens, runs high on non-ASCII text and can run low on dense code, so leave the model some room below its real context window.
- Features only Anthropic has, such as its server tools, PDF documents and images inside tool results, are refused on these routes with a 400.
- If your servers can take more than a minute to start answering, as a large model does while it loads or works through a long prompt, raise `attempt_timeout` on their providers. Otherwise the call moves on to the next target that could take it, such as the cloud tier.

## Two replicas on Postgres

One replica on SQLite serves a lot of traffic, but a second one lets you restart either without dropping calls. Point both at one Postgres database, with the same config and the same `secrets_key`:

```yaml
store:
  postgres: postgres://transponder:${PGPASSWORD}@db.internal:5432/transponder?sslmode=require
secrets_key: ${SECRETS_KEY}
limits:
  on_store_error: local
settings:
  shutdown_delay: 5s
providers:
  - name: gpu1
    type: vllm
    base_url: "http://10.0.0.11:8000/v1"
    health_check: {interval: 10s}
  - name: gpu2
    type: vllm
    base_url: "http://10.0.0.12:8000/v1"
    health_check: {interval: 10s}
  - {name: openai, type: openai, api_key: "${OPENAI_API_KEY}"}
routes:
  - match: qwen3-32b
    queue_timeout: 20s
    params:
      max_tokens: {default: 1024, max: 4096}
    targets:
      # two replicas, each with half of what the servers batch: 16 and 8
      - {provider: gpu1, tier: 1, weight: 2, max_concurrency: 8}
      - {provider: gpu2, tier: 1, weight: 1, max_concurrency: 4}
      - {provider: openai, model: gpt-4.1-mini, tier: 2}
budgets:
  - {subject: "user:*", period: monthly, limit_usd: 5}
default_profile: member
profiles:
  - name: member
    limits:
      requests: {concurrency: 2}
      llm.tokens: {per_day: 200000}
```

Put both behind one load balancer that checks `/readyz`. What the replicas share and what each keeps to itself:

| Shared through Postgres | Kept per replica |
|---|---|
| API keys, usage records and the audit log | The calls running on each target, which pick the least busy one |
| Providers, routes, budgets and profiles made through the admin API, live on both within 2 seconds | Cooldowns and health checks: each replica probes every provider itself |
| Budgets, token allowances, rates and concurrency per caller | The slots of each target's `max_concurrency`, so divide it by the replicas |
| | The queue: a call waits on the replica it reached |

- `secrets_key` seals provider keys stored through the admin API. Generate one with `openssl rand -base64 32` and give every replica the same value.
- `limits.on_store_error: local`, the default, keeps the limits working when Postgres is unreachable, with each replica counting its share of every budget, allowance and per-caller limit. `deny` answers 503 `overloaded` instead to a call that needs the counters. A call whose targets are all free checks no budget, so where budgets are its only limits it still runs. Either way, a caller with an API key needs the key looked up in the store, so while Postgres is down every key caller gets 503 `store_unavailable` with `Retry-After: 5`. Only callers who sign in with an OIDC token are still served, so a highly available Postgres matters more than this setting.
- `settings.shutdown_delay` keeps a stopping replica serving while `/readyz` answers 503, so the load balancer moves callers to the other one first. Set it a little above how long your load balancer takes to notice.
- Each replica probes each server, so two replicas with `interval: 10s` send a probe about every 5 seconds between them.

The [demo](../demo/README.md) runs this setup with Docker Compose: `docker-compose.replicas.yml` starts two replicas on one Postgres.

## Watching the pool

`GET /metrics` serves these for the pool, among the [rest](../README.md#metrics):

| Metric | What it shows |
|---|---|
| `transponder_upstream_inflight{provider,model}` | Calls running on each target on this replica |
| `transponder_upstream_up{provider}` | 1 while a probed provider passes its health checks, 0 once it is down |
| `transponder_queued_requests{route}` | Calls waiting for a slot |
| `transponder_queue_wait_seconds{route,outcome}` | How long calls waited for a slot; `outcome="slot"` for the ones a target took, `busy` for the ones answered 429 |
| `transponder_fallbacks_total{reason="busy"}` | Calls that moved on because a target was full |
| `transponder_limited_total{reason="upstream_busy"}` | Calls that got 429 because every target stayed full |

A queue that is often long, or many `upstream_busy` answers, means the pool needs another server or a larger cap. Many `busy` fallbacks to a cloud tier means the same, and shows up in your cloud bill.

Two admin endpoints show a replica's own view:

```shell
# the order a call for qwen3-32b would try its targets in now
curl "localhost:8080/admin/v1/routes/resolve?model=qwen3-32b" -H "Authorization: Bearer $ADMIN_KEY"

# calls running, caps, queues and the last health check of each target
curl localhost:8080/admin/v1/status -H "Authorization: Bearer $ADMIN_KEY"
```

[docs/failure-modes.md](failure-modes.md) says what happens, and which test checks it, when a server dies mid-pool, every server is full, or a probe hangs.
