# transponder demo

transponder in front of a fake provider, with calls flowing through it and a Grafana dashboard that shows requests, latency, tokens, cost, fallbacks, limits, and a pool of two servers with caps, a queue and health checks. Traces go to Jaeger. Nothing leaves your machine and no provider key is needed.

![The transponder dashboard in Grafana](dashboard.jpg)

## Run it

You need Docker with Compose v2 and about 4 GB of disk for the images, most of it the Go build image and Grafana.

```shell
git clone https://github.com/raven-clown/transponder.git
cd transponder/demo
docker compose up --build -d --wait
```

Then open:

| | URL | |
|---|---|---|
| Dashboard | http://localhost:3000 | Grafana opens on the transponder dashboard. Data shows within a minute. Sign in as `admin` / `admin` to edit. |
| Traces | http://localhost:16686 | Jaeger. Pick the service `transponder` and click Find Traces. |
| Prometheus | http://localhost:9090 | Try `sum by (code) (rate(transponder_requests_total[1m]))`. |
| Gateway | http://localhost:8080 | The OpenAI and Anthropic APIs, with the keys below. |

The first `up` downloads the images and compiles transponder: about 80 seconds on a fast connection with the Go image already there, longer on a slow one. Later starts take about 25 seconds. Every panel has data within a minute after that.

If a port is taken, choose another before `up`, such as `DEMO_GRAFANA_PORT=3001`. The variables are `DEMO_GATEWAY_PORT`, `DEMO_GRAFANA_PORT`, `DEMO_PROMETHEUS_PORT` and `DEMO_JAEGER_PORT`.

`./check.sh` checks a running demo from outside and says what is missing, if anything. On the way it stops `gpu-slow` for about 15 seconds to check that the [pool](#a-pool-of-two-servers) goes on without it, then starts it again. CI runs it on every pull request.

Stop it, and delete its data, with:

```shell
docker compose down -v
```

## What runs

| Service | What it is |
|---|---|
| `transponder` | The gateway, built from this repository with [`transponder.yaml`](transponder.yaml). |
| `upstream` | A fake OpenAI-compatible provider: chat, streamed chat, the Responses API (plain and streamed) and embeddings, with made-up answers after 80 to 600 ms. |
| `flaky` | The same, answering 503 to about a third of its calls. |
| `gpu-fast`, `gpu-slow` | The same again, standing in for two GPU servers of your own that run one model. `gpu-fast` answers in 300 to 900 ms, `gpu-slow` in 1 to 2.5 seconds. |
| `seed` | Puts five API keys in the store before the gateway starts, then exits. |
| `traffic` | Sends about four calls a second through the gateway, Responses API calls included, and now and then 20 at once to the pool. |
| `prometheus` | Scrapes `/metrics` every 5 seconds on the gateway's ops port, where no key is needed. |
| `grafana` | The dashboard, provisioned from [`grafana/`](grafana). |
| `jaeger` | Takes the traces over OTLP on port 4318 and shows them. |

`upstream`, `flaky`, `gpu-fast`, `gpu-slow`, `seed` and `traffic` are one small program in [`sim/`](sim). It is for this demo only and is not part of transponder.

## What you see

The routes and limits in [`transponder.yaml`](transponder.yaml) are set up so every panel has something to show:

- `fast` and `embed` go to the provider `steady`, which is the `upstream` service, as the models `gpt-4o-mini` and `text-embedding-3-small`. Their real prices apply, so the cost panel shows what the same traffic would cost there.
- Some calls use the Responses API (`/v1/responses`), plain and streamed, on `fast`. Their endpoint shows as `responses` on the requests panel and in Jaeger, with their tokens, cached and reasoning tokens, and cost.
- `smart` tries the provider `flaky` as `gpt-5` first and falls back to `steady` as `gpt-4o`. The fallback panel shows `smart: flaky to steady (server_error)`. After three failures in a row `flaky` cools down for 30 seconds and is tried last, so the fallbacks come in waves.
- The key `batch` may make 10 calls a minute and is sent about 26, so the limit panel shows `rate_limited`.
- The key `trial` has a daily budget of a fifth of a cent. It is spent within a minute or two, and then the limit panel shows `budget_exceeded`.
- `private` lets in only the key `alice` (`allow: ["key:alice"]`). The demo sends `bob` there too, so the panel of requests by status code shows a line for 403.
- A few calls use a key that does not exist (401) or a model with no route (404).

In Jaeger, a call on `smart` that fell back has one span for the call and one for each provider it tried, the first marked as an error with its reason. The spans carry the provider, model, status, tokens and cost, never the prompt or the answer.

## A pool of two servers

The route `local-pool` serves one model from two servers of your own, with a cloud model behind them for when both are busy:

```yaml
providers:
  - {name: gpu-fast, type: vllm, base_url: "http://gpu-fast:9000/v1", health_check: {interval: 2s}}
  - {name: gpu-slow, type: vllm, base_url: "http://gpu-slow:9000/v1", health_check: {interval: 2s}}
routes:
  - match: local-pool
    queue_timeout: 5s
    targets:
      - {provider: gpu-fast, model: qwen3-32b, tier: 1, weight: 2, max_concurrency: 4}
      - {provider: gpu-slow, model: qwen3-32b, tier: 1, weight: 1, max_concurrency: 2}
      - {provider: steady, model: gpt-5-mini, tier: 2, max_concurrency: 2}
```

![The pool panels: attempts running on each target, the health checks of both servers, calls waiting for a slot and how long they waited](pool.jpg)

- **Attempts running, by target.** `gpu-fast` and `gpu-slow` share tier 1, where the target with the fewest calls running for its weight goes first. While calls overlap, `gpu-fast` runs about two for each one on `gpu-slow`; a call that arrives alone goes to `gpu-fast`. Neither ever runs more than its `max_concurrency`, 4 and 2. A full server is skipped without counting as a failure, and when both are full the call goes to `steady` as `gpt-5-mini` in tier 2, which takes 2 at a time.
- **Calls waiting for a slot** and **Wait for a slot.** About three times a minute the traffic sends 20 calls to `local-pool` at once, more than its 8 slots. The rest wait, first in first out, for the first slot freed, up to `queue_timeout: 5s`; a call still waiting then would get 429 `upstream_busy`. Prometheus looks at the queue every 5 seconds, so it misses some, but every wait is in the wait panel.
- **Health checks.** The gateway probes both servers every 2 seconds at `GET /v1/models`. Two failed probes in a row mark one down, and its targets go last in every route until a probe passes. `check.sh` stops `gpu-slow` to show this; you can too:

  ```shell
  docker compose stop gpu-slow
  # within about 10 seconds the panel shows it down, and its calls go to gpu-fast and the cloud
  docker compose start gpu-slow
  ```

Both servers are `type: vllm`, which costs nothing, so only the calls that reach the cloud show on the cost panel. With [two replicas](#two-replicas-on-postgres), each replica counts its own slots, so the pool takes up to twice as many calls at once. With servers of your own, divide each cap by the number of replicas.

## Call it yourself

The keys are fixed so this page can name them. They are public, so never use this setup outside your machine.

| Key | What it is for |
|---|---|
| `tp_demo_alice`, `tp_demo_bob` | Ordinary callers; only `alice` may use the model `private` |
| `tp_demo_batch` | 10 calls a minute |
| `tp_demo_trial` | A fifth of a cent a day |
| `tp_demo_viewer` | The `viewer` role, which may read `/metrics` on the gateway's port |
| `tp_demo_admin` | The `admin` role, only in [two replicas on Postgres](#two-replicas-on-postgres) |

```shell
curl http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer tp_demo_alice" \
  -d '{"model":"smart","messages":[{"role":"user","content":"hello"}]}' -i
```

The answer's headers name the provider that answered (`X-Transponder-Provider`), how many targets it fell back past (`X-Transponder-Fallbacks`), and the tokens and cost (`X-Usage-*`). Send a `traceparent` header and the call joins your trace.

```shell
curl http://localhost:8080/v1/usage -H "Authorization: Bearer tp_demo_trial"
curl http://localhost:8080/metrics -H "Authorization: Bearer tp_demo_viewer"
```

The gateway also printed an admin key when it first started: `docker compose logs transponder | grep tp_`.

## Two replicas on Postgres

[`docker-compose.replicas.yml`](docker-compose.replicas.yml) runs the same demo with two transponder replicas on one Postgres, the setup for more than one gateway behind a load balancer:

```shell
docker compose -f docker-compose.yml -f docker-compose.replicas.yml up --build -d --wait
./check.sh && ./check-replicas.sh
docker compose -f docker-compose.yml -f docker-compose.replicas.yml down -v
```

- Both replicas read [`transponder.yaml`](transponder.yaml); the override only points them at Postgres. Keys, the config from the admin API, usage and limit counters live there, shared.
- The seed writes the demo keys to Postgres, plus `tp_demo_admin`, an admin key for the checks. A single gateway prints its own admin key at first start; with two, the seed makes one both know.
- `traffic` sends every other call to each replica, and Prometheus scrapes both. The dashboard adds them up; `sum by (instance) (rate(transponder_requests_total[1m]))` in Prometheus shows them apart.
- The second replica's gateway is on http://localhost:8081, or `DEMO_GATEWAY_2_PORT`.

`./check-replicas.sh` checks that both replicas run on Postgres and answer calls, that the key `trial` runs out of its daily budget on both with the spend counted once, and that a route made through `POST /admin/v1/routes` on the first replica is listed by `GET /v1/models` on the second within 5 seconds. Try that last one yourself:

```shell
curl localhost:8080/admin/v1/routes -H "Authorization: Bearer tp_demo_admin" \
  -d '{"match":"mine","targets":[{"provider":"steady","model":"gpt-4o-mini"}]}'
curl localhost:8081/v1/models -H "Authorization: Bearer tp_demo_alice"
```

The Postgres password `demo` and the `secrets_key` in the override are public, like the demo's keys. They are for this demo on your machine only.

## Use your own provider

Replace a provider in `transponder.yaml` with a real one, for example:

```yaml
providers:
  - {name: steady, type: openai, api_key: "${OPENAI_API_KEY}"}
```

and pass the key through to the container in `docker-compose.yml` under `transponder.environment`. Stop the `traffic` service first, or it will spend your money: `docker compose stop traffic`.
