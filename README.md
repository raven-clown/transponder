<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/header-dark.svg">
  <img src="docs/assets/header-light.svg" alt="transponder: LLM gateway. One API in front of every model." width="100%">
</picture>

<div align="center">

[![ci](https://img.shields.io/github/actions/workflow/status/raven-clown/transponder/ci.yml?branch=main&style=for-the-badge&label=ci&logo=githubactions&logoColor=white)](https://github.com/raven-clown/transponder/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/raven-clown/transponder?style=for-the-badge&color=A855F7)](https://github.com/raven-clown/transponder/releases)
[![go version](https://img.shields.io/github/go-mod/go-version/raven-clown/transponder?style=for-the-badge&logo=go&logoColor=white&color=A855F7)](go.mod)
[![license](https://img.shields.io/badge/license-Apache--2.0-A855F7?style=for-the-badge)](LICENSE)
[![image](https://img.shields.io/badge/image-ghcr.io-A855F7?style=for-the-badge&logo=docker&logoColor=white)](https://github.com/raven-clown/transponder/pkgs/container/transponder)
[![openssf scorecard](https://img.shields.io/ossf-scorecard/github.com/raven-clown/transponder?style=for-the-badge&label=openssf%20scorecard)](https://scorecard.dev/viewer/?uri=github.com/raven-clown/transponder)

**[Quick start](#quick-start)** · **[Docs](#documentation)** · **[Demo](demo/README.md)** · **[Contributing](CONTRIBUTING.md)**

</div>

**An LLM gateway that knows who is spending what.** One Go binary in front of OpenAI, Anthropic, Gemini, GitHub Models, Together AI, Moonshot AI (Kimi), Ollama and a dozen more. It speaks the OpenAI and Anthropic APIs, falls back across providers, signs people in with your own OIDC provider, counts tokens and cost per user, team and key, and enforces budgets that hold across replicas. Every feature is free, under Apache-2.0.

<p align="center">
  <a href="demo/README.md"><img src="demo/dashboard.jpg" alt="The Grafana dashboard of the demo: requests per second by endpoint and status, added latency percentiles, tokens and cost by model, fallbacks between providers, and refused calls by reason." width="100%"></a>
  <br>
  <sub>The <a href="demo/README.md">demo</a>: transponder in front of a fake provider, with this dashboard and traces in Jaeger. One <code>docker compose up</code>, no provider key.</sub>
</p>

> [!TIP]
> **New in v0.5.0:** Claude Code against any route. `POST /v1/messages/count_tokens` answers from a local estimate when a route has no Anthropic target, so Claude Code can size its context on a self-hosted, OpenAI or Gemini route. Also new: `transponder keys list`, `disable` and `enable`, and `--expires-in` or `--expires-at` on `keys create`, for managing keys when the admin API is out of reach; `down_after` and `up_after` on health checks, so a GPU server that drops a probe under load stays up; `dimensions` on embeddings for Gemini; `GET /v1/models/{model}` for the SDKs' `models.retrieve`; and the `fireworks` provider type.
>
> The new features are opt-in: a config without the new keys keeps its routes, limits and keys. Some behavior changes without a key: on a route with more than one target, a call that is not streamed now moves on when its target sends no response headers within `attempt_timeout` (1m by default) and another target could take it, so raise `attempt_timeout` for a provider that takes longer to answer long generations; a call whose only targets that can take it are rate limiting gets 429 with `Retry-After` instead of 502; and `transponder_queue_wait_seconds` has an `outcome` label. [The changelog](CHANGELOG.md) lists every change, and [the self-hosting guide](docs/self-hosting.md) walks through a whole setup.

## Contents

- [Quick start](#quick-start)
- [How it works](#how-it-works)
- [Features](#features)
- [Providers](#providers)
- [How it compares](#how-it-compares)
- [Use it with your tools](#use-it-with-your-tools)
- [Reference](#reference): [configuration](#configuration), [fallback](#fallback), [images](#images), [Responses API](#responses-api), [sign-in and roles](#sign-in-and-roles), [access per route](#access-per-route), [admin API](#admin-api), [provider keys at rest](#provider-keys-at-rest), [limits](#limits), [Postgres and several replicas](#postgres-and-several-replicas), [metrics](#metrics), [tracing](#tracing), [updates](#updates)
- [Documentation](#documentation)
- [Part of mothership](#part-of-mothership)
- [Roadmap](#roadmap)
- [How to help](#how-to-help)

## Quick start

Three ways, each a copy and paste.

**1. The binary.** Download one for Linux, macOS or Windows from the [releases page](https://github.com/raven-clown/transponder/releases), or build it with Go 1.26 or later:

```shell
go install github.com/raven-clown/transponder/cmd/transponder@latest
transponder
```

It starts with no config: SQLite in the working directory, and a one-time admin key on stderr (`transponder: created an admin API key. It is shown once, so save it now:`). Every model is answered by `echo`, a built-in test provider, so you can try it at once:

```shell
export TRANSPONDER_KEY=<the key it printed>
curl localhost:8080/v1/chat/completions -i \
  -H "Authorization: Bearer $TRANSPONDER_KEY" \
  -d '{"model": "any", "messages": [{"role": "user", "content": "hi"}]}'
# X-Usage-Input-Tokens, X-Usage-Output-Tokens and X-Usage-Cost-USD come back with the answer
```

To use real models, add a provider and a route, in a file or [through the admin API](#admin-api):

```yaml
# transponder.yaml
providers:
  - name: openai
    type: openai
    api_key: ${OPENAI_API_KEY}
  - name: claude
    type: anthropic
    api_key: ${ANTHROPIC_API_KEY}
routes:
  - match: "gpt-*"
    targets:
      - provider: openai
  - match: "claude-*"
    targets:
      - provider: claude
      - provider: openai     # if Anthropic fails, the call falls back here
        model: gpt-5
```

```shell
transponder --config transponder.yaml
```

**2. Docker.** The image is on GHCR. The database lives in the `/data` volume, and the admin key is in the container's log:

```shell
docker run -d --name transponder -p 8080:8080 -v transponder:/data ghcr.io/raven-clown/transponder:latest
docker logs transponder
```

Where logs are shipped to a log store, keep the admin secret out of them: set `bootstrap_admin_key: false` (`TRANSPONDER_BOOTSTRAP_ADMIN_KEY=false`) and make the key from a script or a Helm hook instead. `transponder keys create` opens the configured store, SQLite or Postgres, makes the key with a `cli` record in the audit log, and prints only the secret to stdout. `--expires-in 720h` or `--expires-at 2027-01-31T00:00:00Z` makes a key that stops working then, for CI jobs and short-lived users. With SQLite it refuses a database file that does not exist yet, so a wrong path cannot put the key in a new, empty database: run it after the gateway's first start, against the same volume:

```shell
docker run --rm -v transponder:/data ghcr.io/raven-clown/transponder:latest keys create --name admin --role admin
```

The secret is on that command's stdout, and a Helm hook or CI job's stdout is collected like any other log. Put it straight into a secret instead of letting it print, with the same `--config` and environment the gateway uses. In bash:

```shell
set -euo pipefail
umask 077
key_file=$(mktemp)
trap 'rm -f "$key_file"' EXIT
transponder keys create --config /etc/transponder/transponder.yaml --name admin --role admin | tr -d '\n' > "$key_file"
test -s "$key_file"
kubectl create secret generic transponder-admin --from-file=key="$key_file"
```

The key goes through a file only the job can read, so it is never on a command line, where `set -x` would echo it into the job log and the process list would show it. `pipefail` and `test -s` stop the script before `kubectl` when the key could not be made, so no empty secret is left behind, and `tr` drops the line break the command ends its output with, so a pod that reads the secret as an environment variable gets the key alone.

`transponder keys` also works when the admin API cannot be reached, for example after a key leaked or `last_admin` is blocking you. `transponder keys list --config <file>` shows each key's name, role, teams, disabled flag, expiry and last four characters, never the secret, and `transponder keys disable --config <file> --name <name>` switches one off, with `keys enable` to switch it back on. Each change is written to the audit log with actor `cli`. These commands skip the last-admin check, so they warn on stderr when no usable admin key is left.

Image tags follow the releases: `v0.5.0` for one release, `v0.5` for the newest patch of a minor line, and `latest`. To use a config file, mount it and pass `--config`:

```shell
docker run -d -p 8080:8080 -v transponder:/data -v "$PWD/transponder.yaml:/etc/transponder.yaml:ro" \
  -e OPENAI_API_KEY -e ANTHROPIC_API_KEY ghcr.io/raven-clown/transponder:latest --config /etc/transponder.yaml
```

**3. The demo.** To see it all running before you set anything up: transponder in front of a fake provider, calls flowing through it, the Grafana dashboard above and traces in Jaeger. It needs Docker with Compose v2 and no provider key:

```shell
git clone https://github.com/raven-clown/transponder.git
cd transponder/demo
docker compose up --build -d --wait
# then open http://localhost:3000
```

[demo/README.md](demo/README.md) says what runs and what each panel shows.

## How it works

```mermaid
flowchart TB
    callers["Callers: OpenAI and Anthropic SDKs, Claude Code, Codex CLI"]
    subgraph gw["transponder"]
        auth["Sign-in: API key or OIDC token"]
        router["Router: route and allow list"]
        limits["Limits: budgets, rates, tokens"]
        fallback["Fallback: targets in order, cooldown"]
        auth --> router --> limits --> fallback
    end
    subgraph providers["Providers"]
        p1["OpenAI and compatible"]
        p2["Anthropic"]
        p3["Gemini"]
        p4["Ollama, vLLM, LM Studio"]
    end
    store[("SQLite or Postgres<br/>keys, config, usage, audit")]
    obs["/metrics and<br/>OTLP traces"]
    callers --> auth
    fallback --> p1 & p2 & p3 & p4
    gw -. usage and cost .-> store
    gw -. requests, latency, spend .-> obs
```

1. A caller sends an OpenAI or Anthropic request with an API key or an OIDC token. transponder knows the user, their teams and their role.
2. The first route whose `match` fits the model is chosen, if the caller is on its `allow` list, and its `params` set defaults and bounds on fields such as `max_tokens` and `temperature`.
3. The limiter reserves the call's estimated tokens and cost against every budget and limit that applies, or refuses it with 402 or 429.
4. The route's targets are tried in order. A target that is down, rate limited or out of credit hands the call to the next one, until output reaches the caller. When the caller and the target speak the same API, the body goes through with only the model changed; otherwise it is translated.
5. The real usage is priced, sent back in `X-Usage-*` headers, settled against the limits, and recorded for the user, team, key and project.

[docs/architecture.md](docs/architecture.md) follows the same call through the code.

## Features

**Routing and fallback**
- Routes by model name with wildcards, first match wins, each with an ordered list of targets. [Fallback](#fallback)
- Falls back on errors, timeouts, rate limits and content a target cannot take, and never after output has reached the caller. [Fallback](#fallback)
- Puts a target that keeps failing last for a while, and says which target answered in `X-Transponder-*` headers. [Fallback](#fallback)
- An attempt timeout per provider: a target that sends nothing in time, a stream's first event or a plain call's response headers, hands the call to the next one that can take it. [Fallback](#fallback)
- Answers 429 with `Retry-After` when every target that could serve the call is rate limiting, so clients wait instead of retrying at once. [Fallback](#fallback)
- Pools of your own GPU servers: one model spread across vLLM, Ollama or llama.cpp servers by tier, weight and load, a cap and a queue in front of each server, health checks with their own `down_after` and `up_after` that drop a dead one, and a cloud model as the last tier. [Self-hosting guide](docs/self-hosting.md)
- Defaults and bounds per route for `max_tokens`, `temperature`, `top_p`, `top_k` and `reasoning_effort`, so callers get sensible settings without asking. [Route params](docs/configuration.md#route-params)

**Providers and APIs**
- 26 provider types, plus any OpenAI-compatible server. [Providers](#providers)
- `/v1/chat/completions`, `/v1/responses`, `/v1/embeddings`, `/v1/models`, `/v1/models/{model}`, `/v1/messages` and `/v1/messages/count_tokens`, plain and streamed, with tools and images translated between dialects. [Use it with your tools](#use-it-with-your-tools)
- Embeddings with `dimensions`, passed through to OpenAI-dialect targets and sent to Gemini as `outputDimensionality`, with the shortened vectors scaled back to unit length.
- Claude Code through `/v1/messages`, unchanged for Anthropic and translated for other targets, with a local token count on routes that have no Anthropic target. [Claude Code](#use-it-with-your-tools)

**Sign-in and roles**
- API keys, and OIDC tokens from Okta, Entra ID, Keycloak, Zitadel, Google, Auth0 or any other standard provider. [Sign-in and roles](#sign-in-and-roles)
- Roles `admin`, `member` and `viewer`, mapped from token claims. [Sign-in and roles](#sign-in-and-roles)
- Access per route by user, team, key or role. [Access per route](#access-per-route)

**Limits and budgets**
- Daily and monthly budgets in USD per user, team or key. [Limits](#limits)
- Request rates, concurrency, token allowances and caps on input, output and reasoning tokens, in the profile format the mothership projects share. [Limits](#limits)
- Usage and cost on every response, and `GET /v1/usage` for what a caller has left. [Limits](#limits)

**Admin API**
- Keys, providers, routes, budgets and profiles through a JSON API under `/admin/v1/`, described in OpenAPI, so you never have to write YAML. [Admin API](#admin-api)
- An audit log of every write, provider keys sealed at rest, and changes live on every replica within 2 seconds. [Admin API](#admin-api)
- `transponder keys create`, `list`, `disable` and `enable` on the command line, with an expiry on new keys, for setup scripts and for the day the admin API is out of reach. [Quick start](#quick-start)

**Observability**
- Prometheus metrics: requests, latency, tokens, cost, fallbacks, refusals and reloads, with labels that stay bounded. [Metrics](#metrics)
- OTLP traces with a span per call and per provider tried, and never the prompt or the answer. [Tracing](#tracing)
- JSON logs, a request id on every response, and `/healthz` and `/readyz` for probes.

**Deployment**
- One static binary of about 18 MB, or a distroless image. No runtime, no sidecar.
- SQLite with no setup, or Postgres for several replicas that share keys, config, usage and limits. [Postgres](#postgres-and-several-replicas)
- `--config-test` checks a config without starting, and `--check-update` says what a newer release changes for your config. [Updates](#updates)

## Providers

| Provider and `type` | Dialect | Default base URL | Tools | Images | Embeddings | Responses API |
|---|---|---|---|---|---|---|
| OpenAI `openai` | `openai` | `https://api.openai.com/v1` | yes | URL, inline | yes | yes |
| Anthropic `anthropic` | `anthropic` | `https://api.anthropic.com/v1` | yes | URL, inline | no | no |
| Google Gemini API `gemini` | `gemini` | `https://generativelanguage.googleapis.com/v1beta` | yes | inline | yes | no |
| Ollama `ollama` | `openai` | `http://localhost:11434/v1` | yes | URL, inline | yes | yes |
| Moonshot AI (Kimi) `moonshot` | `openai` | `https://api.moonshot.ai/v1` | yes | URL, inline | yes | yes |
| GitHub Models `github` | `openai` | `https://models.github.ai/inference` | yes | URL, inline | yes | yes |
| vLLM `vllm` | `openai` | `http://localhost:8000/v1` | yes | URL, inline | yes | yes |
| llama.cpp server `llamacpp` | `openai` | `http://localhost:8080/v1` | yes | URL, inline | yes | yes |
| LM Studio `lmstudio` | `openai` | `http://localhost:1234/v1` | yes | URL, inline | yes | yes |
| OpenRouter `openrouter` | `openai` | `https://openrouter.ai/api/v1` | yes | URL, inline | yes | yes |
| LiteLLM Proxy `litellm` | `openai` | `http://localhost:4000/v1` | yes | URL, inline | yes | yes |
| Cloudflare AI Gateway `cloudflare` | `openai` | set `base_url` | yes | URL, inline | yes | yes |
| Vercel AI Gateway `vercel` | `openai` | `https://ai-gateway.vercel.sh/v1` | yes | URL, inline | yes | yes |
| xAI (Grok) `xai` | `openai` | `https://api.x.ai/v1` | yes | URL, inline | yes | yes |
| Mistral AI `mistral` | `openai` | `https://api.mistral.ai/v1` | yes | URL, inline | yes | yes |
| NVIDIA NIM `nvidia` | `openai` | `https://integrate.api.nvidia.com/v1` | yes | URL, inline | yes | yes |
| GreenPT `greenpt` | `openai` | `https://api.greenpt.ai/v1` | yes | URL, inline | yes | yes |
| Groq `groq` | `openai` | `https://api.groq.com/openai/v1` | yes | URL, inline | yes | yes |
| Fireworks AI `fireworks` | `openai` | `https://api.fireworks.ai/inference/v1` | yes | URL, inline | yes | yes |
| Cerebras `cerebras` | `openai` | `https://api.cerebras.ai/v1` | yes | URL, inline | yes | yes |
| SiliconFlow `siliconflow` | `openai` | `https://api.siliconflow.com/v1` | yes | URL, inline | yes | yes |
| Together AI `together` | `openai` | `https://api.together.xyz/v1` | yes | URL, inline | yes | yes |
| Hopscotch `hopscotch` | `openai` | `https://api.hopscotchlabs.ai/v1` | yes | URL, inline | yes | yes |
| MartLLM `martllm` | `openai` | `https://api.martllm.com/v1` | yes | URL, inline | yes | yes |
| TrustedRouter `trustedrouter` | `openai` | `https://api.trustedrouter.com/v1` | yes | URL, inline | yes | yes |
| built-in test provider `echo` | none | built in | yes | ignored | yes | no |

- Every type serves chat, plain and streamed. A test builds every registered provider type and checks this table against what its adapter does, so the table cannot fall behind the code.
- *Dialect* is the API the provider speaks. A caller of the same dialect is passed through with only `model` changed; any other is translated. `/v1/responses` goes only to `openai`-dialect targets.
- *Embeddings* and *Responses API* say what transponder sends; whether a server has that endpoint is up to it. A target that answers 404, 405 or 501 to `/v1/responses` is skipped.
- `base_url` overrides the default for any type: a self-hosted NIM is usually `http://localhost:8000/v1`, SiliconFlow in China is `https://api.siliconflow.cn/v1`, Moonshot AI in China is `https://api.moonshot.cn/v1`, and Cloudflare is your gateway's compatibility endpoint, `https://gateway.ai.cloudflare.com/v1/<account_id>/<gateway_id>/compat`. llama.cpp's server listens on 8080 by default, as transponder does, so on one host move one of them.
- `echo` calls nobody and answers `echo: ` and the last user message. To test an agent's tool loop without keys, offer it tools and send `/tool <name> <JSON object>` as the last user message, naming one of them: it answers with that tool call, `finish_reason: tool_calls` on `/v1/chat/completions` and a `tool_use` block on `/v1/messages`, streamed or not. When the last message is a tool result it answers `echo: ` and the result, so the loop ends. A `tool_choice` that forces a call is kept as a real provider keeps it: a named tool is always the one called, and `required` calls the first offered tool when the message names none, with `{}` as arguments unless the message gave them for that tool. Any other message, a tool that was not offered (named by the message or forced by `tool_choice`), arguments that are not a JSON object or `tool_choice: none` get the plain echo.
- Local types (`ollama`, `vllm`, `llamacpp`, `lmstudio`, `echo`) count as free in usage records. Prices for the others are in [`internal/pricing/prices.yaml`](internal/pricing/prices.yaml); a model without a price is recorded as unpriced and counted in `transponder_unpriced_requests_total`.

Missing one? A provider that speaks the OpenAI API is a twenty-line package and one line in the registry: see [Add a provider](docs/architecture.md#add-a-provider).

## How it compares

[LiteLLM Proxy](https://github.com/BerriAI/litellm) and [bifrost](https://github.com/maximhq/bifrost) are good projects, and if you need dozens of providers, a web UI today, or caching, they are the better choice. transponder is for a team that wants to share one gateway: who spent what, from your own identity provider, with budgets that hold across replicas, and none of it behind a license.

| | transponder | LiteLLM Proxy | bifrost |
|---|---|---|---|
| Runs as | one Go binary, about 18 MB | a Python app with Uvicorn workers, or its Docker image | |
| Memory | 19 MiB idle, 52 MiB after the full-load runs | its production guide starts load tests at 1 vCPU and 4 GiB per worker | |
| Latency added, as each project measures it | p50 0.37 ms, p95 0.96 ms at 500 calls a second; p99 11.6 ms at 12,235 calls a second, on one desktop machine shared with the load tool | p50 2 ms, p95 8 ms, p99 13 ms at 1,170 calls a second across 4 instances of 4 vCPU | |
| Several replicas sharing budgets | Free, with Postgres | Free, with Postgres, and Redis from the second instance | Enterprise |
| Sign-in with OIDC tokens for API calls | Free | Enterprise (JWT auth) | Enterprise |
| Budget per user from their token | Free | Enterprise | No, budgets hang off virtual keys |
| Admin roles | Free | Enterprise | Enterprise |
| Audit log of admin changes | Free | Enterprise | Enterprise |
| Admin API | Free, described in OpenAPI | Free, with a web UI | |
| Circuit breaker for failing providers | Free (cooldown) | | Enterprise |
| Load-aware routing across your own servers | Free (tiers, weights, caps, a queue and health checks) | | Enterprise (adaptive routing) |

The latency rows come from two different setups and methods, so they show the order of magnitude, not a winner: transponder's from [docs/benchmarks.md](docs/benchmarks.md), the time to the last byte minus a fake provider's fixed delay; LiteLLM's from its [benchmarks page](https://docs.litellm.ai/docs/benchmarks), the overhead it reports in a response header, against a mock endpoint. Other sources: LiteLLM's [production guide](https://docs.litellm.ai/docs/proxy/prod), [enterprise page](https://docs.litellm.ai/docs/enterprise) and [JWT auth docs](https://docs.litellm.ai/docs/proxy/token_auth); bifrost's [enterprise overview](https://github.com/maximhq/bifrost/blob/main/docs/enterprise/overview.mdx) and [budget docs](https://github.com/maximhq/bifrost/blob/main/docs/features/governance/budget-and-limits.mdx). Read in November 2026. Blank cells are ones we have not checked; corrections are welcome.

transponder has no paid edition and never will. SSO, roles, the audit log, replicas and the admin API are all in the Apache-2.0 build.

## Use it with your tools

Anything that speaks the OpenAI or Anthropic API works with a base URL change and a transponder key.

**OpenAI SDKs**, with `base_url="http://localhost:8080/v1"` and the key as `api_key`.

**Claude Code:**

```shell
ANTHROPIC_BASE_URL=http://localhost:8080 ANTHROPIC_AUTH_TOKEN=$TRANSPONDER_KEY claude
```

`/v1/messages` sends the request to Anthropic as it came, with only the model changed, so thinking, prompt caching and beta features keep working, and usage and cost are recorded for the key. A route can also send Claude Code's requests to Gemini, OpenAI or a local model. Those are translated, tools and images included, though features only Anthropic has, such as its server tools, PDF documents and images in tool results, are refused on those routes. Claude Code's token counts, `POST /v1/messages/count_tokens`, go to the route's first Anthropic target, and a route with none answers from a local estimate marked `X-Transponder-Estimated: true`, so Claude Code knows how full its context is on any route.

**Codex CLI**, through the [Responses API](#responses-api). Add a provider to `~/.codex/config.toml` and export a transponder key as `TRANSPONDER_KEY`:

```toml
model = "gpt-5"
model_provider = "transponder"

[model_providers.transponder]
name = "transponder"
base_url = "http://localhost:8080/v1"
env_key = "TRANSPONDER_KEY"
wire_api = "responses"
```

## Reference

Each part starts with what most people need. The details are folded away; click to open them. Every key, default and environment variable is in [docs/configuration.md](docs/configuration.md).

### Configuration

transponder reads a YAML file (`--config`), then `TRANSPONDER_` environment variables, which win: `store.postgres` is `TRANSPONDER_STORE__POSTGRES`. Providers, routes, budgets and profiles can also be made through the [admin API](#admin-api) instead.

```shell
transponder --config-test --config transponder.yaml
```

checks a file for syntax errors, missing variables and bad routes without starting the server, opening a port or creating a database file. It prints `transponder: config ok` and exits 0, or prints the error and exits 1.

<details>
<summary>A config with every provider type</summary>

```yaml
providers:
  - name: claude
    type: anthropic       # https://api.anthropic.com/v1 unless base_url is set
    api_key: ${ANTHROPIC_API_KEY}
  - name: gemini
    type: gemini          # Gemini API with an API key
    api_key: ${GEMINI_API_KEY}
  - name: openai
    type: openai
    api_key: ${OPENAI_API_KEY}
  - name: local
    type: ollama          # http://localhost:11434/v1 unless base_url is set
  - name: proxy
    type: litellm         # http://localhost:4000/v1 unless base_url is set
  - name: siliconflow
    type: siliconflow     # China is https://api.siliconflow.cn/v1
    api_key: ${SILICONFLOW_API_KEY}
  - name: vllm
    type: vllm            # http://localhost:8000/v1 unless base_url is set
  - name: llamacpp
    type: llamacpp        # llama-server listens on :8080 by default, as transponder does
    base_url: http://localhost:8081/v1
  - name: router
    type: openrouter
    api_key: ${OPENROUTER_API_KEY}
  - name: xai
    type: xai
    api_key: ${XAI_API_KEY}
  - name: vercel
    type: vercel
    api_key: ${VERCEL_API_KEY}
  - name: mistral
    type: mistral         # embeddings, including mistral-embed, use the same base URL
    api_key: ${MISTRAL_API_KEY}
  - name: nvidia
    type: nvidia          # a self-hosted NIM is usually http://localhost:8000/v1
    api_key: ${NVIDIA_API_KEY}
  - name: groq
    type: groq
    api_key: ${GROQ_API_KEY}
  - name: cerebras
    type: cerebras
    api_key: ${CEREBRAS_API_KEY}
  - name: lmstudio
    type: lmstudio        # api_key is optional
  - name: cf
    type: cloudflare      # your AI Gateway compatibility endpoint
    base_url: https://gateway.ai.cloudflare.com/v1/<account_id>/<gateway_id>/compat
    api_key: ${CLOUDFLARE_API_TOKEN}
    headers:              # only for a gateway with authentication on
      cf-aig-authorization: Bearer ${CF_AIG_TOKEN}
routes:
  - match: "claude-*"
    targets:
      - provider: claude
  - match: "gemini-*"
    targets:
      - provider: gemini
  - match: "gpt-*"
    targets:
      - provider: openai
  - match: "grok-*"
    targets:
      - provider: xai
  - match: "anthropic/claude-opus-5"
    targets:
      - provider: vercel
  - match: "mistral-*"
    targets:
      - provider: mistral
  - match: "nvidia-llama"
    targets:
      - provider: nvidia
        model: meta/llama-3.1-8b-instruct
  - match: "groq-llama"
    targets:
      - provider: groq
        model: llama-3.3-70b-versatile
  - match: "cerebras-gpt-oss"
    targets:
      - provider: cerebras
        model: gpt-oss-120b
  - match: "siliconflow-deepseek-r1"
    targets:
      - provider: siliconflow
        model: deepseek-ai/DeepSeek-R1
  - match: "lmstudio-*"
    targets:
      - provider: lmstudio
  - match: "fast"
    targets:
      - provider: openai
        model: gpt-4o-mini
  - match: "*"
    targets:
      - provider: local
```

Routes are tried in order and the first match wins.

</details>

<details>
<summary>Environment variables in the file</summary>

`${NAME}` and `$NAME` in a value or a key are replaced from the environment. A missing variable is an error that names it. Comments are left as written, so a commented-out key does not require its variable, while a line that starts with `#` inside a `|` or `>` block or a quoted value is part of the value and is still replaced. The variable's value is used as it is, so a `#`, a quote or a newline in a password stays part of it. A variable fills in part of one value; it cannot add keys or list items. Up to v0.2.4 it could, so move any list or map kept in a variable into the file.

</details>

### Fallback

A route can list several targets. They are tried in order, and the first that answers serves the call:

```yaml
providers:
  - {name: claude, type: anthropic, api_key: "${ANTHROPIC_API_KEY}"}
  - {name: openai, type: openai, api_key: "${OPENAI_API_KEY}"}
  - {name: local, type: ollama}
routes:
  - match: "claude-*"
    targets:
      - provider: claude
      - provider: openai
        model: gpt-5
      - provider: local
        model: qwen3:8b
settings:
  cooldown_failures: 3   # failures in a row before a target goes last
  cooldown: 30s          # for how long
```

<details>
<summary>When a call falls back, and when it does not</summary>

- The next target takes over when one is unreachable or times out, answers 408, 429, any 5xx or Anthropic's 529, rejects the gateway's own key (401, 403), fails a stream before its first output (events that carry none yet, such as a role chunk, `message_start` or a ping, are held back until then), or cannot take the request, such as an image at a URL going to Gemini, which takes inline images only.
- When every target that could take the request answered 429 or 529, the caller gets 429 `upstream_rate_limited` with `Retry-After` set to the shortest wait any of them gave, even if another target was skipped for not being able to carry the request. A mix of rate limits and other failures is 502 `upstream_error`.
- A request the provider rejects as wrong (any other 4xx) is not sent elsewhere. Nor is anything retried once output has reached the caller, after the caller has gone, or past `request_timeout`. The same target is never tried twice in one call.
- After three failures in a row a target is put last for 30 seconds, so calls stop waiting on it. It is still tried when every other target has failed. This is kept per process, by provider and upstream model, and survives config reloads.
- For a non-streamed call, a target that does not send response headers within `attempt_timeout` is skipped when another target could take the call. The last target, or one whose other targets would all refuse the request, runs until `request_timeout`, and a response body may use the rest of that timeout after its headers arrive. Streams keep using `attempt_timeout` for the first event. A provider can set its own value with `providers[].attempt_timeout`, such as a longer one for a local model that is slow to load.
- `X-Transponder-Provider`, `X-Transponder-Model` and `X-Transponder-Fallbacks` say which target answered and how many times the call moved from one target to another before it, the moves `transponder_fallbacks_total` counts. A call waiting for a full target can go back to an earlier one, so the count can be higher than the answering target's place in the route. The usage record has the same.
- With limits on, a call reserves the price of the route's dearest target and settles at what the answering target cost.
- `POST /v1/messages/count_tokens` goes to the first Anthropic target of the route. A route with none answers `{"input_tokens": N}` from a local estimate, with `X-Transponder-Estimated: true`; each image and document counts as 1000 tokens, and a document whose source is text also counts that text. This is an estimate, not an upper bound: it runs high on non-ASCII text and can run low on dense ASCII such as code.

</details>

To spread one model across several servers, give the targets a `tier`. Lower tiers are tried first, and inside a tier the target with the fewest calls running for its `weight` goes first. So while calls overlap, `gpu1` below runs about twice as many at once as `gpu2`; a call that arrives while nothing is running goes to `gpu1`, the heavier one. `openai` serves only when both have failed:

```yaml
providers:
  - {name: gpu1, type: vllm, base_url: "http://10.0.0.11:8000/v1"}
  - {name: gpu2, type: vllm, base_url: "http://10.0.0.12:8000/v1"}
  - {name: openai, type: openai, api_key: "${OPENAI_API_KEY}"}
routes:
  - match: qwen3-32b
    targets:
      - {provider: gpu1, tier: 1, weight: 2}
      - {provider: gpu2, tier: 1}
      - {provider: openai, model: gpt-5-mini, tier: 2}
```

Set `tier` on every target of a route or on none. `GET /admin/v1/routes/resolve?model=qwen3-32b` shows the order a call would try now. See [configuration](docs/configuration.md#routes).

A provider with `health_check: {interval: 10s}` is probed with `GET {base_url}/models` and no key. By default, two failed probes in a row put its targets last in every route until one probe passes; set `down_after` and `up_after` to change these thresholds. See [configuration](docs/configuration.md#providers).

`max_concurrency` on a target caps the attempts running on it at once, so a server gets no more calls than it batches well. With the limit counters in Postgres (`limits.store: sql`, the default with `store.postgres`) the replicas share the cap; with SQLite or `limits.store: memory` each replica counts its own. A call that finds it full moves on to the next target. With `queue_timeout: 20s` on the route, a call that finds every target full waits up to 20 seconds for a slot; with none in time, or with no `queue_timeout`, it gets 429 `upstream_busy` with `Retry-After: 1`. `max_queued: 200` on the route lets at most 200 calls wait on each replica, and the next one gets that 429 at once. Give a provider and model the same cap on every route that names it. See [configuration](docs/configuration.md#routes).

[docs/self-hosting.md](docs/self-hosting.md) puts these together for a pool of your own servers, with caps, a queue, route params, keys for each person and two replicas.

The [demo](demo/README.md#a-pool-of-two-servers) runs such a pool of two fake servers with `max_concurrency`, a queue and health checks, and its dashboard shows the calls running on each server, the calls waiting for a slot and the servers that are down:

<a href="demo/README.md#a-pool-of-two-servers"><img src="demo/pool.jpg" alt="The pool panels of the demo dashboard: attempts running on gpu-fast, gpu-slow and the cloud fallback, the health checks of both servers with gpu-slow down for a while, calls waiting for a slot and how long they waited." width="100%"></a>

### Images

Chat requests can carry images on both endpoints: `image_url` parts on `/v1/chat/completions`, as a URL or a `data:image/...;base64,` URL, and image blocks on `/v1/messages`, as a `url` or `base64` source. Text and images reach the provider in the order they were sent.

<details>
<summary>Formats, size limits and how images count</summary>

| Target | Image at a URL | Inline image |
|---|---|---|
| OpenAI and OpenAI-compatible | yes | PNG, JPEG, WebP, GIF |
| Anthropic | yes | PNG, JPEG, WebP, GIF |
| Gemini | no | PNG, JPEG, WebP, HEIC, HEIF |
| echo | ignored | ignored; it answers with the text |

- A target that cannot take an image is skipped and the next one is tried. When none can, the caller gets a 400 that says why.
- An inline image the gateway translates may be at most 5 MiB once decoded; a larger one is a 400 `image_too_large`. A request that goes to a provider of its own dialect is sent on unopened, so the provider's own limit applies.
- Images go only in user messages.
- For limits, each image counts as 1,000 input tokens until the provider reports the real usage. That is about what a 1024 by 1024 picture costs on OpenAI, Anthropic and Gemini.

</details>

### Responses API

`POST /v1/responses` is the OpenAI Responses API, which the Codex CLI, newer OpenAI SDK code and VS Code's custom endpoint use instead of chat completions. It is passed through to targets that speak the OpenAI API, streamed or not, with usage, limits, access per route and fallback as for chat:

```shell
curl http://localhost:8080/v1/responses \
  -H "Authorization: Bearer $TRANSPONDER_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model": "gpt-5", "input": "Say hello."}'
```

Every caller of a route shares the provider account, so nothing is stored there: `store` is always sent as `false`, and `previous_response_id`, `conversation` and stored items are refused. Send the whole conversation in `input`, as the Codex CLI does.

<details>
<summary>How the passthrough works</summary>

- The request goes to a target that speaks the OpenAI API (`openai` and the OpenAI-compatible provider types) as it came, with `model` changed to the target's model and `store` set to `false`, and the answer comes back as the provider sent it, streamed or not. Tools, reasoning, structured output and whatever else the provider supports work without transponder knowing about them.
- Anthropic, Gemini and `echo` targets are skipped, since this API is not translated yet. So is a server that has no `/responses` endpoint and answers 404, 405 or 501. When no target of the route can serve the call, the caller gets a 400 `unsupported` that says why.
- Usage is read from the final body, or from the `response.completed`, `response.incomplete` or `response.failed` event of a stream, with cached input and reasoning tokens counted apart. The `X-Usage-*` headers (trailers on a stream), usage records, budgets, limits, `allow` on routes and fallback work as they do for chat. Besides `model` and `store`, transponder changes only what the route's [`params`](docs/configuration.md#route-params) set (`max_output_tokens`, `temperature`, `top_p` and `reasoning.effort`) and `max_output_tokens` when a profile's `llm.max_output_tokens` lowers it.
- `background: true` is refused with a 400, and `GET`, `DELETE` and `cancel` on `/v1/responses/{id}` are not served. The result of a background response, and its usage, would have to be fetched later, which the gateway cannot do.

</details>

<details>
<summary>Why nothing is stored, and what is refused</summary>

transponder calls the provider with its own key, so every caller of a route shares one provider account. A response stored there could be continued, and read back, by any caller who learned its id. So transponder stores nothing and lets no call continue stored state:

- `store` is always sent as `false`, whatever the caller asked for. OpenAI treats a missing `store` as `true`, so it is added when the caller leaves it out.
- A call that sets `previous_response_id` or `conversation`, or names a stored item in `input`, gets a 400 `unsupported` naming the field, from any caller, before anything is sent. A `null` value is fine. A stored item is an `item_reference`, or an item with an `id` that does not carry its own content: a `message` needs `role` and `content`, a `reasoning` item `encrypted_content`, a `function_call` `call_id`, `name` and `arguments`, a tool output `call_id` and `output`, and any other item something besides its `id` and `type`. An item without a `type` is checked as a message. Null and empty values count as missing, and a key given twice in different cases makes the item count as stored.
- Send the whole conversation in `input` on every call instead, the way stateless clients such as the Codex CLI already do. For reasoning models, ask for `include: ["reasoning.encrypted_content"]` and send the reasoning items back in `input`. Each call then stands on its own and falls back to another target like chat does. Encrypted reasoning items can only be read by the provider that made them, and another provider's 400 for them is passed on.
- Keeping stored responses, with each one tied to the caller and the target that made it, is planned; it needs a record of every response id in the store.

Input limits: `llm.max_input_tokens` is checked against an estimate of the request before it is sent. Content the gateway cannot measure before the call would get past it, so a caller whose profile sets `llm.max_input_tokens` gets a 400 `input_not_countable` for a stored `prompt` and for any `input_file` part, whether by `file_id`, by `file_url` or inline. Callers without that limit can send both; for the reservation against budgets and token allowances, each file counts as 1,000 tokens like an image, and the call settles at the usage the provider reports.

What a passthrough still cannot check:

- Prompts, files, vector stores and containers named by id live in the provider account every caller of the route shares. transponder serves no endpoint that creates them, so they are the operator's. Give each group its own provider key or project behind its own route with `allow` if they must not share them.
- Hosted tools add input during the call: web search results, file search results and code interpreter output count toward the usage the provider reports, not toward the estimate `llm.max_input_tokens` is checked against.
- Only tokens are priced. Hosted tools the provider bills per call, such as web search, code interpreter, file search and image generation, cost more at the provider than the usage record shows.

</details>

### Sign-in and roles

API keys always work. To also let people call transponder with a token from your OpenID Connect provider (Okta, Entra ID, Keycloak, Zitadel, Google, Auth0 and others), name the issuer and the audience:

```yaml
auth:
  oidc:
    issuer: "https://idp.example.com/realms/acme"   # the iss claim; keys are found through its discovery document
    audience: "transponder"                         # tokens issued for another service are refused
    # jwks_url: "https://idp.example.com/keys"      # only for an issuer without a discovery document
    user_claim: sub                                 # default sub; email or preferred_username also work
    teams_claim: groups                             # default groups
    roles_claim: realm_access.roles                 # a dotted name reads a nested claim
    role_mapping:                                   # claim value -> admin, viewer or member
      platform-admins: admin
      auditors: viewer
    clock_skew: 1m                                  # allowance on exp and nbf, default 1m
```

```shell
curl localhost:8080/v1/chat/completions -H "Authorization: Bearer $ID_TOKEN" \
  -d '{"model": "fast", "messages": [{"role": "user", "content": "hi"}]}'
```

<details>
<summary>How tokens are checked, and what each role may do</summary>

- A bearer token or `x-api-key` value that is a JWT is checked against the issuer: signature, `iss`, `aud`, `exp` and `nbf`. Anything else is looked up as an API key. Only asymmetric signatures (RS, PS, ES and EdDSA) are accepted.
- The caller's user id comes from `user_claim` and their teams from `teams_claim`, so budgets and profiles for `user:` and `team:` subjects apply to people who sign in. A caller with a token has no `key:` subject.
- Every caller has a role. A token gets the highest role its `roles_claim` values map to, and `member` when none does. An API key carries the role it was created with. `viewer` may read the admin API and `/metrics`, `admin` may also write, and every role may call the gateway.
- The signing keys are fetched when the first token arrives and kept for an hour. A token naming a key transponder has not seen makes it read the keys again, at most once every 10 seconds, so made-up key ids cannot flood the identity provider. When the provider cannot be reached, keys already fetched keep working; with none yet, calls with a token get 503 `auth_unavailable` while API keys keep working, and `/readyz` reports `oidc`.
- When `role_mapping` gives someone `admin`, the first start does not print an admin key, since that person can sign in instead.
- Without such a mapping, the admin API refuses to delete, disable, expire or demote the last usable admin key, with 409 `last_admin`. Any write that shortens an admin key's life, by deleting, disabling or demoting it, or by setting an expiry or moving one sooner, is refused unless another admin key works at least as long as this key did: forever, when it had no expiry. So two writes that each leave the other key cannot add up to every admin key expiring. With one, it allows it, because transponder cannot see whether anyone holds the mapped value. If nobody does, the identity provider is then the only way into the admin API, and a restart does not print a new key. The way back is to put someone in that group or role in the identity provider.
- Each key can be set from the environment too, such as `TRANSPONDER_AUTH__OIDC__ISSUER`. `role_mapping` is a map, so it is set in the file.

</details>

### Access per route

A route can say who may call it. Leave `allow` out and every caller with a valid key or token may:

```yaml
providers:
  - {name: claude, type: anthropic, api_key: "${ANTHROPIC_API_KEY}"}
  - {name: local, type: ollama}
routes:
  - match: "claude-*"
    allow: ["team:platform", "user:alice@example.com", "key:ci", "role:admin"]
    targets:
      - provider: claude
  - match: "*"
    targets:
      - provider: local
```

<details>
<summary>How entries match</summary>

- `user:<id>` matches the user id from a token, and also an API key of that name, since a key counts as `user:<key name>`. Use `key:<name>` to let in only the key.
- `team:<name>` matches any of the caller's teams: the teams of a key, or the `teams_claim` of a token.
- `role:<role>` lets in that role and the ones above it, so `role:viewer` also lets in admins.
- Any one matching entry is enough. A caller outside the list gets 403 `route_forbidden`, and the message names the route. Nothing is recorded or charged. Anthropic-dialect callers get `permission_error` with the same code.
- `GET /v1/models` lists only the routes the caller may use, and `GET /v1/models/{model}` answers one of them, for the SDKs' `models.retrieve`. Any other name is 404 `model_not_found`.
- `--config-test` checks every entry.

</details>

### Admin API

Everything a console needs is a JSON API under `/admin/v1/`, described in [api/openapi.yaml](api/openapi.yaml) and served at `/admin/v1/openapi.yaml`. It takes the same API keys and tokens as the gateway: `viewer` may call every `GET`, and every other method needs `admin`.

```shell
# make a key for a service; the secret is in the answer and is shown only this once
curl localhost:8080/admin/v1/keys -H "Authorization: Bearer $ADMIN_KEY" \
  -d '{"name": "logbook", "role": "member", "teams": ["platform"]}'

# add a provider and send gpt-* models to it, with no YAML and no restart
curl localhost:8080/admin/v1/providers -H "Authorization: Bearer $ADMIN_KEY" \
  -d '{"name": "openai", "type": "openai", "api_key": "sk-..."}'
curl localhost:8080/admin/v1/routes -H "Authorization: Bearer $ADMIN_KEY" \
  -d '{"match": "gpt-*", "targets": [{"provider": "openai"}]}'

# a monthly budget for every user
curl localhost:8080/admin/v1/budgets -H "Authorization: Bearer $ADMIN_KEY" \
  -d '{"subject": "user:*", "period": "monthly", "limit_usd": 20}'

# spend per user this month, and the last changes made through the API
curl "localhost:8080/admin/v1/usage?group_by=user" -H "Authorization: Bearer $ADMIN_KEY"
curl localhost:8080/admin/v1/audit -H "Authorization: Bearer $ADMIN_KEY"
```

<details>
<summary>Endpoints</summary>

| Endpoint | What it does |
|---|---|
| `GET /status` | Version, uptime, store health, the config version served and whether the last reload failed. Also, as this replica sees them: `cooldowns`, the targets tried last because they kept failing; `upstreams`, the calls running on each target with calls running or a failure on record, its `max_concurrency` and the calls `queued` for it while it holds slots or has calls waiting, and, for a provider with a health check, whether it is `up`, when it was last probed and why the latest probe failed; and `oidc`, present while OIDC is on, with the issuer, how many signing keys are held, when they were last fetched and the latest fetch error |
| `GET /keys`, `POST /keys`, `GET/PATCH/DELETE /keys/{name}`, `POST /keys/{name}/rotate` | API keys. A secret is returned once, when the key is made or rotated; the store keeps only its hash. Deleting, disabling, expiring or demoting the last usable admin key is 409 `last_admin`, unless `role_mapping` names an `admin` |
| `GET/POST /providers`, `GET/PATCH/DELETE /providers/{name}` | Providers. The API key and header values are write-only: reads show `"api_key": {"set": true, "last4": "..."}` and `"headers": {"cf-aig-authorization": {"set": true, "last4": "..."}}`, with `last4` only for a key or value of 12 characters or more. Deleting one a route still uses is 409 `in_use` with the route ids |
| `GET/POST /routes`, `GET/PATCH/DELETE /routes/{id}` | Routes, tried by `position`, lowest first. A new route without one goes last |
| `GET /routes/resolve?model=` | The route a model name matches and its targets, with `provider`, `model`, `tier` and `weight`, in the order this replica would try them now. 404 `no_route` when none matches |
| `GET/POST /budgets`, `GET/PATCH/DELETE /budgets/{id}` | Budgets: `subject`, `period` (`daily` or `monthly`) and `limit_usd` |
| `GET/POST /profiles`, `GET/PATCH/DELETE /profiles/{name}` | Limit profiles: `limits` in the shared profile format, the `subjects` bound to it, and whether it is the `default` |
| `GET /usage?group_by=user\|team\|key\|project\|model\|provider\|route\|day&from=&to=` | Calls, tokens and cost per group, this month by default |
| `GET /requests` | Single usage records, newest first |
| `GET /audit?action=create\|update\|delete\|rotate&actor=&resource=&from=&to=` | Every write through the API: who, what, when, the request id, and the item before and after |

</details>

<details>
<summary>Lists, errors, versions, and items from the file</summary>

- Lists take `cursor` and `limit` (default 50, at most 500) and return `{"items": [...], "next_cursor": "..."}`, with no `next_cursor` on the last page.
- Errors are `{"error": {"code": "...", "message": "...", "field": "..."}}`. A refused field is named in `field`.
- Every item has a `version`, also sent as the `ETag`. Send it back in `If-Match` on `PATCH`, `DELETE` and `rotate`, and a write over someone else's change is refused with 409 `version_conflict`. Without `If-Match` the write applies to whatever is stored.
- Items declared in the YAML file show `"managed_by_file": true` and cannot be changed through the API (409 `managed_by_file`).
- Every write and its audit record commit in one transaction that also raises the config version, so every replica picks the change up within 2 seconds, and the replica that took it before it answers.
- Before a write commits, the whole config is loaded as it would be after it. A change that would leave a config that does not load, such as a second default profile or a subject bound to two profiles, is refused with 400 `invalid_config` and nothing is written.
- The providers, routes, budgets and profiles of the YAML file are stored at start with `"source": "file"`. Change them in the file and restart; one removed from the file is removed from the store. A file item with the name of one made through the API replaces it, and the log says so. File routes come first, at positions 1000, 2000 and so on, so a route made through the API can be put between or before them.

</details>

### Provider keys at rest

A provider key or header value sent to the admin API is sealed with AES-256-GCM before it is stored, and never returned. The 32-byte key for that is `secrets_key` (or `TRANSPONDER_SECRETS_KEY`), written as base64 or 64 hex digits:

```shell
openssl rand -base64 32
```

<details>
<summary>Where the key lives, and how to change it</summary>

- With SQLite and no `secrets_key`, transponder makes one at first start in `transponder.key` next to the database, readable by its owner only. Back it up with the database: without it the stored provider keys cannot be read.
- With Postgres, set the same `secrets_key` on every replica. Without one, a provider can be added without a key, and one with a key is refused with 400 `secrets_key_missing`.
- Changing a provider's `type` or `base_url` needs its `api_key` and `headers` sent again (or `null` to drop them), so a stored key or header is never sent to a new host by someone who has not seen it.
- Keys and headers of providers declared in the YAML file stay in the file and are not stored.
- Header values set through the admin API are sealed the same way and kept apart from the key. A version without provider headers still reads the key and sends no headers, so set headers once every replica runs a version that has them. A provider such a version changes loses the headers it had.

To change `secrets_key`, keep the old one readable while the stored keys are sealed again:

1. Set `secrets_key` to the new key and `previous_secrets_key` (`TRANSPONDER_PREVIOUS_SECRETS_KEY`) to the old one on every replica, and restart them. They read keys sealed under either and seal new ones under the new key. With SQLite and a generated key, the old key is the content of `transponder.key`.
2. Run `transponder secrets rotate --config transponder.yaml` once, with the same settings. It seals every stored provider key and header value again under the new key in one write, with a `rotate` record in the audit log per provider, and every replica reloads. Once headers are stored through the admin API, do not rotate with a version without provider headers: it seals only the keys, and the header values are lost with the old key.
3. Remove `previous_secrets_key`.

A replica whose key opens none of the stored provider keys keeps serving the config it has and reports the failed reload in `/admin/v1/status`; at start it exits with an error that names the provider. A stored header value that opens with no key while its provider's `api_key` does, as after a rotate by an older version, makes only its provider unusable: the rest of the config serves, every call to that provider fails over to the route's next target, and the log names the provider and the header. Drop the lost values with `"headers": null` and set them again.

</details>

### Limits

Budgets cap what a user, a team or a key spends in USD, per UTC day or month. Profiles, in the same format as the other mothership projects, cap tokens and requests. A caller with an API key counts as `user:<key name>` as well as `key:<key name>`, so name keys after the people or services that hold them. A caller who signs in with a token counts as `user:` and `team:` from its claims.

```yaml
budgets:
  - {subject: "user:*", period: monthly, limit_usd: 20}       # every user without a rule of their own
  - {subject: "user:alice@example.com", period: monthly, limit_usd: 100}
  - {subject: "team:platform", period: daily, limit_usd: 50}
  - {subject: "key:ci", period: monthly, limit_usd: 10}

default_profile: free
profiles:
  - name: free
    limits:
      requests:   {rate: 60/m, concurrency: 4}
      llm.tokens: {rate: 20000/m, per_day: 100000, per_month: 2000000}
      llm.cost_usd: {per_month: 5}
      llm.max_input_tokens: 8192
      llm.max_output_tokens: 2048
      llm.max_reasoning_tokens: 4096
  - name: pro
    limits:
      llm.tokens: {per_day: 2000000}
profile_bindings:
  - {subject: "user:alice@example.com", profile: pro}   # key:, user: or team:, in that order
# profiles_file: /etc/mothership/profiles.yaml          # or share one file with the other projects
```

A spent budget is 402 `budget_exceeded`, a spent token allowance 402 `quota_exceeded`, a rate 429 `rate_limited` with `Retry-After`, too many calls at once 429 `concurrency_limited`. `GET /v1/usage` shows a caller every budget and allowance that applies to them and what is left.

<details>
<summary>How calls are counted</summary>

- `llm.tokens` counts input, output and reasoning tokens together. Reasoning tokens are counted apart where the provider reports them (OpenAI, Gemini) and come back in `X-Usage-Reasoning-Tokens`. Where a provider reports no usage, tokens are estimated on the high side: four characters a token for ASCII, one and a half tokens for every other character.
- A call reserves its estimated input, its output limit (4096 tokens when it sets none and no profile cap applies) and their cost before it runs, and settles to the real usage after. A failed call gives the reservation back. A plain call the client abandons while a provider has it keeps its reservation, since the provider may still bill the work, and one abandoned while it waits in a route's queue gives it back; an abandoned stream settles to what it streamed. A kept reservation lives in memory only and is not rebuilt after a restart.
- An exact `user:<id>` budget replaces `user:*` for its own period only, so a larger monthly budget for one user keeps the daily `user:*` cap. A budget of `0` refuses every paid call.
- A budget caps spending only, so a call to a route whose targets are all free (`echo`, `ollama`, `vllm`, `llamacpp`, `lmstudio`) passes it even when it is `0` or spent. Token allowances, rates and concurrency still hold. A call that may reach a paid target needs room in the budget: a route with a free target and a paid fallback reserves the paid target's price, and a paid model with no price in the price table is refused by a `0` or spent budget.
- `llm.max_output_tokens` lowers `max_tokens` or `max_completion_tokens`, never raises them. `llm.max_reasoning_tokens` lowers Anthropic's thinking budget, which is also kept under `max_tokens` and dropped when that leaves less than Anthropic's minimum of 1024. OpenAI and Gemini chat requests get no separate reasoning cap; for OpenAI, `max_completion_tokens` bounds reasoning and output together. A prompt over `llm.max_input_tokens` gets 400 `input_too_large`.
- OpenAI-dialect callers get refusals as `error.code`; Anthropic-dialect callers get Anthropic's `error.type` (`billing_error`, `rate_limit_error`, `invalid_request_error`) with the same code in `error.code`. Responses carry `RateLimit-Policy` and `RateLimit` headers for the rates that apply.
- `GET /v1/usage` shows the limit, what is used (calls in flight count at what they reserved), what is left and when it resets. While the counters cannot be read, as under `limits.on_store_error: deny` with Postgres down, it answers 503 `overloaded` with `Retry-After: 1`, as a call does.
- With SQLite, counters live in memory and are rebuilt from the usage table at start, so a restart keeps this month's recorded spend. A limit can be passed only by calls already in flight whose real usage turns out larger than their reservation, and by kept reservations lost in a restart.
- With Postgres, counters live in the database and every replica shares them, so a budget, an allowance, a rate or a concurrency cap holds across all of them. See below.

</details>

### Postgres and several replicas

SQLite serves one replica. To run more, point every replica at one Postgres database:

```yaml
store:
  postgres: postgres://transponder:${PGPASSWORD}@db.internal:5432/transponder?sslmode=require
limits:
  store: sql             # the default with store.postgres; memory keeps counters in each process
  on_store_error: local  # or deny
```

`TRANSPONDER_STORE__POSTGRES` sets the same key. The value is a `postgres://` URL or a `key=value` connection string, and takes pool settings such as `pool_max_conns=20`. Set only one of `store.sqlite` and `store.postgres`.

<details>
<summary>What replicas share, and what happens when Postgres is down</summary>

- The schema is created and migrated at start. Replicas that start together take a lock, so each migration runs once.
- API keys and usage records are shared: a key made on one replica works on all of them, and the first replica to start prints the one-time admin key.
- Migrations only add tables and columns, and removals come in a later release, so replicas on the old and the new version can run side by side during a rolling update.
- To drop no calls while a replica stops, set `settings.shutdown_delay` (such as `5s`) a little above how long your load balancer takes to remove an unready replica. On a stop signal `/readyz` then answers 503 `{"status":"draining"}` while calls are still served for that long, and only then does the listener close. `/healthz` stays 200, so the process is not restarted meanwhile. Open calls then get `settings.shutdown_timeout` (default `10s`) to finish. In Kubernetes, keep `shutdown_delay` plus `shutdown_timeout` under `terminationGracePeriodSeconds`, with a few seconds to spare.
- Budgets, token allowances, rates, concurrency caps and the slots of targets with `max_concurrency` are counted in Postgres, shared by every replica. Each reservation is one atomic statement, so two replicas cannot both take the last of a budget. The first replica to start fills the counters from this month's usage once. This adds a few short queries to each limited call; `limits.store: memory` keeps the counters in each process instead, for a single replica.
- A change to the runtime config reaches every replica within 2 seconds, without a restart: each replica checks a version number in the database every 2 seconds and, when it moved, loads the whole config again and swaps it in. If the new config does not load, the old one keeps serving and the error is logged. Calls already running finish on the config they started with.
- A concurrency slot belongs to the replica that took it. If that replica dies, its slots free themselves within 30 seconds.
- If Postgres cannot be reached, `limits.on_store_error: local` (the default) counts in each replica with its share of every limit, the limit divided by the number of replicas seen in the last 30 seconds, and `GET /v1/usage` shows that share and the local count. `deny` answers 503 `overloaded` with `Retry-After: 1` instead.
- A call with an API key needs the key looked up in the store, so while the store cannot be read, key callers get 503 `store_unavailable` with `Retry-After: 5` on every endpoint and the admin API. Callers with an OIDC token are checked without the store and keep being served.

</details>

### Metrics

`GET /metrics` serves Prometheus metrics. On the gateway's port it needs a key or token with the `viewer` or `admin` role, because that port is the one callers reach, and the metrics name your providers, models and routes and total the spend. Prometheus sends the key as a bearer token:

```yaml
# prometheus.yml
scrape_configs:
  - job_name: transponder
    authorization:
      credentials_file: /etc/prometheus/transponder.key
    static_configs:
      - targets: ["transponder:8080"]
```

To scrape without a key, set `ops_listen_addr` (or `TRANSPONDER_OPS_LISTEN_ADDR`). `/healthz`, `/readyz` and `/metrics` are then also served on that second port, where `/metrics` is open, so keep the port inside your network:

```yaml
listen_addr: ":8080"
ops_listen_addr: ":9464"
```

<details>
<summary>Every metric and its labels</summary>

| Metric | Labels | What it counts |
|---|---|---|
| `transponder_requests_total` | `endpoint`, `route`, `provider`, `model`, `code` | Requests answered. `endpoint` is `chat.completions`, `messages`, `messages.count_tokens`, `responses`, `embeddings`, `models`, `usage`, or `other` for a path the gateway does not serve. `provider` and `model` are the target that answered, and are empty when the request ended before a provider was asked (a 401, a 404, a limit). |
| `transponder_request_duration_seconds` | `endpoint`, `route` | Histogram of the time from the request arriving to the last byte of the answer, streams included. |
| `transponder_inflight_requests` | | Requests being served now. |
| `transponder_limited_total` | `reason` | Requests refused by a limit or a budget: `rate_limited`, `concurrency_limited`, `quota_exceeded`, `budget_exceeded`, `input_too_large`, `upstream_busy` for a call that found every target at its `max_concurrency` and got no slot in time, and `overloaded` for a call refused because the shared counters could not be reached with `limits.on_store_error: deny`. |
| `transponder_auth_refused_total` | `reason` | Credentials refused: `missing`, `unknown_key`, `disabled_key`, `expired_key`, `bad_token`, `wrong_issuer`, `wrong_audience`, `expired_token`. Every reason is 0 from the start. No label holds a key, a user or a token. |
| `transponder_events_dropped_total` | `sink` | Usage records that could not be written (`sql`) and spans that could not be exported (`otlp`). |
| `transponder_tokens_total` | `direction`, `provider`, `model` | Tokens used. `direction` is `input`, `output`, `cache_read`, `cache_write` or `reasoning`. |
| `transponder_cost_usd_total` | `provider`, `model` | Cost in US dollars. |
| `transponder_upstream_duration_seconds` | `provider`, `model` | Histogram of the time one attempt on a provider took. |
| `transponder_upstream_inflight` | `provider`, `model` | Attempts running on a target on this replica, from their start to the end of the answer or stream. |
| `transponder_upstream_up` | `provider` | 1 while a provider's health checks pass, 0 once `down_after` probes in a row have failed (two by default). Only providers with a `health_check` have a series. |
| `transponder_queued_requests` | `route` | Calls on this replica waiting for a slot because every target of their route is at its `max_concurrency`. |
| `transponder_queue_wait_seconds` | `route`, `outcome` | Histogram of how long a call waited for a slot, by how the wait ended: `slot` (a target took it), `busy` (`queue_timeout` or the request deadline, answered 429), `gone` (the caller left) or `error` (the slot store failed). |
| `transponder_fallbacks_total` | `route`, `from`, `to`, `reason` | Moves from one target of a route to another, counted once the other has run an attempt for the call, whether it answers or fails, so `to` is the target that took it; one that refuses the request before sending it is passed over. A call that ends with no other attempt counts no move. `reason` is `server_error`, `rate_limited`, `timeout`, `unreachable`, `auth`, `unsupported`, `busy` (the target was at its `max_concurrency`) or `error`. |
| `transponder_unpriced_requests_total` | | Calls on a model that has no price. |
| `transponder_config_reloads_total` | `result` | Reloads of the runtime config: `ok` for a new version swapped in, `failed` for one that could not be read or loaded, counted on every check while it stays that way. |
| `transponder_build_info` | `version` | Always 1. |

No label carries a user, a team, a key or a request id, so the number of series follows your config and not your traffic. Spend per user is in the usage records and `GET /v1/usage`. A model name is a label when the config sets it. Behind a wildcard route whose target sets no model, the caller picks the name, so it becomes a label only once a provider has answered for it, for at most 200 names, and is counted as `other` otherwise. `/healthz`, `/readyz` and `/metrics` are not counted as requests.

</details>

### Tracing

Set `otel.endpoint` to the base URL of an OTLP/HTTP collector and transponder exports a trace for every call, with a span for each provider it tried. It is off by default.

```yaml
otel:
  endpoint: http://collector:4318   # spans are posted to /v1/traces
  headers:                          # optional, for a collector that needs a key
    Authorization: Bearer ${OTEL_KEY}
  sample_ratio: 0.1                 # optional, the share of traces that start here; default all
```

<details>
<summary>What a trace holds</summary>

- Each call is one span, named after the endpoint, such as `POST /v1/chat/completions`, with the status code, route, provider, model, tokens, cost and number of fallbacks.
- Each attempt on a provider is a child span, such as `chat gpt-4o-mini` (for chat, `/v1/messages` and `/v1/responses`) or `embeddings text-embedding-3-small`, with the provider, the model, its tokens, and for a failed attempt the reason (`server_error`, `rate_limited`, `timeout` and the others listed under `transponder_fallbacks_total`) and the provider's status code. A route that fell back shows every target it tried, in order.
- Spans never hold prompt or completion text, and never a provider's error message, since those can quote the prompt.
- Only calls from a caller with a valid key or token are traced. A request that fails to sign in, a probe and a scrape leave no span, so someone without a key cannot fill your collector.
- `traceparent` and `tracestate` from the caller are kept. A call that arrives with a `traceparent` joins that trace and follows its sampled flag, and `sample_ratio` only decides for traces that start at the gateway. The provider is sent a `traceparent` that names the attempt's span, and `tracestate` as it came. A `tracestate` over the 512 characters the standard asks for is still passed on but left off the exported spans. With tracing off both headers are passed on unchanged.
- Spans are sent in batches every 5 seconds, over OTLP/HTTP with JSON bodies, which the OpenTelemetry Collector, Jaeger, Tempo and Grafana Alloy all accept on port 4318. OTLP over gRPC (port 4317) is not supported. A collector that is down or slow never holds up a call: spans that cannot be sent are dropped and counted in `transponder_events_dropped_total{sink="otlp"}`.
- The endpoint and the ratio can also come from the environment, as `TRANSPONDER_OTEL__ENDPOINT` and `TRANSPONDER_OTEL__SAMPLE_RATIO`. Headers are set in the file, where `${VAR}` keeps a key out of it.

</details>

### Updates

transponder never updates itself. To see what a newer release changes before you install it:

```shell
transponder --check-update --config transponder.yaml
```

It lists every release newer than the one running, says how urgent the update is (security fixes, breaking changes, bug fixes or new features) and puts first the changes that touch your config, such as a fix to a provider type you use. It only reads the public release list on GitHub.

<details>
<summary>Update news in the logs</summary>

Set `update_check: true` (or `TRANSPONDER_UPDATE_CHECK=true`) and transponder checks at start and once a day, and logs one `update available` line with its urgency, how many releases behind it is and how many changes touch your config. It is off by default, and a failed check is only logged at debug level. You can also watch the repository for releases on GitHub, or let Dependabot or Renovate bump the image tag.

</details>

## Documentation

| Page | What is in it |
|---|---|
| [docs/configuration.md](docs/configuration.md) | Every config key with its default and environment variable, checked against the code by a test |
| [docs/self-hosting.md](docs/self-hosting.md) | Serving your own models from several GPU servers, with a cloud fallback, caps, health checks and keys for each person |
| [docs/architecture.md](docs/architecture.md) | How the code is built and why, and how to add a provider or a dialect |
| [docs/benchmarks.md](docs/benchmarks.md) | How fast it is, against v0.2.4, and how to measure it yourself |
| [docs/failure-modes.md](docs/failure-modes.md) | What happens when a provider, the store, the caller or the config goes wrong, each with its test |
| [docs/design.md](docs/design.md) | The design the project was built from |
| [api/openapi.yaml](api/openapi.yaml) | The admin API |
| [demo/README.md](demo/README.md) | The demo, its services and its dashboard |
| [CHANGELOG.md](CHANGELOG.md) | Every change, by release |

## Part of mothership

transponder works on its own. It is also one of four projects that fit together:

- [airlock](https://github.com/raven-clown/airlock): an MCP gateway
- [rosetta](https://github.com/raven-clown/rosetta): serve one agent over MCP, A2A, ACP and AG-UI
- [logbook](https://github.com/raven-clown/logbook): shared agent memory as an MCP server
- transponder: the model gateway they call

The same user token flows through all four, so an agent's tool calls, memories and model spend line up under one person. The shared rules are in the [mothership contract](https://github.com/raven-clown/mothership/blob/main/CONTRACT.md).

## Roadmap

Released:

- **v0.1.0** config, SQLite, API keys, OpenAI and Ollama, streaming, embeddings
- **v0.2.0** provider registry, split timeouts, `GET /v1/models`
- **v0.2.2** the Anthropic API in and out, Gemini, translation between dialects, Claude Code
- **v0.2.3** budgets, token limits and request limits
- **v0.2.4** fallback with a cooldown, `GET /v1/usage`
- **v0.3.0** OIDC and roles, access per route, the admin API with an audit log, Postgres and several replicas, metrics, tracing, the demo, images, the Responses API, and the speed work in [docs/benchmarks.md](docs/benchmarks.md)
- **v0.4.0** pools of self-hosted GPU servers: tiers and weights, health checks, a concurrency cap with a wait queue shared across replicas, and defaults and bounds per route ([guide](docs/self-hosting.md))
- **v0.4.1** fixes from outside contributors, and a warning for a `queue_timeout` that can never apply
- **v0.5.0** Claude Code on any route with a local `count_tokens`, `transponder keys list`, `disable` and `enable` with key expiry, health check thresholds, embeddings `dimensions` for Gemini, `GET /v1/models/{model}`, Fireworks AI, and the attempt timeout on plain calls

Next: translating the Responses API for Anthropic and Gemini targets, stored responses tied to their caller, organisations, Bedrock and Vertex, caching, and the mothership web console. The release plan is in [design section 15](docs/design.md#15-release-plan), and the work is tracked in [issues](https://github.com/raven-clown/transponder/issues).

## How to help

- **No issue needed.** Bug fixes, docs, tests and new providers can go straight to a pull request. For a bigger change, open a draft pull request or an issue with a few lines on the design first. [CONTRIBUTING.md](CONTRIBUTING.md) has the details.
- **Add a provider.** It is the easiest way to add something big: a package, one line in the registry and a row in the table above. [The walkthrough](docs/architecture.md#add-a-provider) shows each step, and the [`adapter`](https://github.com/raven-clown/transponder/labels/adapter) label lists the ones people asked for.
- **Pick an issue** labeled [`good first issue`](https://github.com/raven-clown/transponder/labels/good%20first%20issue). Each one says which files to change and which tests to add.
- **Report a bug or ask for something** with one of the [issue forms](https://github.com/raven-clown/transponder/issues/new/choose). Questions and ideas are welcome too.

Star or watch the repository to follow along.

<a href="https://github.com/raven-clown/transponder/graphs/contributors"><img src="https://contrib.rocks/image?repo=raven-clown/transponder" alt="Contributors to transponder"></a>

## License

[Apache-2.0](LICENSE)
