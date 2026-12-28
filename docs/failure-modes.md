# Failure modes

What can go wrong around transponder, what it does then, and the test that holds it to that. Paths are relative to the repository root.

## Upstream down

A target that cannot be reached, answers 5xx, 429, 408, 401 or 403, or closes before it answers, is skipped, and the next target of the route is tried. The response carries `X-Transponder-Fallbacks` with the number of times the call moved to another target that then ran an attempt, the same moves `transponder_fallbacks_total` counts. A 400, 404, 413 or 422 from the provider is the caller's own mistake, which another provider would not fix, so it goes back to the caller as is. When every target fails, the caller gets 502 `upstream_error` naming the last provider. When every target the route tried was rate limiting, that is, 429 or Anthropic's 529, the caller gets 429 `upstream_rate_limited` instead, with `Retry-After` set to the earliest deadline the providers gave, less the time already spent trying them, or one second when none gave a wait. A provider that answers `Retry-After: 0` is ready at once, which is a deadline that has arrived rather than the absence of one, so its wait outranks a later provider's longer one. A target that skips the request as unsupported never answered, so a route that mixes a rate limit with a skip, or with another failure, keeps the 502. A 429 whose body names a spent quota, as OpenAI's `error.code: insufficient_quota` does, is not a rate limit: no wait clears it, so the target counts as failed and the route keeps the 502.

After `settings.cooldown_failures` failures in a row (default 3), a target is put last in every route for `settings.cooldown` (default 30s). It is still tried when every other target has failed, and one success ends the cooldown. The cooldown is measured on the monotonic clock, and a config reload keeps it.

| Behaviour | Test |
|---|---|
| Fall back on 5xx, 429, 529, 401 and a closed connection | `TestFallbackOnServerError`, `TestFallbackReasons` in `internal/server/fallback_test.go` |
| No fallback on the caller's own bad request | `TestNoFallbackOnBadRequest` in `internal/server/fallback_test.go` |
| Every target fails | `TestAllTargetsFail` in `internal/server/fallback_test.go` |
| Every target that can take the request is rate limiting | `TestAllTargetsRateLimited`, `TestRateLimitWithSkippedTarget`, `TestRateLimitedWithoutRetryAfter`, `TestRateLimitThenServerError` in `internal/server/fallback_test.go`, and `TestRateLimitRetryAfterCountsDown`, `TestRateLimitKeepsAnExpiredDeadline` in `internal/server/rate_limit_deadline_test.go` |
| A `Retry-After` is read in both forms and bounded | `TestRetryAfter` in `internal/provider/provider_test.go` |
| A deadline that has run out stays the earliest one | `TestRateLimitKeepsAnExpiredDeadline` in `internal/server/rate_limit_deadline_test.go` |
| A provider ready now outranks a later deadline | `TestRateLimitImmediateOutranksALaterDeadline` in `internal/server/fallback_test.go` |
| A 429 that names a spent quota is a failure, not a wait | `TestQuotaExhaustedIsNotRateLimit`, `TestQuotaExhaustedStaysAFailureBesideARateLimit` in `internal/server/fallback_test.go` |
| Cooldown order, end and restart | `TestCooldown` in `internal/router/router_test.go`, `TestCooldownSkipsFailingTarget` in `internal/server/fallback_test.go` |
| A reload keeps the cooldowns | `TestLoadLiveKeepsCooldowns` in `cmd/transponder/main_test.go`, `TestKeepHealth` in `internal/router/router_test.go` |
| The record of failing targets stays bounded | `TestHealthIsBounded` in `internal/router/router_test.go` |

## A backend that dies mid-pool

A route whose targets share a tier spreads calls by load. When one server of the pool dies, the calls running on it fail and fall back like any other failure, to the next target of the plan, which is another server of the same tier when there is one. With a `health_check` on the provider, each replica probes it every interval; by default, two failed probes in a row mark it down and one pass marks it up again. Set `down_after` and `up_after` to change those thresholds. While down, every route puts its targets last, whatever their tier, alongside targets in cooldown, so calls stop reaching it before they wait on it. It is still tried when every other target has failed. A successful call does not mark it up, so a server that answers some calls and fails its probe stays last. A provider without a health check relies on the cooldown alone.

| Behaviour | Test |
|---|---|
| A down provider's targets go last in every route, and a route with no other target still tries it | `TestPlanDownLast` in `internal/router/probe_test.go` |
| Configured probe thresholds mark a provider down and up, and an answer below 500 passes | `TestProbeThresholds`, `TestProbeStates`, `TestProbeConnectFailure` in `internal/router/probe_test.go` |
| Probes carry no key | `TestProbeSendsNoCredentials` in `internal/router/probe_test.go` |
| A reload starts, stops and resets probes as providers change | `TestProberSync` in `internal/router/probe_test.go`, `TestLoadLiveSyncsProbes` in `cmd/transponder/main_test.go` |
| Calls running on a target are counted until their stream ends, and a failed attempt gives its count back | `TestInflightDuringStream` in `internal/server/inflight_test.go`, `TestBeginEnd` in `internal/router/router_test.go` |

## A probe that hangs

A probe gives up after its interval or 10 seconds, whichever is shorter, and counts as a `timeout` failure. Ticks that arrive while a probe is still running are dropped, so a hung server never has probes stacked against it, and calls never wait on a probe: a plan reads the last result only.

| Behaviour | Test |
|---|---|
| A hung probe ends at its timeout as a failure | `TestProbeStates` in `internal/router/probe_test.go` |
| No second probe starts while one hangs | `TestProbeNoOverlap` in `internal/router/probe_test.go` |

## Upstream slow

`settings.attempt_timeout` (default 1m) bounds a target's first event when streaming. For non-streamed calls it bounds response headers only when another target could take the call; the last target, or one whose other targets would all refuse the request, runs until `settings.request_timeout`. A target past its attempt timeout is skipped as above, with the reason `timeout`. A provider with `providers[].attempt_timeout` set runs on that value instead, so a slow-starting local model and a fast cloud API can share a route. Once headers arrive, the body may use the rest of `settings.request_timeout`. There is no timeout between two events of a stream, since a reasoning model can be silent for minutes: a stream that stalls after its first output runs until `request_timeout`, ends with an error event, and counts as a failure toward the target's cooldown.

| Behaviour | Test |
|---|---|
| Attempt timeout before the first event | `TestAttemptTimeoutBeforeFirstEvent` in `internal/server/timeout_test.go` |
| Each target runs on its provider's attempt timeout, else the global one | `TestAttemptTimeoutPerTarget` in `internal/server/timeout_test.go` |
| A non-streamed call is not cut for targets that would refuse it | `TestNoClockWhenNoOtherTargetCanTakeTheCall` in `internal/server/header_timeout_test.go` |
| A slow answer that has started is not cut | `TestAttemptTimeoutSparesSlowAnswers` in `internal/server/timeout_test.go` |
| Request timeout, streamed and not | `TestRequestTimeout`, `TestRequestTimeoutNonStreaming` in `internal/server/timeout_test.go` |
| The request deadline stops fallback | `TestRequestDeadlineStopsFallback` in `internal/server/fallback_test.go` |
| A stream that stalls after its first output ends at the request timeout and cools its target down | `TestStalledStream` in `internal/server/stall_test.go` |

## Partial stream

Events that carry no output yet (an OpenAI role chunk, `message_start`, a ping, an empty text block start, `response.created`, at most 64 of them) are held back until the first event that does. Until then nothing has reached the caller, so a stream that ends or sends an error, such as Anthropic's `overloaded_error` right after `message_start`, falls back like any other attempt. After that the caller already has the headers and part of the answer, so there is no fallback. The stream ends with an error event (`upstream_error`) in the caller's dialect, the status stays 200 and the usage trailers are sent, usage is recorded as estimated for what was sent, and the cut counts as a failure toward the target's cooldown. An event over 16 MiB is treated as a cut, and so is an event a translated stream cannot read.

| Behaviour | Test |
|---|---|
| Fallback before the first event | `TestStreamFallbackBeforeFirstEvent` in `internal/server/fallback_test.go` |
| Fallback after opening events that carry no output, on every streamed path | `TestStreamFailsInItsOpening` in `internal/server/opening_test.go`, `TestOpen` in `internal/server/opening_internal_test.go` |
| No fallback after output, error event sent once | `TestStreamNoFallbackAfterFirstByte` in `internal/server/fallback_test.go`, `TestStreamFailsAfterOutput` in `internal/server/opening_test.go` |
| Oversized and malformed events, before and after output, with status, headers and trailers | `TestBadUpstreamEvents` in `internal/server/hardening_test.go` |
| A finished stream whose last line holds no event is not taken for a cut | `TestReaderEndsCleanly` in `internal/sse/sse_test.go`, `TestChatStream` in `internal/provider/gemini/gemini_test.go` |
| A cut stream counts toward cooldown | `TestCutStreamsCoolTheTargetDown` in `internal/server/fallback_review_test.go` |

## Huge body

A request body over 20 MiB is refused with 413 `body_too_large`. When the caller declares the length, this happens before the body is read. A provider response over 64 MiB is refused with 502 `upstream_too_large` and is not retried on another target. A translated inline image over 5 MiB is a 400 `image_too_large`.

| Behaviour | Test |
|---|---|
| Request body over the cap, declared and not | `TestChatCompletionsBodyTooLarge`, `TestChatCompletionsDeclaredBodyTooLargeWithoutReading`, `TestChatCompletionsUnknownLengthBodyTooLarge` in `internal/server/chat_test.go`, `TestResponsesBodyTooLarge` in `internal/server/responses_test.go` |
| Provider response over the cap | `TestUpstreamBodyTooLarge` in `internal/server/embed_test.go` |
| Inline image over the cap | `TestInlineImageSizeCap` in `internal/server/images_test.go` |
| A body of about 16 MiB in any script reaches the provider unchanged, in every dialect pair | `TestUnicodeAndLargeMessages` in `internal/server/hardening_test.go` |

## Caller gone

A caller that disconnects ends the call: the upstream request is cancelled through its context, and no other target is tried. The call is recorded with status 499 and logged at info level, and the target is not counted as failing. When the caller left before the answer while a provider had the request, what the call reserved against the caller's limits stays counted, since the provider may have done and billed the work. A call that ends while it waits in a route's queue, because its caller left or its deadline passed, had nothing at a provider then, so its reservation is given back. An admin API write whose caller leaves after the commit stays committed, and its reload runs to the end.

| Behaviour | Test |
|---|---|
| No fallback after the caller leaves | `TestNoFallbackAfterCallerLeaves` in `internal/server/fallback_test.go` |
| The upstream request is cancelled on every path, and the call is recorded as 499 without a warning | `TestCallerDisconnect` in `internal/server/disconnect_test.go` |
| An admin write's reload does not run on the caller's context | `TestCreateKey` in `internal/admin/keys_test.go`, `TestCheckWithCancelledContext` in `internal/runtime/runtime_test.go` |
| A caller that leaves during the identity provider key fetch gets 503, not 500 | `TestOIDCCallerGivesUpDuringFetch` in `internal/auth/oidc_test.go` |
| A caller that leaves is not taken for a limit store outage | `TestFailoverCancelledCaller` in `internal/limits/failover_test.go` |
| A call that ends in the queue gives its reservation back; one that ends during an attempt keeps it | `TestReservationGivenBackWhenCallEndsInQueue` in `internal/server/reservation_test.go` |

## Store locked or full

**SQLite locked.** transponder writes through one connection and reads in WAL mode, so its own writes never lock each other out. When another process holds the write lock, such as a backup tool or a second transponder pointed at the same file, a write waits up to 5 seconds (`busy_timeout`) and then fails.

**Disk full.** A write fails with `database or disk is full`. What is already stored stays readable, and writes work again once there is room. An admin API write that fails is rolled back and answered 500. A usage record that cannot be written is logged and counted in `transponder_events_dropped_total`, and the call itself still succeeds.

**Postgres unreachable.** A call that cannot reach the limit counters follows `limits.on_store_error`. With `local` (the default), each replica counts locally with its share of each limit. With `deny`, the call is answered 503 `overloaded`. A call whose targets are all free checks no budget and no `llm.cost_usd` counter, so where those are its only limits it still runs. `GET /v1/usage` answers 503 `overloaded` under `deny` too, rather than show counters it cannot read as unused. Each reservation is settled in the store that counted it, so a call that spans an outage neither loses spend from the shared budget nor takes it off other calls. A reload that cannot read the store keeps the config it has.

**API keys while the store is down.** Every call with an API key looks the key up in the store. When that lookup fails because the store cannot be reached for now (Postgres refuses or drops the connection, is shutting down or has no free connections, SQLite is busy, locked or cannot open its file, the store was closed, or the lookup timed out), the caller gets 503 `store_unavailable` with `Retry-After: 5`, in its own dialect, on every gateway endpoint and the admin API, and one warning is logged per call. SDKs retry a 503 and treat a 500 as a bug, so the outage is reported as one that passes. A caller who left during the lookup is logged at debug level only and recorded as 499, as under "Caller gone", so it does not show as an outage on dashboards. Any other lookup error, such as a key row that does not decode or a query a bad migration broke, is not an outage a retry would fix: it stays a 500 and is logged as an error. Callers with an OIDC token are checked without the store and keep being served; their usage records follow the usage write rules above.

**Migrations on an old file.** Each migration runs in its own transaction with its version row, so a failed migration leaves the file as it was before that migration. A v0.2.x database upgrades in place and keeps its usage.

| Behaviour | Test |
|---|---|
| A write waits for another process's lock | `TestWriteWaitsForALockedDatabase` in `internal/store/sqlite/failure_test.go` |
| A full database fails writes, keeps reads and recovers | `TestWriteFailsWhenTheDatabaseIsFull` in `internal/store/sqlite/failure_test.go` |
| A failed usage write is counted | `TestMetricsCountDroppedUsageRecords` in `internal/server/metrics_test.go` |
| Key callers get 503 `store_unavailable` while the store is down, token callers are served | `TestStoreErrorWhileAuthenticating` in `internal/server/oidc_test.go`, `TestStoreDownWhileAuthenticating` in `internal/admin/admin_test.go` |
| A caller who left during the key lookup is not logged as an error, and is counted as 499 | `TestCallerLeavesDuringKeyLookup` in `internal/server/oidc_test.go`, `TestStoreDownWhileAuthenticating` in `internal/admin/admin_test.go` |
| Only an outage is `store_unavailable`; a broken key row or query stays a 500 | `KeyByHashUnavailable` in `internal/store/storetest`, `TestOutage`, `TestOutageSQLiteCodes` (a busy file, a file that cannot be opened and a syntax error, from the driver) and `TestKeyByHashBrokenRowIsNotAnOutage` in `internal/store/sqlite/outage_test.go`, `TestOutage` in `internal/store/postgres/outage_test.go`, `TestAuthenticateStoreError` in `internal/auth/auth_test.go` |
| Limit store down, local and deny | `TestLimitStoreDown` in `internal/server/limits_test.go`, `TestFailoverLocalShare`, `TestFailoverDeny`, `TestAdmitWhenTheStoreFails` in `internal/limits/failover_test.go` |
| A call to free targets runs under `deny` while the store is down | `TestFreeCallWhenTheStoreFails` in `internal/limits/failover_test.go` |
| `GET /v1/usage` answers 503 under `deny` while the store is down | `TestUsageWhenTheStoreFails` in `internal/server/limits_test.go`, `TestStatusWhenTheStoreFails` in `internal/limits/failover_test.go` |
| A reservation settles where it was counted | `TestFailoverSettlesWhereReserved` in `internal/limits/failover_test.go` |
| Migrations on an old file and a failed migration | `TestMigrationKeepsUsage` in `internal/store/sqlite/usage_test.go`, `TestMigrateRollsBack`, `TestMigrationsExpandAndContract` in `internal/store/sqlite/sqlite_test.go` |
| A reload when the store cannot be read | `internal/runtime/runtime_test.go` |

## Clock jump

Budgets and token allowances count per UTC day and month. When the clock jumps back across midnight, the counter stays on the later day, so the earlier day's allowance is not handed out again; a settlement dated before the jump does not change the later day. A jump forward starts the new window as the real midnight would. Cooldowns and timeouts use Go's monotonic clock, so a wall clock jump does not lengthen or shorten them. OIDC tokens are checked against the wall clock with `auth.oidc.clock_skew` (default 1m) on `exp`, `nbf` and `iat`.

| Behaviour | Test |
|---|---|
| A jump back or forward across midnight | `TestMemoryClockJumps` in `internal/limits/store_test.go` |
| Day and month windows in UTC | `TestWindows` in `internal/limits/store_test.go` |
| Token expiry with skew | `TestOIDCClockSkew` in `internal/auth/oidc_test.go` |
| A token issued in the future, malformed `nbf` or `iat` | `TestOIDCTimeClaims` in `internal/auth/oidc_test.go` |

## Bad config

A config file that does not load stops the start with an error that names the key, and `transponder --config-test` checks a file without starting. A missing `${VAR}` is an error that names it; variables are filled into the parsed YAML, so a value with `#`, quotes or newlines cannot change the file's structure.

While running, the runtime config (providers, routes, budgets, profiles) is reloaded when `config_version` changes. A config that fails to load leaves the old one serving and shows in `/admin/v1/status`, and calls already running finish on the config they started with. An admin API write that would leave a config that does not load is refused with 400 `invalid_config`. A config file whose items no longer fit the items made through the admin API is refused at start, and the stored config is kept.

| Behaviour | Test |
|---|---|
| File and environment errors | `TestLoadRejects`, `TestLoadExpandsEdgeCases`, `TestLoadIntEnvOverride` in `internal/config/config_test.go`, `FuzzExpand` in the same file |
| `--config-test` | `TestConfigTest` in `cmd/transponder/main_test.go` |
| A bad reload keeps the old config, in-flight calls keep theirs | `internal/runtime/runtime_test.go` |
| An admin write that breaks the config is rolled back | `TestInvalidConfigRollsBack` in `internal/admin/items_test.go` |
| A config file that conflicts with API items | `TestSyncFileKeepsTheStoreLoadable` in `internal/admin/runtime_test.go` |
| Providers left with no routes answer `model_not_found`, not echo | `TestBuildRouterProvidersWithoutRoutes` in `cmd/transponder/main_test.go` |

## Every backend full

A target with `max_concurrency` takes that many attempts at once: across every replica when the limit counters are in Postgres, and on each replica otherwise (see "Many replicas" for how the shared count behaves). A call that finds it full moves on to the next target, counted in `transponder_fallbacks_total` with `reason="busy"` once another target takes the call; a full target is not failing, so it gets no cooldown. When every target the call has left is full, it waits up to the route's `queue_timeout` for the first of them to free a slot. With slots counted on each replica, the wait is first in, first out on that replica: a slot freed while calls wait goes to the oldest of them, never to a call that just arrived. A target in cooldown or found down by its health check is left out of the wait while a healthy target is full, even when it has a free slot: its attempts fail fast and free its slots first, so it would take every queued call. So a call whose healthy targets stay full for the whole `queue_timeout` gets 429 `upstream_busy`, even when a target in cooldown, perhaps from a short run of 429s, had a free slot all along. Once the healthy ones have failed, the call waits for it, as a plan tries it last. A queued call whose attempt fails waits again for the full targets it has not tried, in what is left of `queue_timeout`. With no slot in time, or with `queue_timeout: 0s`, the call gets 429 `upstream_busy` with `Retry-After: 1`, which SDKs retry, and `transponder_limited_total{reason="upstream_busy"}` counts it. If a target failed on the way, the caller gets that failure instead, since it says more about the outage than a full queue does. A caller who leaves while queued is taken off the queue at once. The slot of an attempt is given back however it ends: an answer, an upstream error, a stream cut after its first byte, or the caller leaving mid-stream. Slots held when the config reloads stay counted on the new one, and calls planned before the reload take their slots under the new caps. A reload that removes or raises a cap serves the calls already queued at once. A call does not wait for a full target that could never take its request, such as the Responses API on a provider that does not speak the OpenAI API, or a target of a provider type that has already refused it: it gets the refusal at once, as it would with no cap.

When a replica already has `max_queued` calls waiting on the route, the next call that would wait gets 429 `upstream_busy` with `Retry-After: 1` immediately. This increments `transponder_limited_total{reason="upstream_busy"}`. By default the queue has no size limit.

| Behaviour | Test |
|---|---|
| A full target is skipped and not put in cooldown | `TestBusyTargetSkipped` in `internal/server/busy_test.go` |
| 429 `upstream_busy` in each dialect | `TestBusyAnswer` in `internal/server/busy_test.go` |
| A call that finds `max_queued` calls waiting gets 429 at once | `TestQueueMaxQueued` in `internal/server/busy_test.go` |
| A call whose target fails still falls back to a free one while the queue is full | `TestMaxQueuedKeepsFallback` in `internal/server/busy_test.go` |
| Calls waiting during a reload stay counted against `max_queued` | `TestQueueCountSurvivesReload` in `internal/router/router_test.go` |
| A reload that changes `max_queued` holds for calls planned before it | `TestQueueLimitChangesOnReload` in `internal/router/router_test.go` |
| A queued call is served by the first target to free a slot | `TestQueueServesFreedSlot` in `internal/server/busy_test.go`, `TestWaitFirstFreed` in `internal/router/slots_test.go` |
| Waiters are served in order, ahead of new calls | `TestWaitFIFO` in `internal/router/slots_test.go` |
| A failing target does not take queued calls while a healthy one is full, and takes the call once the healthy one has failed | `TestQueueSkipsFailingTarget` in `internal/server/busy_test.go` |
| A failing target with a free slot does not get the call before it waits for a full healthy one | `TestFailingTargetWaitsBehindFullHealthyOne` in `internal/server/busy_test.go` |
| A call that ends in the queue gives its reservation back | `TestReservationGivenBackWhenCallEndsInQueue` in `internal/server/reservation_test.go` |
| A call planned before a reload takes its slot under the new cap: lowered, raised, added or removed | `TestOldPlanTakesNewCap` in `internal/router/slots_test.go` |
| A reload that removes or raises a cap serves the calls queued under the old one at once | `TestCapChangeWithCallsQueued` in `internal/router/slots_test.go` |
| A call is not queued on a full target that could never take its request | `TestQueueSkipsTargetThatCannotTake` in `internal/server/busy_test.go` |
| A fallback is counted only once another target takes the call, and names that target | `TestFallbackCountedWhereCallLands` in `internal/server/busy_test.go` |
| A target refused before its attempt is not counted as a move when the call is served by a full target ahead of it | `TestRefusedTargetCountsNoFallback` in `internal/server/busy_test.go` |
| A queued attempt that fails waits for the targets left, and the last one's failure is the answer | `TestQueuedAttemptFails` in `internal/server/busy_test.go` |
| A raised cap serves queued calls first, and a lowered one hands no slot on while exceeded | `TestCapChangeWithCallsQueued` in `internal/router/slots_test.go` |
| A queue timeout or a caller who leaves leaves no waiter behind | `TestWaitTimeout`, `TestWaitCallerGone` in `internal/router/slots_test.go` |
| An upstream failure outranks a full target | `TestUpstreamErrorBeatsBusy` in `internal/server/busy_test.go` |
| The slot is given back on every exit | `TestSlotReleasedOnEveryExit` in `internal/server/busy_test.go` |
| Slots survive a reload | `TestSlotsAcrossReload` in `internal/router/slots_test.go` |

## Many replicas

With `store.postgres`, replicas share keys, config, usage and limit counters. Each checks `config_version` every 2 seconds, so a change made on one reaches the others within that time; the replica that took an admin write reloads before it answers. Config writes take a row lock on `config_version` first, so two writes at the same moment run one after the other and each validates against the other's change. A budget holds across replicas: two replicas cannot both spend its last part. Migrations run once when replicas start together.

A target's `max_concurrency` holds across the replicas too when the limit counters are in Postgres (`limits.store: sql`, the default there). Each slot is a row of `limit_slots`, taken in a transaction under a lock on the target, so the replicas together never run more attempts on it than the cap. A target with a cap makes the counters even when no budget or profile is set. A call queued for a full target asks Postgres again every 250 ms, and at once when a slot of that target is given back on its own replica, so a slot freed on another replica reaches it within 250 ms. Queued calls on different replicas are not served in order, and a new call may take a slot ahead of a queued one. With the counters in each process, as with SQLite, each replica counts its own slots in order. A reload that adds the first cap makes the counters, and calls planned before it take their slots there too. A call whose deadline passes while it asks for a slot gets 429 `upstream_busy`, as a wait past the deadline does, not a store outage. The cap is exceeded while replicas of a version that counts caps on each replica run beside newer ones, as in a rolling upgrade: a server can then see the shared cap plus one full cap for each older replica, until every replica runs a version that shares it.

**The store lost while slots are held.** A slot is a lease of 30 seconds that its replica renews every 10 seconds and deletes when the attempt ends. A replica that dies leaves its slots behind until they lapse, so for up to 30 seconds the others count them and may turn away calls the cap would let in. A slot given back while Postgres cannot be reached is no longer renewed and lapses within its lease. A call that starts while Postgres cannot be reached follows `limits.on_store_error`. With `local`, each replica counts the target's slots in memory with its share of the cap, the cap divided by the replicas seen in the last 30 seconds and at least 1. Those local slots are not in Postgres, so for as long as they run after it answers again, the target can get more attempts than its cap. With `deny`, the call moves on past each capped target to one with no cap, which needs no slot, as a call that no limit applies to is served under `deny`. When no such target is left, whether the call was taking a slot or queued for one, it gets 503 `overloaded` with `Retry-After: 1` and `transponder_limited_total{reason="overloaded"}` counts it, unless a target failed upstream on the way, in which case that failure is the answer.

A budget or token allowance added while running counts spend from the counters as they were filled at start, plus what callers spent since under a limit. Spend by a subject that had no limit at all is not counted until one applies, so a new budget can start lower than the subject's real spend this period. This is a known limit: counting every subject on every call would add several writes to each call on Postgres.

| Behaviour | Test |
|---|---|
| Two replicas share keys and usage | `TestServeTwoReplicasOnPostgres` in `cmd/transponder/main_test.go` |
| A budget holds across replicas | `TestServeTwoReplicasShareABudget` in `cmd/transponder/main_test.go`, `internal/store/postgres/counters_test.go` |
| A target cap holds across replicas, and a cap alone makes the shared counters | `TestServeTwoReplicasShareATargetCap`, `TestLoadLiveSharesTargetSlots` in `cmd/transponder/main_test.go` |
| Shared slots: the target key and cap asked, store errors, polling and waking on a local release | `TestSharedSlots` in `internal/router/slots_test.go` |
| A slot store failure under `deny` is served by a target with no cap, and is otherwise 503 `overloaded` with no provider called | `TestSlotStoreDown` in `internal/server/busy_test.go` |
| A call queued on the shared store survives a sweep of a full table, and a call planned before the store was made counts in it | `TestSharedSlots` in `internal/router/slots_test.go` |
| A call whose deadline passes while it takes a shared slot is busy, not a store outage | `TestSlotTakeOutlivesRequest` in `internal/server/busy_test.go` |
| A change reaches every replica | `TestReloadReachesEveryReplica` in `cmd/transponder/main_test.go`, `TestServeAdminWriteReachesOtherReplica` in `cmd/transponder/admin_test.go` |
| Concurrent config writes are serialised | `UpdateConfigSerialised` in `internal/store/storetest/storetest.go`, run by `TestStore` on SQLite and Postgres |
| Counters filled once from usage | `TestBuildLimiterSeedsFromUsage`, `TestBuildLimiterSharedSeedsOnce` in `cmd/transponder/main_test.go` |

## Identity provider down

With OIDC on, the issuer's keys are cached for an hour and read again for an unknown `kid` at most once every 10 seconds. A token without `kid` that no cached key verifies is treated the same way. While the provider cannot be reached, the cached keys stay in use. With no keys fetched yet, token callers get 503 `auth_unavailable` with `Retry-After`, and `/readyz` reports `oidc`. API keys keep working throughout.

| Behaviour | Test |
|---|---|
| Provider down, with and without cached keys | `TestOIDCProviderDown`, `TestOIDCProviderUnreachable` in `internal/auth/oidc_test.go`, `TestIdentityProviderDown` in `internal/server/oidc_test.go` |
| Refresh for an unknown key is bounded | `TestOIDCUnknownKeyRefreshIsBounded`, `TestOIDCConcurrentCallersShareOneFetch` in `internal/auth/oidc_test.go` |
| Key rotation, with and without `kid` | `TestOIDCRotatedKey`, `TestOIDCRotatedKeyWithoutKid` in `internal/auth/oidc_test.go` |

## Secrets key changed

Provider keys stored through the admin API are sealed under `secrets_key`. A replica whose key opens none of them exits at start with an error naming the provider and saying how to recover. A running replica keeps the config it has and reports the failed reload. To change the key, set the new `secrets_key` and the old one as `previous_secrets_key` on every replica, run `transponder secrets rotate` once, then remove `previous_secrets_key`. See "Provider keys at rest" in the README.

| Behaviour | Test |
|---|---|
| A previous key opens, a wrong key is `ErrWrongKey` | `TestPreviousKey` in `internal/secrets/secrets_test.go` |
| Sealing every stored key again in one write | `TestResealAfterSecretsKeyChange` in `internal/admin/items_test.go` |
| The `secrets rotate` command | `TestSecretsRotate` in `cmd/transponder/secrets_test.go` |
| A key that does not open blocks writes rather than corrupting them | `TestStoredKeyNeedsTheSameSecretsKey` in `internal/admin/items_test.go` |
