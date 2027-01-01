# Configuration reference

Every setting transponder reads, with its default and its environment variable. The tables are checked against the code by `TestConfigReference` in `internal/config`, so a key that is added, renamed or given a new default fails the build until this page says so.

For a guided start, read the [README](../README.md) first, and for a pool of your own GPU servers, the [self-hosting guide](self-hosting.md). This page is the lookup.

## Contents

- [Where settings come from](#where-settings-come-from)
- [Command line](#command-line)
- [Server](#server)
- [Store and secrets](#store-and-secrets)
- [Sign-in with OIDC](#sign-in-with-oidc)
- [Providers](#providers)
- [Routes](#routes)
- [Calls to providers](#calls-to-providers)
- [Budgets](#budgets)
- [Limit profiles](#limit-profiles)
- [Limit counters](#limit-counters)
- [Tracing](#tracing)
- [Other environment variables](#other-environment-variables)
- [A full example](#a-full-example)

## Where settings come from

transponder starts with no config at all: SQLite in the working directory, a one-time admin key on stderr, and the built-in `echo` provider answering every model. Everything else comes from three places:

1. **The YAML file** named by `--config`. An unknown key is an error, so a typo does not go unnoticed.
2. **Environment variables** that start with `TRANSPONDER_`. They override the file. The name is the key's path in capitals with `__` (two underscores) between levels: `store.postgres` is `TRANSPONDER_STORE__POSTGRES`. Lists and maps (`providers`, `routes`, `otel.headers` and the like) can only be set in the file. A variable that names no key is ignored, since platforms such as Kubernetes set `TRANSPONDER_PORT` and similar for a service of the same name.
3. **The admin API.** Providers, routes, budgets and profiles can also be made under `/admin/v1/` and are stored in the database. Those from the file are stored at start with `"source": "file"` and are read-only through the API. See [Admin API](../README.md#admin-api).

`${NAME}` and `$NAME` in the file are replaced from the environment after the YAML is parsed, so a value is used whole: a `#`, a quote or a newline in a password stays part of it. A missing variable is an error that names it. Comments are never expanded. A variable fills in part of one value; it cannot add keys or list items. A `$` followed by a letter, a digit, `_`, `{` or one of `$*#@!?-` starts a variable, and there is no escape for it, so a value with such a `$` in it, such as a password, belongs in a variable of its own.

> [!IMPORTANT]
> Up to v0.2.4, a variable whose value held YAML, such as a list of providers in one variable, was spliced into the file before it was parsed. v0.3.0 expands variables inside values only. Move such lists into the file and keep only the secrets in variables.

Durations are written as Go durations: `30s`, `1m`, `10m`, `1h30m`.

Check a file without starting the server, opening a port or creating a database:

```shell
transponder --config-test --config transponder.yaml
```

## Command line

| Flag or command | What it does |
|---|---|
| `--config <file>` | The YAML file to read. Without it, only defaults and environment variables apply. |
| `--config-test` | Loads the config and builds every provider and route, prints `transponder: config ok` and exits 0, or prints the error and exits 1. |
| `--version` | Prints the version, the commit and the build time. |
| `--check-update` | Lists newer releases, how urgent each is, and which changes touch this config, then exits. It reads the public release list on GitHub and nothing else. |
| `transponder keys create --config <file> --name <name> [--role admin\|viewer\|member] [--team <team>]... [--expires-in <duration> \| --expires-at <time>]` | Creates an API key in the store the config names, with an audit record whose actor is `cli`, and prints only its secret to stdout, then exits 0. `--role` defaults to `member`, and `--team` may be given more than once. `--expires-in` takes a Go duration such as `720h` and ends the key that long from now, and `--expires-at` takes an RFC 3339 time; give at most one, and without either the key does not expire. A name already in use, a bad name, a bad role, a bad or non-positive duration, a bad time, or a time in the past prints an error to stderr and exits 1, and nothing is written. With SQLite, a database file that does not exist yet is refused the same way, naming the path, so a wrong `store.sqlite` cannot put the key in a new, empty database; start the gateway once first. Use it to make the first admin key from a script, with `bootstrap_admin_key: false`. |
| `transponder keys list --config <file> [--json]` | Prints each key's name, role, teams, disabled flag, expiry and last four characters, one key per line, or a JSON array with `--json`. It never prints a secret or hash. Keys declared in the file are listed too. |
| `transponder keys disable --config <file> --name <name>` and `transponder keys enable --config <file> --name <name>` | Switch a key off or back on, with an audit record whose actor is `cli`, then exit 0. An unknown name exits 1 and writes nothing, and so does a key declared in the file. They skip the `last_admin` check, so they work when the admin API is locked out, and they print a warning to stderr when no usable admin key is left. With SQLite, a missing database file is refused as `keys create` refuses it. |
| `transponder secrets rotate --config <file>` | Seals every stored provider key and header value again under `secrets_key`, for after `secrets_key` changed. A version without `providers[].headers` seals only the keys. See [Provider keys at rest](../README.md#provider-keys-at-rest). |

## Server

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `listen_addr` | `:8080` | `TRANSPONDER_LISTEN_ADDR` | Address of the gateway and the admin API. |
| `ops_listen_addr` | none | `TRANSPONDER_OPS_LISTEN_ADDR` | A second address that also serves `/healthz`, `/readyz` and `/metrics`, where `/metrics` needs no key. Keep it inside your network. |
| `settings.shutdown_delay` | `0s` | `TRANSPONDER_SETTINGS__SHUTDOWN_DELAY` | After a stop signal, how long `/readyz` answers 503 `{"status":"draining"}` on both ports while calls are still served, before the listener closes and open calls get `settings.shutdown_timeout` (default `10s`) to finish. Set it a little above how long your load balancer takes to drop an unready replica, such as `5s`. In Kubernetes, keep `shutdown_delay` plus `shutdown_timeout` under `terminationGracePeriodSeconds`, with a few seconds to spare. A second Ctrl+C stops at once. |
| `bootstrap_admin_key` | `true` | `TRANSPONDER_BOOTSTRAP_ADMIN_KEY` | When the store has no usable admin key, start makes one and prints it once to stderr. With `false`, start makes none and logs one warning, shown at every `log_level` but `error`, saying to run `transponder keys create` with the gateway's config and naming the store, so no admin secret reaches a log pipeline. No key is printed either way when `auth.oidc.role_mapping` names an `admin`. |
| `log_level` | `info` | `TRANSPONDER_LOG_LEVEL` | `debug`, `info`, `warn` or `error`. Logs are JSON on stdout. |
| `update_check` | `false` | `TRANSPONDER_UPDATE_CHECK` | At start and once a day, logs one `update available` line when a newer release is out. Off by default. |
| `log_requests` | `false` | `TRANSPONDER_LOG_REQUESTS` | Logs one `call` line per call, with its request id, endpoint, route, provider, model, status, duration, tokens, cost, user and key name. Never the prompt, the answer or a provider error. Off by default. |

## Store and secrets

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `store.sqlite` | `./transponder.db` | `TRANSPONDER_STORE__SQLITE` | Path of the SQLite file, for one replica. Used when `store.postgres` is not set. |
| `store.postgres` | none | `TRANSPONDER_STORE__POSTGRES` | A `postgres://` URL or `key=value` connection string, for several replicas sharing keys, config, usage and limits. Needs Postgres 15 or later. Takes pool settings such as `pool_max_conns=20`. Set only one of `store.sqlite` and `store.postgres`. |
| `secrets_key` | generated into `transponder.key` next to a SQLite file; none with Postgres | `TRANSPONDER_SECRETS_KEY` | 32 bytes, as base64 or 64 hex digits, that seal provider keys stored through the admin API with AES-256-GCM. With Postgres, set the same value on every replica. |
| `previous_secrets_key` | none | `TRANSPONDER_PREVIOUS_SECRETS_KEY` | The old `secrets_key`, still read while `transponder secrets rotate` seals the stored keys again. Remove it afterwards. |

## Sign-in with OIDC

API keys always work. These keys let callers also sign in with a token from an OpenID Connect provider. Sign-in is off while `auth.oidc.issuer` is empty.

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `auth.oidc.issuer` | none | `TRANSPONDER_AUTH__OIDC__ISSUER` | The `iss` claim. The signing keys are found through its discovery document. |
| `auth.oidc.audience` | none, needed with an issuer | `TRANSPONDER_AUTH__OIDC__AUDIENCE` | A value the token's `aud` must hold, so tokens issued for another service are refused. |
| `auth.oidc.jwks_url` | from the discovery document | `TRANSPONDER_AUTH__OIDC__JWKS_URL` | Where the signing keys are, for an issuer without a discovery document. |
| `auth.oidc.user_claim` | `sub` | `TRANSPONDER_AUTH__OIDC__USER_CLAIM` | The claim with the user id, such as `email` or `preferred_username`. |
| `auth.oidc.teams_claim` | `groups` | `TRANSPONDER_AUTH__OIDC__TEAMS_CLAIM` | The claim with the user's teams. |
| `auth.oidc.roles_claim` | none | `TRANSPONDER_AUTH__OIDC__ROLES_CLAIM` | The claim `role_mapping` reads. A dotted name such as `realm_access.roles` reads a nested claim. |
| `auth.oidc.role_mapping` | none: everyone is `member` | file only | A map from a value of `roles_claim` to `admin`, `viewer` or `member`. A token gets the highest role any of its values maps to. |
| `auth.oidc.clock_skew` | `1m` | `TRANSPONDER_AUTH__OIDC__CLOCK_SKEW` | How far a token's `exp`, `nbf` and `iat` may be off. |

## Providers

Each item of `providers` is one backend. The [provider table](../README.md#providers) lists every type, its default base URL and what it supports.

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `providers[].name` | none, needed | file only | The name routes use to send calls to it. |
| `providers[].type` | none, needed | file only | The provider type, such as `openai`, `anthropic`, `gemini` or `ollama`. |
| `providers[].base_url` | the type's own | file only | Where the API is. Needed for `cloudflare`. |
| `providers[].api_key` | none | file only | The key sent to the provider. Use `${VAR}` to keep it out of the file. With a `base_url` on plain `http`, as for a local server, it goes over the wire in the clear. |
| `providers[].headers` | none | file only | Headers sent on every call to the provider, as a map of name to value, such as `cf-aig-authorization: Bearer ${CF_AIG_TOKEN}` for an authenticated Cloudflare AI Gateway or `X-Title` for OpenRouter. They travel with `api_key`, so a secret one belongs behind `https` too. A call that already carries a header of the same name, such as an `anthropic-beta` the caller sent, keeps its own. A header transponder or Go's HTTP client sets itself (`Authorization`, `x-api-key`, `x-goog-api-key`, `anthropic-version`, `Content-Type`, `Content-Length`, `Transfer-Encoding`, `Accept-Encoding`, `Connection`, `Keep-Alive`, `Proxy-Connection`, `Proxy-Authorization`, `TE`, `Trailer`, `Upgrade`, `Host`, `X-Request-Id`, `traceparent`, `tracestate`), a name that is not an HTTP token, or a value with a line break is refused at load. A version without `providers[].headers` sends no headers set through the admin API, but still reads the provider's key. |
| `providers[].attempt_timeout` | `settings.attempt_timeout` | file only | How long a stream from this provider may take to send its first event, or a call that is not streamed its response headers, before the next target is tried, such as `3m` for a local server that loads a large model on its first call, or `15s` for a cloud API you would rather skip than wait on. `settings.request_timeout` still bounds the whole call. `0s` or below is refused at load, naming the provider. A version without it uses `settings.attempt_timeout` for every provider. |
| `providers[].health_check.interval` | no health check | file only | How often each replica probes the provider, at least `1s`. A probe is `GET {base_url}{path}` with no key and none of `headers`, and gives up after the interval or 10s, whichever is shorter. |
| `providers[].health_check.path` | `/models` | file only | The path probed, starting with `/`, joined to `base_url` (or the type's default). |
| `providers[].health_check.down_after` | `2` | file only | Failed probes in a row that mark the provider down. A whole number of at least 1; `0` or below is refused at load, naming the provider. |
| `providers[].health_check.up_after` | `1` | file only | Passed probes in a row that mark a down provider up again, so a server that answers once while its model loads stays down. A whole number of at least 1; `0` or below is refused at load, naming the provider. |

Calls to a provider follow a redirect only to the same host and port (a port left out counts as the scheme's default, and `http` on 80 may move to `https` on 443), and never from `https` to `http`, so neither `api_key` nor `headers` reaches another server. A redirect elsewhere fails that attempt like an unreachable provider, and the route moves on to its next target.

A probe passes on any answer below 500, so an API that refuses a probe without a key is still up. `down_after` failed probes in a row (no answer, a timeout or a 5xx) mark the provider down; `up_after` passed probes in a row mark it up again. Its targets go last in every route while it is down. A provider starts up, so a gateway that starts before its servers does not refuse the first calls. `transponder_upstream_up{provider}` is 1 or 0 for each probed provider, and `GET /admin/v1/status` shows the last probe in `upstreams`.

```yaml
providers:
  - name: gpu1
    type: vllm
    base_url: "http://10.0.0.11:8000/v1"
    health_check: {interval: 10s}
  - name: local
    type: ollama
    base_url: "http://10.0.0.12:11434/v1"
    health_check: {interval: 5s}
routes:
  - match: qwen3-32b
    targets:
      - {provider: gpu1, tier: 1}
      - {provider: local, model: "qwen3:32b", tier: 1}
```

## Routes

[docs/self-hosting.md](self-hosting.md) walks through tiers, caps, the queue, health checks and params for a pool of your own servers.

Routes are tried in order and the first whose `match` fits the requested model wins. A route's targets are tried in order until one answers. A file whose route can never match, because an earlier route has the same `match`, is `*`, or is a pattern that matches its model name (`gpt-*` before `gpt-4o`), does not load, so give each set of callers its own model name, put a model name before a pattern that matches it, and put `*` last. `GET /v1/models` follows the same rule: a model is listed only for callers the first route matching its name lets in, so a route shadowed by an earlier pattern route the caller cannot use is not listed.

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `routes[].match` | none, needed | file only | A model name, or a pattern with `*`, such as `claude-*` or `*`. |
| `routes[].allow` | everyone with a key or token | file only | Who may call the route: `user:<id>`, `team:<name>`, `key:<name>` or `role:<role>` (that role and the ones above it). |
| `routes[].params` | none | file only | Defaults and bounds for the sampling and length fields of the route's calls, by field name. See [Route params](#route-params). |
| `routes[].targets[].provider` | none, needed | file only | A provider's `name`. |
| `routes[].targets[].model` | the requested model | file only | The model to ask the provider for. |
| `routes[].targets[].tier` | each target its own tier, in the order listed | file only | An integer of 1 or more. Lower tiers are tried first, and inside a tier the least busy target goes first. Set it on every target of the route or on none. |
| `routes[].targets[].weight` | `1` | file only | From 1 to 1000: the target's share of the calls running at once in its tier. A target with weight 2 is picked as if it had half the calls running that it has, so calls that never overlap all go to the heaviest target. `0` is refused, as is `tier: 0`, and so is a weight on a route without tiers, where it would do nothing. |
| `routes[].targets[].max_concurrency` | no cap | file only | The most attempts that may run on this provider and model at once: across every replica when `limits.store` is `sql`, and on each replica otherwise. A call that finds it full moves on to the next target without counting a failure against this one. `0` is no cap. The slots belong to the provider and model, so every route that sends calls to the same provider and model must give it the same cap, or none on all of them. A target with no `model` sends the caller's model, which is one the route is the first to match, so its cap must match that of any target naming such a model on the same provider; on an exact route that model is the `match` itself. A route without a cap does not count its calls. |
| `routes[].queue_timeout` | `0s` | file only | How long a call waits for a slot when every target it has left is full. The call's `settings.request_timeout` also ends the wait, with the same 429 `upstream_busy`. With `0s` it gets that answer at once. Only a target with `max_concurrency` can be full, so a route that sets this with no capped target never queues: it loads, and start and `--config-test` warn about it, naming the route. |
| `routes[].max_queued` | `0` | file only | Maximum number of calls waiting on this route per replica. Zero or omitted means no limit. Negative values are rejected. It does nothing without `queue_timeout`, since then no call waits. After a config reload the calls that wait stay counted, by the route's `match`, and the new limit holds at once. |

A tier spreads calls across servers that serve the same model. Inside a tier the target with the lowest `(calls running + 1) / weight` goes first, ties at random. Calls running are counted per replica, per provider and upstream model, to the end of the answer or stream. A call counts on its first target from the moment it is planned, before its limits are checked, so calls that arrive in the same instant see each other and a burst spreads by weight; on a later target it counts from the start of that attempt. A target in cooldown goes after every other target, whatever its tier. On a route with `queue_timeout`, a call that finds a healthy target full waits for it before it tries a target in cooldown or found down, and tries those only once the healthy ones have failed. So a call whose healthy targets stay full for the whole `queue_timeout` gets 429 `upstream_busy`, even when a target in cooldown, perhaps from a short run of 429s, had a free slot all along. `GET /admin/v1/routes/resolve?model=` shows the order a model's targets would be tried in now, and `GET /admin/v1/status` lists the calls running on each target in `upstreams`.

```yaml
providers:
  - {name: gpu1, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
  - {name: gpu2, type: vllm, base_url: "http://10.0.0.12:8000/v1"}
  - {name: openai, type: openai, api_key: sk-example}
routes:
  - match: qwen3-32b
    targets:
      - {provider: gpu1, tier: 1, weight: 2}
      - {provider: gpu2, tier: 1}
      - {provider: openai, model: gpt-5-mini, tier: 2}
```

A cap keeps a server from taking more calls than it can batch. The slot is held from the start of an attempt to the end of its answer or stream, and given back however the attempt ends. When every target a call has left is full, the call waits up to `queue_timeout` for the first of them to free a slot; a call that waits is counted in `transponder_queued_requests` and its wait in `transponder_queue_wait_seconds`. If none frees one in time, the call gets 429 with `Retry-After: 1` and the code `upstream_busy`, unless a target failed on the way, in which case that failure is the answer. A full target whose provider could not take the request, such as Gemini for an image at a URL or Anthropic for embeddings, is not waited for: the call converts the request for it without sending anything, finds the refusal, and moves on, or gets the refusal at once when no other target is left. With the limit counters in Postgres (`limits.store: sql`, the default with `store.postgres`), the replicas share each cap: with three replicas and `max_concurrency: 16`, a server sees at most 16 calls at once. A cap makes those counters even with no budget or profile. A call queued there asks Postgres again every 250 ms and at once when a slot is given back on its own replica, so queued calls are not served in order across replicas. With `limits.on_store_error: local`, while Postgres cannot be reached each replica takes its share of the cap, and with `deny` a call skips capped targets and gets 503 `overloaded` if no target without a cap is left. With the counters in memory, each replica counts its own slots, first in, first out, so with three replicas and `max_concurrency: 16` a server can see 48 calls at once: divide the cap by the replicas. During a rolling upgrade from a version without caps, set them once every replica runs one that has them: an older replica serves the route uncapped, and a route it patches through the admin API loses `max_concurrency` and `queue_timeout`. A version without `max_queued` drops that field the same way. A shared cap holds only once every replica shares it: while replicas of a version that counts caps on each replica run beside newer ones, a server can see the shared cap plus one full cap for each older replica.

With `max_queued: 200`, once 200 calls are waiting on a replica, the next call that would wait gets 429 `upstream_busy` with `Retry-After: 1` immediately. When one of its targets failed before that, it gets that failure instead, such as a 502. A full queue does not stop a call from taking a target that is free, except one that keeps failing while a healthy target is full, as above. Each replica keeps its own queue even when Postgres shares slots across replicas.

```yaml
providers:
  - {name: gpu1, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
  - {name: gpu2, type: vllm, base_url: "http://10.0.0.12:8000/v1"}
routes:
  - match: qwen3-32b
    queue_timeout: 20s
    max_queued: 200
    targets:
      - {provider: gpu1, tier: 1, max_concurrency: 16}
      - {provider: gpu2, tier: 1, max_concurrency: 8}
```

### Route params

`params` gives the route's callers sensible settings without asking them. Each field takes a `default`, set when the caller sends none, and bounds: a value above `max` or below `min` is set to that bound. Nothing is refused, so a caller who asks for more is served with less. The change is made on the caller's body in its own API, so every other field passes through as sent, and a body with nothing to change is passed on byte for byte.

```yaml
providers:
  - {name: gpu, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
routes:
  - match: qwen3-32b
    params:
      max_tokens: {default: 1024, max: 4096}
      temperature: {default: 0.7, min: 0, max: 1.2}
      reasoning_effort: {default: low, max: medium}
    targets:
      - provider: gpu
```

| Field | Takes | Acts on |
|---|---|---|
| `max_tokens` | `default`, `max`, whole numbers of 1 or more | Chat Completions `max_tokens` and `max_completion_tokens` (the default goes in `max_tokens`), Responses `max_output_tokens`, Messages `max_tokens` |
| `temperature` | `default`, `min`, `max`, 0 or more | `temperature` in all three |
| `top_p` | `default`, `min`, `max`, 0 to 1 | `top_p` in all three |
| `top_k` | `default`, `min`, `max`, whole numbers | `top_k` in Chat Completions and Messages |
| `reasoning_effort` | `default`, `max`, one of `minimal`, `low`, `medium`, `high` | Chat Completions `reasoning_effort`, Responses `reasoning.effort`. A caller's effort above `max`, or one the gateway does not know, is set to `max` |

- Params apply once per call, before limits estimate it, so a default `max_tokens` is what limits reserve. A profile's `llm.max_output_tokens` and `llm.max_reasoning_tokens` apply after, so the lower of the two wins.
- A field is found in any case (`Max_Tokens` too), as servers written in Go read JSON, and other spellings are dropped when it is changed. A `null` counts as not sent, unless another spelling holds a value.
- A number sent as text, such as `"1.8"`, is bounded like the number, since some servers read it as one. Any other value that is not a number, or not text for `reasoning_effort`, is set to `max`, else `default`, else `min`.
- A caller's `max_tokens` below 1, or `top_k` of 0 or less, is set to `max` when the route has one, since Ollama, llama.cpp and vLLM read those as no limit. A profile's `llm.max_output_tokens` does the same for the output limit.
- On Messages with extended thinking on, the `temperature`, `top_p` and `top_k` defaults are not added, since Anthropic refuses them next to thinking. Values the caller sent are still bounded, except that a `top_p` of 0.95 or more is never lowered under 0.95, the least Anthropic takes next to thinking. A `top_p` the caller sent under 0.95 is bounded like any other value, and is never raised to 0.95.
- On Messages, a `max_tokens` lowered under the extended thinking budget lowers the budget to fit, as Anthropic asks. When that leaves less than Anthropic's minimum budget of 1024 tokens, the `thinking` block is removed and the call runs without extended thinking.
- `reasoning_effort` does not bound Anthropic's extended thinking, which Messages sets as a token budget. Bound that per caller with a profile's `llm.max_reasoning_tokens`.
- Calls to a target that speaks another API get the edited values through the translation. `reasoning_effort` has no translation yet, so it reaches only targets of the caller's own API. `temperature`, `top_p` and `top_k` are not sent on a call translated for an Anthropic target, since current Claude models refuse them; they reach Anthropic only from a Messages caller. `top_k` goes to Gemini as `topK`, left out when it is below 1, and is not sent on a call translated for a target of type `openai`, since OpenAI refuses it.
- Defaults go to every target of the route, fallbacks included, so set only fields every target takes. OpenAI's reasoning models, for example, refuse `temperature` and `max_tokens`.
- Embeddings and token counts are left alone.
- An unknown field, an unknown key in a field, a `min` above its `max`, or a `default` outside them is refused at load and by the admin API, naming the route and the field.

## Calls to providers

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `settings.attempt_timeout` | `1m` | `TRANSPONDER_SETTINGS__ATTEMPT_TIMEOUT` | How long one target may take to start answering a stream, or to send the headers of a call that is not streamed, before the next is tried, unless its provider sets `providers[].attempt_timeout`. A call that is not streamed is cut only when another target of its route could take it; otherwise it runs until `request_timeout`. |
| `settings.request_timeout` | `10m` | `TRANSPONDER_SETTINGS__REQUEST_TIMEOUT` | The longest a whole call may take, streams and fallbacks included. |
| `settings.cooldown_failures` | `3` | `TRANSPONDER_SETTINGS__COOLDOWN_FAILURES` | Failures in a row after which a target is tried last in its routes. |
| `settings.cooldown` | `30s` | `TRANSPONDER_SETTINGS__COOLDOWN` | How long such a target stays last. |
| `settings.shutdown_timeout` | `10s` | `TRANSPONDER_SETTINGS__SHUTDOWN_TIMEOUT` | How long open calls get to finish once the listener closes, after `settings.shutdown_delay`, before they are cut. Set it above the longest stream you want to survive a deploy. In Kubernetes, keep `settings.shutdown_delay` plus this under `terminationGracePeriodSeconds`, with a few seconds to spare for the last usage writes and spans. |

## Budgets

A budget caps what a subject spends in USD per UTC day or month. A spent budget answers 402 `budget_exceeded` to a call that may reach a paid target. A call to a route whose targets are all free (`echo`, `ollama`, `vllm`, `llamacpp`, `lmstudio`) passes any budget, even one of `0` or one that is spent. A route with a free target and a paid fallback reserves the paid target's price, so its calls need room in the budget, and so does a paid model with no price.

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `budgets[].subject` | none, needed | file only | `user:*` (every user without a rule of their own), `user:<id>`, `team:<name>` or `key:<name>`. |
| `budgets[].period` | none, needed | file only | `daily` or `monthly`. |
| `budgets[].limit_usd` | none, needed | file only | The cap in USD. `0` refuses every paid call. |

## Limit profiles

Profiles cap tokens and requests, in the format the four mothership projects share. A caller gets the profile bound to their key, else to their user, else to the first of their teams that has one, else `default_profile`.

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `profiles[].name` | none, needed | file only | The name bindings use. |
| `profiles[].priority` | `0` | file only | Part of the shared format. transponder keeps it and does not use it. |
| `profiles[].limits` | none | file only | The limits, from the table below. Keys that start with `tools.`, `agent.` or `memory.` belong to the other projects and are ignored. |
| `default_profile` | none | `TRANSPONDER_DEFAULT_PROFILE` | The profile of callers without a binding. |
| `profile_bindings[].subject` | none, needed | file only | `key:<name>`, `user:<id>` or `team:<name>`. |
| `profile_bindings[].profile` | none, needed | file only | A profile's `name`. |
| `profiles_file` | none | `TRANSPONDER_PROFILES_FILE` | A YAML file with `profiles`, `default_profile` and `profile_bindings`, to share one set with the other projects. Its profiles and bindings are added to the file's; `default_profile` in the main file wins. |

The limits a profile can hold:

| Limit | Example | What it caps |
|---|---|---|
| `requests.rate` | `60/m` | Calls per second, minute, hour or day (`s`, `m`, `h`, `d`). Over it: 429 `rate_limited` with `Retry-After`. |
| `requests.concurrency` | `4` | Calls at once. Over it: 429 `concurrency_limited`. |
| `llm.tokens.rate` | `20000/m` | Input, output and reasoning tokens per period. |
| `llm.tokens.per_day` | `100000` | Tokens per UTC day. Spent: 402 `quota_exceeded`. |
| `llm.tokens.per_month` | `2000000` | Tokens per UTC month. |
| `llm.cost_usd.per_day` | `1` | USD per UTC day. Spent: 402 `budget_exceeded`. Like a budget, it does not apply to a call whose targets are all free. |
| `llm.cost_usd.per_month` | `5` | USD per UTC month. Like a budget, it does not apply to a call whose targets are all free. |
| `llm.max_input_tokens` | `8192` | The estimated prompt. Over it: 400 `input_too_large`. |
| `llm.max_output_tokens` | `2048` | Lowers `max_tokens`, `max_completion_tokens` or `max_output_tokens`, never raises them. |
| `llm.max_reasoning_tokens` | `4096` | Lowers Anthropic's thinking budget. |

In YAML, a limit with a dot in its first part is written with the group as one key, as in `llm.tokens: {rate: 20000/m, per_day: 100000}`.

## Limit counters

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `limits.store` | `sql` with `store.postgres`, `memory` otherwise | `TRANSPONDER_LIMITS__STORE` | Where budgets, allowances, rates, concurrency and the slots of targets with `max_concurrency` are counted: `sql` in Postgres, shared by every replica, or `memory` in each process. |
| `limits.on_store_error` | none, which means `local` | `TRANSPONDER_LIMITS__ON_STORE_ERROR` | When Postgres cannot be reached: `local` counts in each replica with its share of each limit and target cap, `deny` answers 503 `overloaded`. |

## Tracing

Off while `otel.endpoint` is empty.

| Key | Default | Environment variable | What it sets |
|---|---|---|---|
| `otel.endpoint` | none | `TRANSPONDER_OTEL__ENDPOINT` | Base URL of an OTLP/HTTP collector, such as `http://collector:4318`. Spans are posted to `/v1/traces`. gRPC is not supported. |
| `otel.headers` | none | file only | Headers sent with every export, for a collector that needs a key. |
| `otel.sample_ratio` | all traces | `TRANSPONDER_OTEL__SAMPLE_RATIO` | The share, from 0 to 1, of traces that start at the gateway to record. A call with a `traceparent` follows its sampled flag. |

## Other environment variables

| Variable | What it does |
|---|---|
| `TRANSPONDER_PPROF_ADDR` | In a binary built with `-tags pprof` only, serves `net/http/pprof` on this address. Release builds have no pprof. |
| `TRANSPONDER_TEST_POSTGRES` | For the tests only: the URL of a Postgres server the store tests may use. Without it they are skipped. |

## A full example

Every key that has a value to set, in one file. It loads with `transponder --config-test` once the variables it names are set.

```yaml
listen_addr: ":8080"
ops_listen_addr: ":9464"
log_level: info
update_check: true

store:
  postgres: postgres://transponder:${PGPASSWORD}@db.internal:5432/transponder?sslmode=require
secrets_key: ${SECRETS_KEY}

auth:
  oidc:
    issuer: "https://idp.example.com/realms/acme"
    audience: "transponder"
    user_claim: email
    teams_claim: groups
    roles_claim: realm_access.roles
    role_mapping:
      platform-admins: admin
      auditors: viewer
    clock_skew: 1m

providers:
  - name: claude
    type: anthropic
    api_key: ${ANTHROPIC_API_KEY}
  - name: openai
    type: openai
    api_key: ${OPENAI_API_KEY}
  - name: local
    type: ollama
    base_url: http://ollama.internal:11434/v1
    attempt_timeout: 3m
  - name: gateway
    type: cloudflare
    base_url: https://gateway.ai.cloudflare.com/v1/acme/main/compat
    api_key: ${OPENAI_API_KEY}
    headers:
      cf-aig-authorization: Bearer ${CF_AIG_TOKEN}

routes:
  - match: "claude-*"
    allow: ["team:platform", "role:admin"]
    targets:
      - provider: claude
      - provider: openai
        model: gpt-5
  - match: "*"
    params:
      max_tokens: {default: 1024, max: 4096}
      temperature: {default: 0.7, min: 0, max: 1.2}
    targets:
      - provider: local

settings:
  attempt_timeout: 1m
  request_timeout: 10m
  cooldown_failures: 3
  cooldown: 30s
  shutdown_delay: 5s

budgets:
  - {subject: "user:*", period: monthly, limit_usd: 20}
  - {subject: "team:platform", period: daily, limit_usd: 50}

default_profile: free
profiles:
  - name: free
    limits:
      requests: {rate: 60/m, concurrency: 4}
      llm.tokens: {rate: 20000/m, per_day: 100000, per_month: 2000000}
      llm.cost_usd: {per_day: 1, per_month: 5}
      llm.max_input_tokens: 8192
      llm.max_output_tokens: 2048
      llm.max_reasoning_tokens: 4096
  - name: pro
    limits:
      llm.tokens: {per_day: 2000000}
profile_bindings:
  - {subject: "user:alice@example.com", profile: pro}

limits:
  store: sql
  on_store_error: local

otel:
  endpoint: http://collector:4318
  headers:
    Authorization: Bearer ${OTEL_KEY}
  sample_ratio: 0.1
```
