# Changelog

All notable changes are listed here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added

- `top_k` is carried through translation: to Gemini as `generationConfig.topK`, and as `top_k` to targets that speak Chat Completions, except those of type `openai`, since OpenAI refuses it. A call translated for Anthropic goes without it, like `temperature` and `top_p`, since current Claude models refuse all three (#307).

## [0.6.2] - 2027-01-01

### Changed

- `GET /admin/v1/usage` sums the usage records in the database instead of reading each one, so totals over a busy month answer faster. The response is the same (#311).

## [0.6.1] - 2027-01-01

### Added

- Infron as the `infron` provider type. With no `base_url` it uses `https://llm.onerouter.pro/v1`, and `api_key` is sent as a bearer token. Model names are `provider/model`, such as `openai/gpt-4o-mini`. No prices are included, so calls are logged as unpriced.

### Changed

- The Postgres driver supports Postgres 15 and later. With `sslmode=verify-ca` in `store.postgres` and no root certificate, the server's host name must now match its certificate; set `sslrootcert` to your CA's certificate to check the CA only.

### Security

- The Postgres driver is pgx 5.14.1, with upstream security fixes.

## [0.6.0] - 2026-12-28

### Added

- `routes[].max_queued` limits how many calls can wait on a route per replica. When the queue is full, calls that would wait get 429 `upstream_busy` immediately. Zero, the default, is no limit, and calls that wait during a config reload stay counted (#309).
- MartLLM as the `martllm` provider type. With no `base_url` it uses `https://api.martllm.com/v1`, and `api_key` is sent as a bearer token. Model names are `vendor/model`, such as `openai/text-embedding-3-small` or `deepseek/deepseek-v4.1-flash`. It serves `/v1/embeddings` too. No prices are included, so calls are logged as unpriced.
- Hopscotch as the `hopscotch` provider type. With no `base_url` it uses `https://api.hopscotchlabs.ai/v1`, and `api_key` is sent as a bearer token. Model names are pinned `provider/model`, such as `z-ai/glm-5.3`. It serves `/v1/embeddings` too, with models such as `cohere/embed-english-v3.0`.
- TrustedRouter as the `trustedrouter` provider type. With no `base_url` it uses `https://api.trustedrouter.com/v1`, and `api_key` is sent as a bearer token. Model names are `provider/model`, such as `z-ai/glm-5.3`, and https://api.trustedrouter.com/v1/models lists them all without a key.
- GreenPT as the `greenpt` provider type. It defaults to the EU endpoint `https://api.greenpt.ai/v1`. The built-in price table estimates USD costs for `deepseek-v4.1-flash-1214` and `glm-5.4` from EUR API credit prices.

### Changed

- Release binaries and the container image are built with Go 1.27.5.

## [0.5.0] - 2026-12-10

### Added

- `providers[].health_check.down_after` and `up_after` set how many probes in a row mark a provider down (default 2) and up again (default 1). `0` or below is refused at load, naming the provider, and by the admin API with 400 on `health_check.down_after` or `health_check.up_after` (#308).
- `/v1/embeddings` passes `dimensions` to Gemini targets as `outputDimensionality` on each request of the batch, so vectors come back at the size the caller asked for, scaled to unit length as OpenAI's are. A value that is not a positive integer gets 400 `invalid_request_error` with `param: dimensions` (#323).
- `GET /v1/models/{model}` answers one model in the same shape as an item of `/v1/models`, so the OpenAI SDKs' `models.retrieve` and tools that check a model before use work. A name the caller's `/v1/models` list does not have is 404 `model_not_found`, "model X is not in your model list": one only a pattern route such as `claude-*` serves, or one the caller may not use. Names with a `/`, such as `meta-llama/Llama-3.1-8B`, work (#316).
- `transponder keys list [--json]` prints each API key's name, role, teams, disabled flag, expiry and last four characters, never a secret. `transponder keys disable --name <name>` and `transponder keys enable --name <name>` switch a key off or on from the command line, with an audit record whose actor is `cli`, without the admin API. They skip the `last_admin` check and warn on stderr when no usable admin key is left (#312).
- Fireworks AI as the `fireworks` provider type. With no `base_url` it uses `https://api.fireworks.ai/inference/v1`, and `api_key` is sent as a bearer token (#49).
- `POST /v1/messages/count_tokens` on a route with no Anthropic target answers 200 `{"input_tokens": N}` from a local estimate of the request, marked `X-Transponder-Estimated: true`, instead of 404. Claude Code can size its context against a self-hosted, OpenAI or Gemini route. The estimate counts documents once instead of treating base64 data as tokens. It is an estimate, not an upper bound: it runs high on non-ASCII text and can run low on dense ASCII such as code (#320).
- `transponder keys create --expires-in <duration>` and `--expires-at <RFC 3339 time>` make a key that stops working at that time. Giving both, a time in the past, or a duration of zero or less exits 1 and writes nothing (#321).

### Changed

- `settings.attempt_timeout` and `providers[].attempt_timeout` now also bound non-streamed calls through the provider's response headers when another target remains, on chat, Messages, Responses and embeddings. A target that accepts the connection and never answers is skipped after the attempt timeout with fallback reason `timeout`, instead of holding the call until `request_timeout`. Once headers arrive, the body may take the rest of `request_timeout`; when no target remains, `request_timeout` bounds the whole attempt. Raise `attempt_timeout` on a slow fallback provider to give it more time (#310).
- `transponder_queue_wait_seconds` has an `outcome` label saying how each wait ended: `slot` when a target took the call, `busy` for a 429 `upstream_busy` at `queue_timeout` or the request deadline, `gone` when the caller left, and `error` when the slot store failed. Served waits and waits that ended in a 429 can be told apart again. A query for served waits only adds `outcome="slot"`, as the demo dashboard's "Wait for a slot" panel now does, and a query that sums by `route` keeps working (#303).

### Fixed

- `GET /admin/v1/usage` with only a `to` before the start of this month answers 400 naming `to`, "to must be after the start of this month when from is not given", instead of "to must be after from" about a `from` the caller never sent.
- The help of `transponder_upstream_up` and the Grafana panel for it name `down_after` and `up_after` instead of saying two failed probes mark a provider down, which stopped being fixed in #339.
- A call whose every target that could take the request answered 429 or 529 gets 429 `upstream_rate_limited` with `Retry-After` even when another target was skipped for not being able to carry it. Before, the skipped target turned the answer into 502 `upstream_error` with no wait to go by.
- A full target is checked against the request only when the call is about to wait for it. Before, a call read and converted its request for every full Gemini or Anthropic target it passed, about 16 ms for a 4 MiB body, even when the next target was free and answered.
- A call that is not streamed is no longer cut at `attempt_timeout` when no other target of the route could take the request, such as a text-only target behind one that is reading an image. It runs on until `request_timeout`, as on the last target, instead of ending in the other target's refusal.

## [0.4.1] - 2026-12-07

### Changed

- A route that sets `queue_timeout` with no target that has `max_concurrency` now says so: start and every reload log one warning naming the route, and `--config-test` prints the same warning to stderr and still exits 0. The route loads and serves its calls as before, but only a capped target can be full, so its `queue_timeout` never took effect. Routes written through the admin API are checked on the same load (#318).

### Fixed

- A provider `api_key` set through `/admin/v1/providers` shows its last four characters only when it is 12 characters or more, the same rule as header values, so a short key is no longer mostly shown to viewers and in audit diffs. A key stored before this keeps its old `last4` until it is set again (#304).
- `/v1/embeddings` honors `encoding_format: "base64"` on calls translated to Gemini and other non-OpenAI targets: each `embedding` is a base64 string of little-endian float32 values, as OpenAI sends it, instead of a list of floats that the OpenAI SDK decodes as base64. `"float"` or no field gives lists as before, and any other value is refused with 400 `invalid_value` on `encoding_format` (#322).
- `GET /admin/v1/usage` with only a `from` that is not before now answers 400 naming `from`, "from must be before now when to is not given", instead of naming `to`, which the caller never sent (#306).
- `GET /v1/models` lists a model only when the first route matching its name is one the caller may use, so the list agrees with what a call does. A model after a pattern route the caller is refused by no longer shows up as callable (#315).
- `transponder_queue_wait_seconds{route}` counts every wait for a slot, including one that ends with no slot: 429 `upstream_busy` at `queue_timeout`, the request deadline, or a caller who leaves. Before, only waits that got a slot were counted, so under overload the histogram looked better than the pool was (#303).
- On Messages with extended thinking on, a route's bound no longer lowers a `top_p` of 0.95 or more under 0.95, the least Anthropic takes next to thinking, so a caller's `top_p: 1` on a route with `top_p: {max: 0.9}` no longer gets a 400 (#305).

## [0.4.0] - 2026-12-06

### Added

- With the limit counters in Postgres (`limits.store: sql`, the default with `store.postgres`), the replicas share each target's `max_concurrency`: three replicas with `max_concurrency: 16` send a server at most 16 calls at once, not 48. A cap makes the shared counters even with no budget or profile. A call queued for a full target asks again every 250 ms and at once when a slot is given back on its replica, so queued calls are not served in order across replicas. While Postgres cannot be reached, `limits.on_store_error: local` gives each replica its share of the cap, and with `deny` a capped target is skipped: a target with no cap still serves the call, and a call with none left gets 503 `overloaded` and `Retry-After: 1`. A replica that dies holding slots leaves them counted for up to 30 seconds. With SQLite or `limits.store: memory`, each replica counts its own slots as before. The shared cap holds once every replica runs this version: during a rolling upgrade from one that counts caps on each replica, a server can see the shared cap plus one full cap for each older replica (#249).
- [docs/self-hosting.md](docs/self-hosting.md), a guide to serving your own models through transponder: one model on several vLLM, Ollama or llama.cpp servers with tiers and weights, a cloud model as the last tier, caps and the queue with one or several replicas, health checks, route params and why their defaults must suit every target, keys with budgets and token allowances for each person or team, and two replicas on Postgres. A test loads every config in it (#252).
- The demo has a pool: a `local-pool` route on two fake GPU servers, `gpu-fast` and `gpu-slow`, in tier 1 with weights 2 and 1, `max_concurrency` 4 and 2 and health checks every 2 seconds, with the fake cloud in tier 2 and `queue_timeout: 5s`. The traffic sends it 20 calls at once now and then so calls queue, the dashboard has panels for the attempts running on each target, the health checks, the queue and the wait, and `check.sh` stops `gpu-slow` to check that the pool serves calls without it (#251).
- `providers[].attempt_timeout`, in the config file and in `/admin/v1/providers`, overrides `settings.attempt_timeout` for one provider, so a local Ollama that loads a large model on its first call and a cloud API that should be skipped after 15 seconds can share a route: each attempt waits for the first event of a stream as long as its own provider says, or `settings.attempt_timeout` when the provider sets none. `settings.request_timeout` still bounds the whole call. `0s` or below is refused at load, naming the provider, and by the admin API with 400 on `attempt_timeout` (#189).
- `max_concurrency` on a route target caps the attempts running on it at once on each replica, and `queue_timeout` on a route lets a call wait that long for a slot when every target is full. The cap belongs to the provider and model, so routes that name the same one must give it the same cap. A full target is skipped without a cooldown, waiting calls are served first in, first out, and a call with no slot in time gets 429 `upstream_busy` with `Retry-After: 1`. `transponder_queued_requests{route}` and `transponder_queue_wait_seconds{route}` show the queue, and `GET /admin/v1/status` shows the cap and queue of each target in `upstreams` while it holds slots or has calls waiting. Set caps and queue timeouts once every replica runs this version: an older replica serves such a route uncapped, and a route it patches through the admin API loses both fields (#248).
- `health_check: {interval, path}` on a provider probes it with `GET {base_url}{path}` (default `/models`), without credentials. Two failed probes in a row (no answer, a timeout or a 5xx) mark it down and put its targets last in every route until one probe passes. `transponder_upstream_up{provider}` shows the state of each probed provider, and `GET /admin/v1/status` shows the last probe and the kind of its failure in `upstreams`. The admin API sets it on provider create and patch, and `null` stops probing (#247).
- `providers[].headers`, in the config file and in `/admin/v1/providers`: headers sent on every call to that provider, such as `cf-aig-authorization: Bearer ${CF_AIG_TOKEN}`, so `type: cloudflare` reaches an AI Gateway with authentication on, or `X-Title` for OpenRouter. Through the admin API each value is sealed with `secrets_key` like `api_key`, reads show only the names and, for values of 12 characters or more, the last four characters, and `transponder secrets rotate` seals them again. A header transponder or Go's HTTP client sets itself, such as `Authorization`, `x-api-key` or `Accept-Encoding`, a name that is not an HTTP token, or a value with a line break is refused, and a header the call already carries, such as a caller's `anthropic-beta`, is kept. The sealed values go in a new `secret_headers` column, so an older replica, or a rollback, still reads each provider's key and only leaves the headers out. Don't run `secrets rotate` with an older version once headers are stored: it seals only the keys, and a header value that no longer opens while its provider's key does makes that provider fail every call, with a log line naming it, until the headers are set again (#188).
- `tier` and `weight` on route targets spread one model across several servers. Lower tiers are tried first, and inside a tier the target with the fewest calls running for its weight goes first, ties at random. Weight shares out the calls running at once, not calls over time: with one call at a time, the heaviest target of the tier takes them all. A call counts on its first target from the moment it is planned, so a burst that arrives at once spreads by weight too. A route that sets no tier keeps its listed order, and `tier: 0`, `weight: 0` and a weight on a route without tiers are refused. `transponder_upstream_inflight{provider,model}` shows the attempts running on each target, `GET /admin/v1/status` lists them in `upstreams`, and `GET /admin/v1/routes/resolve?model=` shows the order a model's targets would be tried in now (#246).
- The `echo` provider answers with a tool call when the request offers tools and the last user message is `/tool <name> <JSON object>` naming one of them, with `finish_reason: tool_calls`, or a `tool_use` block on `/v1/messages`, streamed or not. A `tool_choice` that forces an offered tool, or `required`, always gets a tool call, as from a real provider. When the last message is a tool result it answers `echo: <the result>`, so an agent's tool loop, such as a rosetta agent calling a logbook tool through airlock, runs end to end without provider keys (#205).
- The load suite in `bench/` measures `POST /v1/responses`, plain and streamed, with Go benchmarks of its usage readers, and `docs/benchmarks.md` has the numbers. At 500 calls a second a plain call adds what a chat call adds, and a streamed one what a chat stream adds, within noise. `bench run -skip` leaves out scenarios, such as the Responses API ones for v0.2.4 (#191).
- `params` on routes, in the file and in `/admin/v1/routes`, sets defaults and bounds for `max_tokens`, `temperature`, `top_p`, `top_k` and `reasoning_effort`, such as `max_tokens: {default: 1024, max: 4096}`. A field the caller leaves out gets its default and a value out of bounds is set to the bound, on Chat Completions, Responses and Messages, in every spelling of the field. Params apply before limits, so a default `max_tokens` is what limits reserve and a lower `llm.max_output_tokens` still wins. A route without params passes the body on untouched. A bad `params` does not load and an admin write with one is 400 `invalid_config` (#250).
- `make test-postgres` runs the whole test suite with the Postgres tests on, against a throwaway `postgres:17-alpine` container with the same image as CI on a free port (or `PG_PORT`), and removes the container when the tests end, fail or are interrupted. It needs Docker, and on Windows it runs from Git Bash or WSL (#194).
- `transponder keys create --config <file> --name <name> [--role admin|viewer|member] [--team <team>]...` makes an API key in the configured store, SQLite or Postgres, without the admin API, and prints only its secret to stdout. It writes the key and an audit record with actor `cli` in one transaction. A name in use, a bad name, a bad role or a SQLite file that does not exist yet exits 1 and writes nothing. `bootstrap_admin_key: false` (`TRANSPONDER_BOOTSTRAP_ADMIN_KEY`, default `true`) stops start from printing a first admin key to stderr, where a log pipeline would keep it; start then logs one warning saying how to make one (#187).
- The demo shows access per route: the route `private` allows only the key `alice`, the traffic sends `bob` there too, and the dashboard's requests by status code show the 403s (#176).
- `demo/docker-compose.replicas.yml` runs the demo with two transponder replicas on one Postgres: `docker compose -f docker-compose.yml -f docker-compose.replicas.yml up --build -d --wait`. Traffic goes to both, Prometheus scrapes both, and `demo/check-replicas.sh` checks that a budget runs out across both and that a route made on one is served by the other within 5 seconds. The default demo does not change (#193).

### Changed

- A call no longer waits in a route's queue for a full target whose provider could not take its request, such as Gemini for an image at a URL, Anthropic for embeddings, or any provider of another dialect for a `/v1/messages` body the gateway cannot translate. It converts the request for that target without sending it, and passes over the target as it would one that refused in its attempt: it moves on, or gets the 400 at once when nothing else is left, instead of a 429 `upstream_busy` after `queue_timeout`. The conversion runs only for a target that is full, so a call that gets a slot does no extra work (#277).
- A config file whose route names a model that an earlier route's pattern already matches, such as `gpt-4o` after `gpt-*`, no longer loads, since every call for that model takes the earlier route and the later one's `allow` list never applies. The error names both routes and says to put the model name first. A pattern after a broader pattern, such as `gpt-4*` after `gpt-*`, is not checked (#214).
- `transponder_fallbacks_total` counts a move once another target has run an attempt for the call, and `to` names that target; one that refuses the request before sending it is passed over. Before, a move was counted as soon as the call left a target, toward the next one in the route, even if that one never ran the call. A call that ends without another attempt, such as a failure with only full targets after it, now counts no move, so dashboards and alerts on this counter may read lower after the upgrade (#248).
- Calls to a provider no longer follow a redirect to another host or port, or from `https` to `http`, so a redirect can't carry `api_key` or `headers` to another server. Such a redirect fails the attempt and the route moves on to its next target (#188).
- While the store cannot be read, such as when Postgres is unreachable, a caller with an API key gets 503 `store_unavailable` with `Retry-After: 5` in its own dialect, on every gateway endpoint and the admin API, instead of 500 "could not check the credentials". SDKs retry a 503 and treat a 500 as a bug. The outage is logged as a warning instead of an error, and a caller who left during the key lookup is logged at debug level only and counted as 499 in `transponder_requests_total`, like any caller who left, not as a 503. Only an outage answers 503: a dropped or refused connection, a busy or locked SQLite file, a closed store or a timeout. Any other lookup error, such as a key row that does not decode, is still a 500 logged as an error. Callers with an OIDC token are not affected (#181).
- The admin API refuses to delete, disable, expire or demote the last usable admin key with 409 `last_admin`: "this would leave no usable admin key; create another admin key first". Any write that shortens an admin key's life, by deleting, disabling or demoting it, or by setting an expiry or moving one sooner, needs another admin key that works at least as long as this key did, forever when it had no expiry, so two writes that each leave the other key cannot add up to every admin key expiring. Nothing is written and no audit record is added. The count is read in the write's own transaction, so two admins removing each other's keys at once cannot both pass. A store that has no usable admin key, and any setup where `auth.oidc.role_mapping` names an `admin`, is not affected; with such a mapping, deleting the last admin key leaves the identity provider as the only way in. Rotating a key is not affected (#182).

### Fixed

- A call to free targets passes a USD budget of `0` or one that is spent, as the docs already said: "a budget of `0` refuses every paid call". Before, such a budget answered 402 `budget_exceeded` to calls to `echo`, `ollama`, `vllm`, `llamacpp` and `lmstudio` too, so a budget meant to cap a cloud fallback also stopped a team's own GPU servers once it was reached. Only a route whose targets are all free passes: a paid model with no price is still refused. Token allowances, rates and concurrency still apply to free calls (#287).
- `GET /v1/usage` answers 503 `overloaded` with `Retry-After: 1` while the limit counters cannot be read under `limits.on_store_error: deny`. Before, it answered 200 with nothing used, so a caller saw their whole budget as left while every call was refused (#296).
- Under `limits.on_store_error: local`, while the shared counters cannot be reached, `GET /v1/usage` shows the share of each limit the replica enforces. Before, it showed the whole limit, so with four replicas a caller saw 10 USD left and was refused after 2.50 USD.
- `X-Transponder-Fallbacks` and the usage record's `fallbacks` count the moves a call made between targets, the same ones `transponder_fallbacks_total` counts. They gave the place in the route of the target that answered, which was too low for a queued call that went back to an earlier target after a later one failed, and too high for a call that left a full target for one that could not take the request and then got 429 `upstream_busy` (#276).
- On a route with `queue_timeout`, a call that finds a healthy target full waits for it instead of going first to a target in cooldown or found down that has a free slot. Before, under load every call past the cap was sent to the dead server first, waited for its failure or `request_timeout`, and kept its cooldown going.
- A call that ends while it waits in a route's queue, because its caller left or its `request_timeout` passed, gives back the tokens and USD its limits reserved. Before, they stayed counted until the window reset, as for a call that ends while a provider has it, though no provider was working on it then.
- A caller's `max_tokens` below 1, or `top_k` of 0 or less, no longer passes a route's `params` max or a profile's `max_output_tokens`. Ollama, llama.cpp and vLLM read those values as no limit, so they now get the max or the cap.
- A route's `params` no longer adds its `temperature`, `top_p` or `top_k` default to a Messages call with extended thinking on, which Anthropic refuses. Values the caller sent are still bounded. `params` refuses a `temperature` below 0 and a `top_p` outside 0 to 1 at load.
- A route's `params` no longer drops all its edits for a call whose `reasoning_effort` holds a character JSON escapes, such as a control character.
- A profile's `max_output_tokens` keeps a caller's lower limit sent in another letter case, such as `Max_Tokens: 100`, as `max_tokens: 100`. Before, the field was dropped, or raised to the cap, which servers written in Go such as Ollama then used. A `max_tokens: null` alone now gets the cap too, under `max_completion_tokens` for OpenAI, instead of passing with no limit, and the thinking budget reads every spelling of `budget_tokens` (#278).
- The docs for `settings.shutdown_delay` said open calls get 10 seconds to finish after the delay. They get `settings.shutdown_timeout`, which defaults to `10s`, so in Kubernetes keep `shutdown_delay` plus `shutdown_timeout` under `terminationGracePeriodSeconds`. The README's admin API table now lists `GET /admin/v1/routes/resolve`, the `action` filter on `GET /admin/v1/audit`, and the `cooldowns`, `upstreams` and `oidc` parts of `GET /admin/v1/status` (#280, #281).
- `auth.oidc.user_claim`, `teams_claim` and `clock_skew` without `auth.oidc.issuer` are refused at load, as `audience`, `jwks_url`, `roles_claim` and `role_mapping` already were, instead of loading and doing nothing. `--config-test` no longer prints `config ok` for them (#279).
- The load suite in `bench/` takes off the time its fake provider really spends on a stream, worked out from the events it sends, when it reports the latency the gateway added to `chat stream`, `messages stream, translated` and `responses stream`. With `-interval` above zero the chat and messages rows were one interval off, and every stream row was further off when `-size` is not a multiple of `-chunks`, since the provider then sends fewer text chunks than `-chunks`. The default `-interval 0` and the published numbers are not affected.

## [0.3.4] - 2026-11-29

### Added

- `settings.shutdown_delay` (`TRANSPONDER_SETTINGS__SHUTDOWN_DELAY`, default `0s`): after a stop signal, `/readyz` on both ports answers 503 `{"status":"draining"}` and calls are still served for that long before the listener closes and open calls drain as before, so a load balancer stops sending new calls first and none hit a closed port. `/healthz` stays 200, and a second Ctrl+C still stops at once (#184).
- `type: github` provider for [GitHub Models](https://docs.github.com/en/github-models/use-github-models/prototyping-with-ai-models). It defaults to `https://models.github.ai/inference` and sends `api_key`, a GitHub token with the `models` scope, as a bearer token. Model names look like `openai/gpt-4.1` (#57).
- `transponder_auth_refused_total{reason}` counts refused keys and tokens by reason: `missing`, `unknown_key`, `disabled_key`, `expired_key`, `bad_token`, `wrong_issuer`, `wrong_audience` and `expired_token`. A wrong audience and a wrong key now show as different series. Every reason is at 0 from the start, and no label holds a key, a user or a token (#183).
- `log_requests: true` (`TRANSPONDER_LOG_REQUESTS`) logs one info line, `call`, per call with its request id, endpoint, route, provider, model, status, duration, tokens, cost, user and key name, so a failed call can be found by request id in a log store. It never holds the prompt, the answer or a provider error. Off by default (#179).
- `GET /admin/v1/status` has an `oidc` object while OIDC is on: the issuer, the number of signing keys this replica holds, when they were last fetched, and the error and time of the latest fetch when it failed. A failed key refresh with keys still cached shows here, so stale keys are visible without reading the log. The object is this replica's view and is left out when OIDC is off (#186).
- `GET /admin/v1/audit` takes `action`, one of `create`, `update`, `delete` or `rotate`, so `?action=delete` lists only the deletes. Any other value is 400 `invalid` on `action`.
- Together AI provider (`type: together`) defaulting to `https://api.together.xyz/v1` and sending `api_key` as a bearer token. A `base_url` still overrides that default. No prices are included, so calls are logged as unpriced.
- Moonshot AI (Kimi) provider (`type: moonshot`) defaulting to `https://api.moonshot.ai/v1` and sending `api_key` as a bearer token. A `base_url` still overrides that default. The China host is `https://api.moonshot.cn/v1`. No prices are included, so calls are logged as unpriced.
- `settings.shutdown_timeout` (environment `TRANSPONDER_SETTINGS__SHUTDOWN_TIMEOUT`, default `10s`) sets how long open calls get to finish after a stop signal. A stream that runs longer than the default is cut on every rolling deploy, so raise it to the longest call you want to finish, for example `5m`, and match the pod's termination grace period (#177).
### Changed

- A config with two budgets for one subject and period, or two profile bindings for one subject, no longer loads, and an admin API write that would make one is refused. The limiter applied both budgets or took the first binding, so the second line did nothing and `--config-test` said `config ok`. The error names both entries, and a binding from `profiles_file` counts too (#171).
### Fixed

- An embeddings request whose `input` is a list of token ids, or a list of such lists, counts as one token per id when the provider sends no usage. It used to be estimated as zero tokens, so the call cost nothing.

## [0.3.3] - 2026-11-29

### Changed

- A request body, and a provider's answer read whole, is read into a buffer sized from its `Content-Length` instead of one that starts small and is copied each time it grows. Reading a 50 KB body takes 11 µs instead of 24 µs and 57 KB of memory instead of 130 KB, in 2 allocations instead of 17; an 8 MB image request allocates 14 MB instead of 17 MB, in 6 allocations instead of 30. The declared length is never trusted past the most the gateway reads (20 MiB from a caller, 64 MiB from a provider), the first buffer is at most 64 KiB, and the buffer grows to at most four times what has arrived, so a sender that declares more than it sends holds little memory.
- The usage headers and the `RateLimit-Policy` and `RateLimit` headers are written with `strconv` instead of `fmt`, and under their canonical names, saving up to 9 allocations per call. The headers read the same.
- An OpenAI request forwarded to an OpenAI-dialect target is no longer decoded into a map and encoded again: `model`, and `stream_options` when usage is asked for, are written first and every other member is copied as the caller sent it, in the caller's order and spacing. Reading the model and stream fields scans the body the same way. Peeking and rewriting a chat request takes 3.1 µs instead of 8.5 µs and 7 allocations instead of 45, and a streamed chat call through the gateway is 13% faster. A body that repeats a top-level key is still rewritten the old way, so the provider gets each key once.
- The input token estimate that limits and budgets reserve against is worked out in one pass over the request body, without decoding it into a tree or copying its text, and only when a limit applies to the call. A chat call through the gateway takes 19% less time with 18% fewer allocations, and a gateway with no limits configured no longer works out the estimate before each call; it still estimates usage afterwards when a provider reports none. The estimate is the same as before for every body without repeated keys, which a fuzz test checks against the previous code; for a body that repeats a key, every copy now counts, so the estimate can only be higher.
## [0.3.2] - 2026-11-22

### Added

- `GET /admin/v1/status` lists the targets in cooldown as `cooldowns`, each with its route, provider, model, failures and when its cooldown ends and it is tried in its configured order again, so a target that keeps failing can be seen without reading `transponder_fallbacks_total`. The list is this replica's view, because cooldown state is kept per replica (#185).

### Changed

- A config file whose route can never match no longer loads: a route with the same `match` as an earlier one, or any route after `match: "*"`, is refused with both routes named. Such a route never got a call, so two `gpt-4o` routes with different `allow` lists sent every caller to the first and answered 403 `route_forbidden` to the rest, while `--config-test` said `config ok`. Routes made through the admin API are not checked this way (#170).

### Fixed

- `--config-test` now rejects invalid provider `base_url` values using the same rules as the admin API. The error names the provider without showing the URL.

## [0.3.1] - 2026-11-21

### Changed

- When every target of a route is rate limiting, answering 429 or Anthropic's 529, the caller gets 429 `upstream_rate_limited` with a `Retry-After` taken from the shortest wait the providers asked for, bounded to an hour, and one second when none gave one. It used to be a 502 `upstream_error`, which SDKs and Claude Code treat as a broken server and retry at once. The 502 for a route that mixed a rate limit with another failure no longer says no provider answered.
- `listen_addr` and `ops_listen_addr` are checked when the config loads and by `--config-test`: a value that is not `host:port` with a port that is a number or a known service name, and two that would share a port on the same, empty or unspecified host, are refused with the key and the value in the message. They used to pass and stop the server at start with `missing port in address`, `invalid port`, `unknown port` or `address already in use`, which named neither.

### Fixed

- `POST /admin/v1/keys` refuses an `expires_at` that is not after now with 400 `invalid`, instead of minting a key that fails at first use. `PATCH` still accepts a past time to retire a key at once.
- An OpenAI-dialect answer whose `content` is a list of parts, such as Mistral's reasoning models, is read instead of failing the call: text parts are joined in order and a part with nothing for the caller, such as a `thinking` part, is skipped. A streamed `delta.content` given as a list is read the same way, so the stream is no longer treated as cut (#180).
- A token whose issuer differs from `auth.oidc.issuer` only by a trailing slash is still refused, but the reason now names the exact value and the setting to change. The gateway and the admin API log the hint once at warn level, and every refusal still at debug level (#173).

## [0.3.0] - 2026-11-21

### Added

- `store.postgres` (or `TRANSPONDER_STORE__POSTGRES`) keeps API keys and usage records in Postgres, so several replicas can share them. The schema is migrated at start, and replicas that start together apply each migration once.
- Every replica checks the `config_version` row in the store every 2 seconds and, when it changed, loads and validates the whole runtime config and swaps it in. A config that fails to load leaves the old one serving and is logged once. Calls already running finish on the config they started with. The admin API will raise the version with each write.
- With `store.postgres`, budgets, token allowances, request rates and concurrency caps are counted in Postgres, so they hold across every replica. Two replicas cannot both spend the last of a budget. `limits.store: memory` keeps per-process counters for a single replica. When Postgres cannot be reached, `limits.on_store_error: local` counts in each replica with its share of each limit, and `deny` answers 503 `overloaded`.
- Images in chat: `image_url` parts on `/v1/chat/completions` (a URL or a `data:` URL) and image blocks on `/v1/messages` are translated to OpenAI, Anthropic and Gemini targets with text and images kept in order. A target that cannot take an image, such as Gemini with an image at a URL, is skipped. A translated inline image over 5 MiB is a 400 `image_too_large`, and each image counts as 1,000 input tokens for limits until the provider reports usage (#41).
- OpenAI Responses API: `POST /v1/responses` is passed through to targets that speak the OpenAI API with `model` changed and `store` set to `false`, streamed or not, so the Codex CLI and newer OpenAI SDK code work through transponder. Usage, with cached and reasoning tokens, is read from the final body or from the event that ends the stream, so usage headers, usage records, budgets, limits, access per route and fallback work as they do for chat. Anthropic, Gemini and `echo` targets, and servers without the endpoint, are skipped. Every caller of a route shares the provider account, so nothing is stored there and `previous_response_id`, `conversation` and `item_reference` items are refused with a 400 `unsupported`: send the whole conversation in `input`. A caller with `llm.max_input_tokens` gets a 400 `input_not_countable` for a stored `prompt` or an `input_file`, which the limit could not measure; for other callers a file counts as 1,000 tokens like an image. `background: true` is refused, since its result and usage could not be fetched through the gateway (#42).
- `--config-test` flag to validate a configuration file, environment variables, provider routes and settings without starting the server, binding listening ports, or creating a database file (#103).
- Every response carries `X-Request-ID`: the caller's value when it is 1 to 128 printable ASCII characters, or a new 32-character hex id. The same id is recorded with usage and sent to the provider.
- Every response, on the gateway's port and on `ops_listen_addr`, carries `X-Content-Type-Options: nosniff`, so a browser never runs an error body that quotes a caller's input as HTML.
- Every line the JSON logger writes carries `"service":"transponder"`, so logs from the four projects can be told apart in one place.
- Mistral AI provider (`type: mistral`) defaulting to `https://api.mistral.ai/v1` and sending `api_key` as a bearer token. Chat and embeddings (`mistral-embed`) share that base URL. A `base_url` still overrides that default. No prices are included, so calls are logged as unpriced.
- NVIDIA NIM provider (`type: nvidia`) defaulting to `https://integrate.api.nvidia.com/v1` and sending `api_key` as a bearer token. A `base_url` still overrides that default. A self-hosted NIM is usually `http://localhost:8000/v1`. No prices are included, so calls are logged as unpriced.
- Groq provider (`type: groq`) defaulting to `https://api.groq.com/openai/v1` and sending `api_key` as a bearer token. A `base_url` still overrides that default. No prices are included, so calls are logged as unpriced.
- Cerebras provider (`type: cerebras`) defaulting to `https://api.cerebras.ai/v1` and sending `api_key` as a bearer token. A `base_url` still overrides that default. No prices are included, so calls are logged as unpriced.
- SiliconFlow provider (`type: siliconflow`) defaulting to `https://api.siliconflow.com/v1` and sending `api_key` as a bearer token. A `base_url` still overrides that default. The China host is `https://api.siliconflow.cn/v1`. No prices are included, so calls are logged as unpriced.
- LM Studio provider (`type: lmstudio`) defaulting to `http://localhost:1234/v1`. `api_key` is optional and, when set, is sent as a bearer token. Targets using `lmstudio` count as free in usage costs.
- Every caller has one of the roles `admin`, `viewer` or `member`, and the role of an API key now comes with the caller on each request, ready for the admin API and access per route. A key stored without a role is a `member` and calls the gateway as before.
- Sign-in with OpenID Connect next to API keys: set `auth.oidc.issuer` and `auth.oidc.audience`, and a JWT in `Authorization: Bearer` or `x-api-key` is checked for its signature, issuer, audience and expiry. `user_claim` (default `sub`), `teams_claim` (default `groups`), `roles_claim` with `role_mapping`, `jwks_url` and `clock_skew` (default 1m) map the token to a user, teams and a role. The issuer's keys are cached for an hour and read again for an unknown key id at most once every 10 seconds. With no keys fetched yet and the issuer down, token callers get 503 `auth_unavailable` and `/readyz` reports `oidc`. When `role_mapping` names an `admin`, the first start no longer prints an admin key.
- Admin API under `/admin/v1/`, described by `api/openapi.yaml` and served at `/admin/v1/openapi.yaml`: `GET /status`, API keys (`GET`, `POST`, `PATCH`, `DELETE` and `POST /keys/{name}/rotate`, the secret shown once), usage totals grouped by user, team, key, project, model, provider, route or day (`GET /usage`), single usage records (`GET /requests`) and the audit log (`GET /audit`). `viewer` may read and `admin` may write. Lists are cursor paginated, errors name the field, and `If-Match` with the item's `version` refuses a write over someone else's change with 409 `version_conflict`.
- Providers, routes, budgets and limit profiles can be created, changed and deleted through the admin API (`/admin/v1/providers`, `/routes`, `/budgets`, `/profiles`), so a new setup needs no YAML. Each write is live on the replica that took it before it answers and on every other replica within 2 seconds. A write that would leave a config that does not load is refused with 400 `invalid_config` and the old one keeps serving. Deleting a provider a route uses is 409 `in_use`.
- Provider keys sent to the admin API are sealed with AES-256-GCM under `secrets_key` (`TRANSPONDER_SECRETS_KEY`) before they are stored, and reads only show whether one is set and its last four characters. With SQLite and no `secrets_key`, one is generated into `transponder.key` next to the database; with Postgres it must be set, the same on every replica.
- The providers, routes, budgets and profiles of the YAML file are now stored at start and shown by the admin API as `managed_by_file`, read-only there. Removing one from the file and restarting removes it.
- Audit log: every write through the admin API records who made it, what changed (the item before and after, without secrets), when, and the request id, in the same transaction as the write, on SQLite and Postgres.
- `GET /metrics` serves Prometheus metrics: `transponder_requests_total`, `transponder_request_duration_seconds`, `transponder_inflight_requests`, `transponder_limited_total` and `transponder_events_dropped_total`, plus `transponder_tokens_total` and `transponder_cost_usd_total` by provider and model, `transponder_upstream_duration_seconds`, `transponder_fallbacks_total`, `transponder_unpriced_requests_total`, `transponder_config_reloads_total` and `transponder_build_info`. No label carries a user, a key or a request id. On the gateway's port `/metrics` needs a key or token with the `viewer` or `admin` role.
- Tracing over OTLP: set `otel.endpoint` to an OTLP/HTTP collector (port 4318) and each call is exported as one span with a child span for every provider it tried, carrying the provider, model, status, tokens and cost, and never prompt or completion text. `otel.headers` adds headers for a collector that needs a key, and `otel.sample_ratio` samples the traces that start at the gateway. A caller's `traceparent` and `tracestate` are kept: the call joins the caller's trace and the provider is sent the attempt's span. Off by default. An `otel.endpoint` that is not an http or https URL is now a config error, where it used to be ignored.
- `demo/`: `docker compose up` starts transponder in front of a fake provider with calls flowing through it, Prometheus, Jaeger, and a Grafana dashboard of requests, latency, tokens, cost, fallbacks and limits. No provider key is needed and nothing leaves the machine.
- `ops_listen_addr` (`TRANSPONDER_OPS_LISTEN_ADDR`) serves `/healthz`, `/readyz` and `/metrics` on a second port, where `/metrics` needs no key, for a Prometheus inside your network.
- Access per route: `allow` on a route lists who may call it, as `user:<id>`, `team:<name>`, `key:<name>` or `role:<role>` (that role and the ones above it). Anyone else gets 403 `route_forbidden` naming the route, with nothing recorded, and `/v1/models` lists only the routes the caller may use. Routes without `allow` stay open to every authenticated caller.
- `bench/` measures transponder on one machine with no network: `go run ./bench run -bin <binary>` starts the binary in front of a fake provider with a fixed latency and answer size and reports calls per second, the latency it adds at p50, p95 and p99, errors and memory for plain, streamed, translated and embeddings calls. `docs/benchmarks.md` has the method and the numbers against v0.2.4.
- `docs/configuration.md` lists every config key with its default and environment variable, checked against the code by a test, and `docs/architecture.md` explains how the code is built, with walkthroughs for adding a provider or a dialect.
- The README is rewritten for someone new to transponder: three quick starts, a diagram of the request path, features by area, a table of every provider type and what it supports (checked against the adapters by a test), a comparison with LiteLLM Proxy and bifrost with sources, and the reference parts folded so the page is easy to scan. Every config example in it loads with `--config-test`, which a test checks.
- `transponder secrets rotate` and `previous_secrets_key` (`TRANSPONDER_PREVIOUS_SECRETS_KEY`) change `secrets_key` without losing the provider keys stored through the admin API. Before, a new `secrets_key` left them unreadable: the server would not start, and every admin config write failed with `invalid_config`. With both keys set, replicas read keys sealed under either; the command seals them all again under the new key in one write, with an audit record each.

### Changed

- **Breaking:** `${VAR}` in the config file fills in part of one value and can no longer add YAML structure. A variable that held a list or a map, such as `targets: ${TARGETS}`, is now read as a string and the file is refused. Move such lists into the file and keep only secrets in variables (#136).

### Fixed

- With SQLite, the usage records of calls that finish together are written in one transaction instead of one each, so calls no longer queue one by one for the single writer. A call still answers only once its record is committed. At max throughput (64 callers, a provider that answers at once) the gateway serves about 8,900 calls a second instead of 4,900, and the p99 latency it adds falls from 55 ms to 18 ms.
- The API key lookup on SQLite, made on every call, takes a quarter of the time it did (9.7 µs instead of 43.9 µs with many callers at once, and 27.4 µs in v0.2.4): the read pool keeps its connections instead of opening a new one for most calls, and the query is prepared once. Under load the gateway uses about 45% less CPU per call.
- Under load the gateway no longer runs out of local ports: it keeps up to 512 idle connections to each provider, where Go's default of two made it dial again for almost every call. With 64 streamed calls in flight, up to 15% of calls got a 502 this way on Windows, and once the ports were gone the process could stop with `fatal error: thread exhaustion`, v0.2.4 included.
- A caller that closes the connection, before the answer or in the middle of a stream, is recorded with status 499 and logged at info level, instead of 502 or 200 and a `provider call failed` or `upstream stream broke` warning, so provider alerts stay quiet (#25).
- When a provider reports no usage, `/v1/messages` estimates the input like the other endpoints: an inline image counts as 1,000 tokens instead of a quarter token per byte of its base64 data, which billed a 300 KB image as about 100,000 tokens. The answer is counted too.
- A PDF or other file sent inline (an Anthropic `document` block, a chat `file` part) now counts by the size of its data in the estimate used for limits and for usage when a provider reports none. It counted as nothing, so a large document could pass an input limit and cost nothing on a provider that reports no usage.
- A translated answer or stream that carries no usage (an Anthropic-compatible server without `usage`, an OpenAI-compatible one without `usage` behind `/v1/messages`) is now estimated and marked so, instead of being recorded as 0 tokens and 0 cost.
- A stream that fails after events that carry no output yet, such as Anthropic's `overloaded_error` right after `message_start`, an OpenAI role chunk followed by an error, or `response.created` followed by `error`, now falls back to the next target. Those opening events are held back until the first output, so the caller never sees the failed attempt.
- A stream that stalls after its first output until `request_timeout` now counts against its target for the cooldown, like a stream that breaks. It was treated like a caller who left, so a target that kept stalling stayed first in its routes.
- The event stream reader no longer reports a cut stream when the last line holds no event, such as a closing comment, so a finished Gemini stream ending that way is not cut off with an error. A byte order mark at the start of a stream is skipped instead of hiding its first line.
- Parallel tool calls streamed by an OpenAI-compatible server that leaves out each call's `index` are kept apart. They were merged into one call with both names and arguments run together, which broke tool use for `/v1/messages` callers and every translated stream.
- An Anthropic tool call with no input reaches an OpenAI caller with `"arguments": "{}"` when streamed, as it does when not streamed, instead of an empty string that does not parse. Input sent whole in `content_block_start` is passed on too.
- Tool call ids made by other providers, such as `functions.get_weather:0`, are rewritten to ones Anthropic accepts (letters, digits, `_` and `-`) in requests to Anthropic and in answers to `/v1/messages` callers, so a conversation that moves to Anthropic is no longer refused with 400.
- Release binaries and the container image are built with Go 1.27.4. Up to v0.2.4 the binaries were built with Go 1.26.0, which `govulncheck` reports as affected by 47 standard library vulnerabilities fixed since (HTTP/2 and HTTP/1 server crashes, TLS and X.509 checks among them), and the image with Go 1.26.10. CI now runs `govulncheck` on every pull request.
- A `${VARIABLE}` on a YAML comment line no longer has to be set for the config to load. A line that starts with `#` inside a `|` or `>` block is part of the value, so variables there are still expanded.
- `${VARIABLE}` is now expanded in the parsed file rather than in its text. A secret with ` #` in it was cut off at the `#` without an error, and one with a quote, a leading `*` or a newline broke the file; each is now used whole. A comment after a value, a comment indented less than a block's content, a quoted value over several lines, and a block with an anchor or tag (`key: &a |`) are now each read as YAML reads them. A variable can no longer add keys or list items.
- An integer setting from the environment, such as `TRANSPONDER_SETTINGS__COOLDOWN_FAILURES=5`, failed to load with `cannot unmarshal !!str`.
- With Postgres, two admin API writes at the same moment, such as deleting a provider while a route to it is created, could both pass validation and leave a stored config that no replica could load. Config writes now run one at a time.
- A config file that no longer fits the items made through the admin API, such as one that drops a provider an API route uses, was stored anyway, after which no replica could load the config and every admin write failed with `invalid_config`. Start now refuses such a file with an error naming the conflict and keeps the stored config.
- Deleting the last route through the admin API made every model answer from the free `echo` provider. With providers and no routes, calls now get 404 `model_not_found`.
- An admin write whose caller disconnected right after the commit showed `reload_failed` in `/admin/v1/status` and logged an error until the next check.
- With `limits.on_store_error: local`, a call admitted while Postgres was down and finished after it came back gave its reservation back to the shared counters, so each such call took its estimate off the shared budget and budgets could be overspent across replicas. Each reservation is now settled where it was counted.
- A budget of `0` USD was treated as no budget, and as an exact `user:<id>` rule it also replaced `user:*` for that period, so a user set to 0 could spend without a cap. It now refuses every paid call.
- A target in cooldown got traffic again after every config reload, which every admin API write causes. Reloads now keep the record of failing targets.
- A caller that disconnected while the shared limit counters were asked was taken as a Postgres outage, logging that the counters were unreachable and counting locally.
- An OIDC token without a `kid`, signed with a key the issuer added since its keys were last read, was refused for up to an hour. Such a token now has the keys read again, at most once every 10 seconds like an unknown `kid`.
- An OIDC token issued more than `clock_skew` in the future (`iat`), or with an `iat` or `nbf` that is not a number, is now refused. A malformed `nbf` used to be ignored.
- A caller that gave up while transponder fetched the identity provider's keys got a 500 and an error in the log; it now gets 503 `auth_unavailable`, as when the provider cannot be reached.

## [0.2.4] - 2026-11-14

### Added

- Fallback: a route's targets are tried in order, and the next one takes over when a target is unreachable, times out, answers 408, 429, a 5xx or 529, rejects the gateway's key, fails a stream before its first event, or cannot take the request. A request the provider rejects as wrong is not retried elsewhere, and nothing falls back once a byte has reached the caller.
- Cooldown: after `settings.cooldown_failures` (3) failures in a row a target is tried last for `settings.cooldown` (30s).
- `X-Transponder-Provider`, `X-Transponder-Model` and `X-Transponder-Fallbacks` on routed responses, and `fallbacks` in the usage record.
- `GET /v1/usage` shows the caller what they have used and have left of each budget and token allowance that applies to them.
- Vercel AI Gateway provider (`type: vercel`) defaulting to `https://ai-gateway.vercel.sh/v1` and sending `api_key` as a bearer token. A `base_url` still overrides that default. No prices are included, so calls are logged as unpriced.
- xAI (Grok) provider (`type: xai`) defaulting to `https://api.x.ai/v1` and sending `api_key` as a bearer token. A `base_url` still overrides that default.
- xAI reasoning tokens are counted apart from completion tokens, as in its chat completion usage, and priced at the output rate.
- Prices for grok-4.7, grok-4.6, grok-4.5 and grok-4.3, using the rate for a prompt under 200k tokens on the global endpoint. Longer prompts, and the US endpoint, cost more than these rates.

### Changed

- With limits on, a call reserves the price of its route's dearest target instead of the first one, so a free first target cannot let calls through that a paid fallback would bill.
- `POST /v1/messages/count_tokens` goes to the first Anthropic target of the route, wherever it is in the list.

### Fixed

- A tool call id made by Gemini is shortened to one OpenAI accepts when a later turn of the conversation goes to an OpenAI target.

## [0.2.3] - 2026-11-09

### Added

- USD budgets per user (`user:*` or an exact user), team and key, daily or monthly. A spent budget answers 402 with the subject, the limit and the reset time: code `budget_exceeded` for OpenAI-dialect callers, and type `billing_error` with code `budget_exceeded` for Anthropic-dialect callers.
- Profiles in the shared mothership format, from the config or a shared `profiles_file`, bound to keys, users and teams, with a `default_profile`: `requests` rate and concurrency, `llm.tokens` rate and daily and monthly allowances, `llm.cost_usd`, and `llm.max_input_tokens`, `llm.max_output_tokens` and `llm.max_reasoning_tokens`. Calls reserve before they run and settle after, and responses carry `RateLimit-Policy` and `RateLimit` headers.
- Reasoning tokens are counted apart where OpenAI and Gemini report them, priced at the output rate, stored with the usage and sent in `X-Usage-Reasoning-Tokens`.
- Limit counters are rebuilt from this month's usage at start, so a restart does not reset anyone's spend.
- llama.cpp server provider (`type: llamacpp`) defaulting to `http://localhost:8080/v1` and forwarding `api_key` as a bearer token. Targets using `llamacpp` count as free in usage costs. Note that `llama-server` listens on `:8080` by default, so pass `--port` or configure `listen_addr` if running both on the same machine.

### Changed

- `X-Usage-Output-Tokens` no longer includes reasoning tokens for OpenAI and Gemini; they are in `X-Usage-Reasoning-Tokens`.
- Token estimates count every non-Latin character as one and a half tokens, so Thai, CJK and other scripts are counted on the high side rather than undercounted. It is a heuristic; a model with a small vocabulary can still use more.

### Fixed

- Anthropic cache writes kept for an hour are priced at their own rate, twice the input price, instead of the five-minute rate.

## [0.2.2] - 2026-11-08

### Added

- `POST /v1/messages`, the Anthropic Messages API, so Claude Code and the Anthropic SDKs work with only a base URL change. Requests to Anthropic go through as sent, with only the model changed; streams are copied frame by frame and their usage is recorded. Requests to other providers are translated, tools included.
- `POST /v1/messages/count_tokens`, forwarded to the route's Anthropic target.
- Anthropic provider (`type: anthropic`). It forwards the caller's `anthropic-version` and `anthropic-beta`.
- Gemini provider (`type: gemini`) for chat, streams and embeddings through the Gemini API with an API key.
- OpenAI chat completions can now reach Anthropic and Gemini, and every translated call carries tools, tool calls and the system prompt.
- Prices for current Claude and Gemini models.
- `GET /healthz` answers 200 while the process is up, and `GET /readyz` answers 503 with the names of the dependencies that fail, such as `{"status":"unavailable","failed":["store"]}`, so Kubernetes and load balancers can restart the process or hold traffic. Neither needs an API key.

### Changed

- When a provider of another dialect rejects a translated request as invalid (a 4xx it would give again on a retry), the caller now gets that status and the provider's reason in its own dialect instead of a 502.


## [0.2.1] - 2026-11-07

### Added

- vLLM provider (`type: vllm`) defaulting to `http://localhost:8000/v1` and forwarding `api_key` as a bearer token. Targets using `vllm` count as free in usage costs.
- `transponder --check-update` lists the releases newer than the running one, how urgent they are and which changes touch the providers in your config. It only reads the release list and never installs anything.
- `update_check: true` logs one `update available` line at start and once a day when a newer release is out. Off by default.
- Releases come with binaries for Linux, macOS and Windows on amd64 and arm64, a `release.json` describing each change, and a container image at `ghcr.io/raven-clown/transponder`.

### Fixed

- `transponder --version` prints the commit and build time, as listed in 0.1.4. The helper was added then, but the flag still printed only the version.
- Boolean config keys can be set from the environment, such as `TRANSPONDER_UPDATE_CHECK=true`. Before, the value was read as text and the config failed to load.

## [0.2.0] - 2026-11-06

### Added

- OpenRouter provider (`type: openrouter`) defaulting to `https://openrouter.ai/api/v1`.
- An unknown provider `type` in the config now lists the known types.
- `GET /v1/models` lists the route names a caller can ask for, so clients such as Open WebUI can fill their model picker. Wildcard routes and the models a route sends upstream are left out.
- `settings.attempt_timeout` (default 60s) bounds how long a streamed call waits for its first event, and `settings.request_timeout` (default 10m) bounds every call, streams included. Calls that are not streamed get only the request timeout, since a provider sends their headers once the whole answer is ready. Before, one 10 minute limit covered everything, so a stream that never started held the caller for 10 minutes.

### Changed

- The `user` column of the `usage` table is now `user_id`, since `user` is a reserved word in Postgres. The migration runs at start and keeps every row; queries on `transponder.db` that read `user` need `user_id` instead.

### Fixed

- A provider stream that ends without `[DONE]` now ends the caller's stream with an error event and estimated usage, instead of looking complete.
- A stream line or event over 16 MiB ends the stream instead of growing memory.

## [0.1.4] - 2026-11-06

### Added

- LiteLLM Proxy provider (`type: litellm`) defaulting to `http://localhost:4000/v1` and forwarding `api_key` as a bearer token.
- `type: ollama` providers send `api_key` as a bearer token, for Ollama behind an auth proxy or hosted Ollama. Without a key no header is sent.
- `transponder --version` shows the commit and build time, for example `transponder dev (1a2b3c4, 2026-11-04T10:00:00Z)`, and `, modified` when the tree had uncommitted changes.

### Fixed

- A chat request with a wrong field type now says what to fix, such as `max_tokens must be an integer`, with `param` set to the field, instead of showing Go type names.

## [0.1.3] - 2026-11-05

### Added

- Cloudflare AI Gateway provider using its OpenAI-compatible endpoint.

## [0.1.2] - 2026-11-05

### Added

- Message `content` sent as an array of text parts is accepted and joined in order. Other part types, such as `image_url`, still return 400 `unsupported`.

### Fixed

- Restore the default signal handler after the first shutdown signal so a second Ctrl+C stops the process immediately.
- Reject requests declaring bodies larger than 20 MiB before reading them.

## [0.1.1] - 2026-11-05

### Fixed

- Preserve every data line when forwarding multiline streaming events.

## [0.1.0] - 2026-11-05

### Added

- `POST /v1/chat/completions` answered by a built-in `echo` provider, with `X-Usage-Input-Tokens`, `X-Usage-Output-Tokens` and `X-Usage-Cost-USD` headers.
- API keys checked from `Authorization: Bearer` or `x-api-key`, and a one-time admin key printed to stderr on first start.
- SQLite storage with migrations that run at startup, and a usage record for every call.
- Bootstrap config from `--config` YAML with `TRANSPONDER_` environment overrides.
- `providers` and `routes` in the config file. A route matches a model name or a glob, where `*` also matches `/`, and sends it to a provider, optionally under another model name. Providers declared with no routes are a config error.
- OpenAI and Ollama providers. OpenAI requests are forwarded with only `model` changed, so every field the API accepts keeps working. `base_url` points the OpenAI provider at any compatible server.
- Streaming chat completions, with the usage headers sent as trailers at the end of the stream.
- `POST /v1/embeddings`.
- A built-in price table for OpenAI models, so `X-Usage-Cost-USD` and the usage records carry real cost. Unpriced models are served at zero cost and logged as `unpriced`.
- Usage headers on error responses too, at zero.

[Unreleased]: https://github.com/raven-clown/transponder/compare/v0.6.2...HEAD
[0.6.2]: https://github.com/raven-clown/transponder/compare/v0.6.1...v0.6.2
[0.6.1]: https://github.com/raven-clown/transponder/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/raven-clown/transponder/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/raven-clown/transponder/compare/v0.4.1...v0.5.0
[0.4.1]: https://github.com/raven-clown/transponder/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/raven-clown/transponder/compare/v0.3.4...v0.4.0
[0.3.4]: https://github.com/raven-clown/transponder/compare/v0.3.3...v0.3.4
[0.3.3]: https://github.com/raven-clown/transponder/compare/v0.3.2...v0.3.3
[0.3.2]: https://github.com/raven-clown/transponder/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/raven-clown/transponder/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/raven-clown/transponder/compare/v0.2.4...v0.3.0
[0.2.4]: https://github.com/raven-clown/transponder/compare/v0.2.3...v0.2.4
[0.2.3]: https://github.com/raven-clown/transponder/compare/v0.2.2...v0.2.3
[0.2.2]: https://github.com/raven-clown/transponder/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/raven-clown/transponder/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/raven-clown/transponder/compare/v0.1.4...v0.2.0
[0.1.4]: https://github.com/raven-clown/transponder/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/raven-clown/transponder/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/raven-clown/transponder/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/raven-clown/transponder/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/raven-clown/transponder/releases/tag/v0.1.0
