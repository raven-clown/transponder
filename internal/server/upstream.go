package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/raven-clown/transponder/internal/dialect/openai"
	"github.com/raven-clown/transponder/internal/provider"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/schema"
	"github.com/raven-clown/transponder/internal/tokens"
)

// nativeTarget returns the target as a Native adapter when it speaks the caller's dialect.
func nativeTarget(c *call, dialect string) (provider.Native, bool) {
	return nativeOf(c.resolved.Provider, dialect)
}

// nativeOf returns p as a provider the body can be passed to unchanged, if it speaks dialect.
func nativeOf(p provider.Provider, dialect string) (provider.Native, bool) {
	if p.Dialect() != dialect {
		return nil, false
	}
	n, ok := p.(provider.Native)
	return n, ok
}

// attemptError says an attempt on one target failed before anything was written to the caller.
type attemptError struct {
	err error
	// same means the target speaks the caller's dialect, so its error body can be passed on.
	same bool
	// input means the target cannot take this request; nothing was sent to it.
	input bool
	// server means the input refusal came from the server, not the adapter, so another server
	// of the same type may still take the request.
	server bool
}

func (e *attemptError) Error() string { return e.err.Error() }
func (e *attemptError) Unwrap() error { return e.err }

// failed reports a provider call that did not answer.
func failed(err error, same bool) error {
	return &attemptError{err: err, same: same, input: errors.Is(err, provider.ErrUnsupported)}
}

// badInput reports a request this target cannot take as it is.
func badInput(err error) error { return &attemptError{err: err, input: true} }

// retryable reports whether another target may succeed where this one failed.
func retryable(err error) bool {
	var pe *provider.Error
	if errors.As(err, &pe) {
		return pe.Retryable
	}
	return !errors.Is(err, errUpstreamTooLarge)
}

// statusOverloaded is Anthropic's status for a provider that is over capacity, which is a
// rate limit in everything but name: waiting is the only answer that helps.
const statusOverloaded = 529

// rateLimitWait reports the instant a failed attempt said the caller could retry, and
// whether it was a rate limit at all. The instant is zero when the provider asked for no wait.
// A 429 that names a spent quota is not a rate limit: OpenAI answers an account with no credit
// left with that status and error.code insufficient_quota, which no wait clears, so it stays a
// failure the caller has to fix rather than one to retry.
func rateLimitWait(err error) (time.Time, bool) {
	var pe *provider.Error
	if errors.As(err, &pe) && (pe.Status == http.StatusTooManyRequests || pe.Status == statusOverloaded) {
		if quotaExhausted(pe.Body) {
			return time.Time{}, false
		}
		return pe.RetryAt, true
	}
	return time.Time{}, false
}

// quotaExhausted reports whether an upstream error body names a spent quota rather than a
// caller coming too fast. OpenAI sets error.code to insufficient_quota for it, and some of its
// errors carry the same word in error.type instead.
func quotaExhausted(body []byte) bool {
	var w struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &w) != nil {
		return false
	}
	return w.Error.Code == "insufficient_quota" || w.Error.Type == "insufficient_quota"
}

// earliestRetry is the earlier of the deadline already recorded and asked. A deadline is an
// instant rather than a duration because the caller is told the wait when the answer is
// written, which can be long after the attempt that set it. A deadline already past is still
// the earliest, so a provider that is ready now is not outwaited by a later one that is not.
func earliestRetry(deadline, asked time.Time) time.Time {
	switch {
	case asked.IsZero():
		return deadline
	case deadline.IsZero() || asked.Before(deadline):
		return asked
	}
	return deadline
}

// timeLeft is how long remains until deadline, or zero when it has passed or was never set.
func timeLeft(now, deadline time.Time) time.Duration {
	if deadline.IsZero() {
		return 0
	}
	if left := deadline.Sub(now); left > 0 {
		return left
	}
	return 0
}

// run tries the plan's targets in order until one answers. attempt returns nil once it has
// written a response, and an error when its target failed before anything reached the caller.
// It stops at the first error another provider would not fix: the caller's own bad request, a
// caller who has left, or a request past its deadline.
func (g *gateway) run(c *call, attempt func() error) {
	ctx := c.r.Context()
	s := runState{rateLimited: true}
	// full holds the targets that were at their concurrency cap, in plan order, and fullAt
	// their places in the plan.
	var full []router.Resolved
	var fullAt []int
	for i, t := range c.plan.Targets {
		if c.refuses != nil {
			// Known before a slot is taken, so a full target that could never take the
			// request is not waited for.
			if err := c.refuses(t); err != nil {
				// No attempt runs, so the call lands nowhere and gives back any claim here.
				if i == 0 {
					c.unclaim()
				}
				g.use(c, t, s.moved)
				g.skip(&s, i, t, g.try(c, i), &attemptError{err: err, input: true})
				continue
			}
		}
		if t.Failing && c.plan.QueueTimeout > 0 && slices.ContainsFunc(full, func(f router.Resolved) bool { return !f.Failing }) {
			// A healthy target is only full, so the call waits for it before it tries one in
			// cooldown or found down, which the queue falls back to once the healthy ones fail.
			// It is put off, not left at its cap, so no busy move is counted from it.
			full, fullAt = append(full, t), append(fullAt, i)
			continue
		}
		release, ok, err := c.router.Take(ctx, t)
		if err != nil {
			if i == 0 {
				c.unclaim()
			}
			if ctx.Err() != nil {
				// The call ran out of time or its caller left while asking for a slot;
				// the store is not down. It ends as a wait past the deadline does.
				s.busy, full = true, nil
				break
			}
			// The shared slot store failed under on_store_error: deny. A target with no
			// cap needs no slot, so the call moves on to look for one.
			s.slotErr = err
			s.left = append(s.left, leave{i, "error"})
			continue
		}
		if !ok {
			if i == 0 {
				// The call was counted on its first target when it was planned; it is not
				// running there.
				c.unclaim()
			}
			full, fullAt = append(full, t), append(fullAt, i)
			s.left = append(s.left, leave{i, "busy"})
			continue
		}
		s.last = i == len(c.plan.Targets)-1 && len(full) == 0
		answered, stop := g.tryOn(c, &s, i, t, slices.Concat(full, c.plan.Targets[i+1:]), attempt, release)
		if answered {
			return
		}
		if stop {
			full = nil
			break
		}
	}
	full, fullAt = g.passOver(c, &s, full, fullAt)
	// Every full target has been checked, so the parsed request is not kept through the wait.
	c.checked = nil
	if len(full) > 0 {
		answered, busy := g.queue(c, &s, full, fullAt, attempt)
		if answered {
			return
		}
		s.busy = busy
	}
	switch {
	case s.slotErr != nil && s.upstream == nil:
		// Ahead of busy: a full target that could take the call later cannot while the
		// store is down.
		g.overloaded(c, s.slotErr)
	case s.upstream != nil:
		// An outage outranks a target that could not take the request or was full, and the
		// answer names the target that had it, not one that was skipped after it.
		g.use(c, s.failedTarget, s.moved)
		if s.rateLimited {
			g.rateLimited(c, timeLeft(g.d.Now(), s.retryBy))
			return
		}
		g.upstreamFailed(c, s.upstream.err, s.upstream.same)
	case s.busy:
		// Ahead of a target that could not take the request: the full one could, later.
		g.busy(c)
	case s.input != nil:
		g.rejected(c, s.input.err)
	}
}

// runState is what the attempts of one call have found so far.
type runState struct {
	upstream, input *attemptError
	failedTarget    router.Resolved
	// rateLimited says every attempt so far was answered with 429 or 529, and retryBy is the
	// earliest deadline any of them gave. The time spent on the other attempts comes off the
	// wait the caller is told about, since a Retry-After is a deadline, not a delay to restart.
	rateLimited bool
	retryBy     time.Time
	// busy says the call waited for a slot and none came.
	busy bool
	// slotErr is the shared slot store's failure, the answer if no other target serves.
	slotErr error
	// last says the attempt running is the call's last, so a failure moves on to nothing.
	last bool
	// left holds the targets the call left since its last attempt, counted as fallbacks only
	// once it lands on another.
	left []leave
	// moved counts the fallbacks counted so far. A queued call can go back to an earlier
	// target, so the plan index of the target it ends on is not the count.
	moved int
	// refused holds the provider types and models that could not take the request, so the
	// call does not wait for a full target of one of them. Only the adapter's refusals count,
	// found before anything is sent, since the same adapter would refuse again; a server's own,
	// such as a 404 from /responses, belongs to that server. The model is part of it because a
	// refusal can be about the model name, as Gemini's is; one about the content is found for
	// a full target of another model by precheck.
	refused []kind
}

// kind is a provider type and model, which an adapter refuses or takes a request for alike.
type kind struct{ typ, model string }

// leave is target at of the plan, left for reason.
type leave struct {
	at     int
	reason string
}

// tryOn runs one attempt on t, target i of the plan, holding a slot on it that release
// gives back, with rest the targets the call could move on to. answered says the caller has
// its answer; stop says no other target should be tried.
func (g *gateway) tryOn(c *call, s *runState, i int, t router.Resolved, rest []router.Resolved, attempt func() error, release func()) (answered, stop bool) {
	ctx := c.r.Context()
	c.fallback = nil
	if !s.last {
		c.fallback = fallsBack(c, s, rest)
	}
	g.use(c, t, s.fallbacksAt(i))
	try := g.try(c, i)
	err := g.attemptOn(c, i, t, attempt, release)
	if err == nil {
		g.landed(c, s, i)
		try.answered()
		// A stream that broke after its first byte cannot fall back, but it still counts
		// against the target, unless it broke because the caller left. One that stalled
		// until the request timeout counts.
		switch {
		case !c.cut:
			c.router.Report(t, true)
		case !callerGone(c):
			c.router.Report(t, false)
		}
		return true, false
	}
	var ae *attemptError
	if !errors.As(err, &ae) {
		ae = &attemptError{err: err}
	}
	// A refused target never took the call, so the moves wait for the target that does.
	if ae.input {
		g.use(c, t, s.moved)
		g.skip(s, i, t, try, ae)
		return false, false
	}
	g.landed(c, s, i)
	try.failed(ae.err)
	s.upstream, s.failedTarget = ae, t
	if at, ok := rateLimitWait(ae.err); ok {
		s.retryBy = earliestRetry(s.retryBy, at)
	} else {
		s.rateLimited = false
	}
	if ctx.Err() != nil || !retryable(ae.err) {
		return false, true
	}
	c.router.Report(t, false)
	if s.last {
		return false, true
	}
	if i < len(c.plan.Targets)-1 {
		g.d.Logger.WarnContext(ctx, "falling back", "route", c.plan.Route, "provider", c.rec.Provider, "model", t.Model, "err", ae.err)
	}
	s.left = append(s.left, leave{i, fallbackReason(ae.err)})
	return false, false
}

// skip records that t, target i of the plan, could not take the request.
func (g *gateway) skip(s *runState, i int, t router.Resolved, tr try, ae *attemptError) {
	s.input = ae
	// rateLimited is left as it is: a target that could not take the request could never
	// answer it, so a rate limit on the ones that could is still the whole story.
	tr.skipped()
	s.left = append(s.left, leave{i, "unsupported"})
	if !ae.server {
		s.refused = append(s.refused, kind{t.Type, t.Model})
	}
}

// queue waits up to the route's queue_timeout for a slot on any of the full targets and runs
// the attempt on the first to free one. An attempt that fails sends the call back to wait for
// the targets it has not tried, in the time left. busy says no slot came in time.
func (g *gateway) queue(c *call, s *runState, full []router.Resolved, fullAt []int, attempt func() error) (answered, busy bool) {
	until := g.d.Now().Add(c.plan.QueueTimeout)
	for {
		full, fullAt = canTake(s, full, fullAt)
		if len(full) == 0 {
			return false, false
		}
		t, release, err := g.waitSlot(c, healthyFirst(full), until)
		if err != nil {
			if !errors.Is(err, router.ErrBusy) && c.r.Context().Err() == nil {
				s.slotErr = err
				return false, false
			}
			return false, true
		}
		k := slices.IndexFunc(full, func(f router.Resolved) bool { return f.Provider == t.Provider && f.Model == t.Model })
		i := fullAt[k]
		full, fullAt = slices.Delete(full, k, k+1), slices.Delete(fullAt, k, k+1)
		s.last = len(full) == 0
		answered, stop := g.tryOn(c, s, i, t, slices.Clone(full), attempt, release)
		if answered || stop {
			return answered, false
		}
	}
}

// waitSlot waits for a slot on one of full until the given time. When the route's queue is at
// max_queued the call takes a slot that is free now, such as on a target put off for failing,
// but does not wait for one.
func (g *gateway) waitSlot(c *call, full []router.Resolved, until time.Time) (router.Resolved, func(), error) {
	ctx, m, route := c.r.Context(), g.d.Metrics, c.plan.Route
	if !c.plan.TryQueue() {
		return c.router.Wait(ctx, full, 0)
	}
	m.Queued(route, 1)
	defer func() {
		c.plan.Unqueue()
		m.Queued(route, -1)
	}()
	began := g.d.Now()
	t, release, err := c.router.Wait(ctx, full, until.Sub(began))
	m.QueueWait(route, waitOutcome(ctx, err), g.d.Now().Sub(began))
	return t, release, err
}

// waitOutcome names how a wait for a slot ended, for the queue wait histogram: a target took
// the call (slot), none did before queue_timeout or the request deadline (busy), the caller
// left (gone), or the slot store failed (error).
func waitOutcome(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return "slot"
	case errors.Is(err, router.ErrBusy) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "busy"
	case ctx.Err() != nil:
		return "gone"
	default:
		return "error"
	}
}

// fallsBack returns a check of whether one of rest could take the call, or nil when none is
// left. The attempt clock runs the check on its own goroutine once it runs out, so it copies
// what it needs now and reads the body into a parse of its own, and a call that answers in
// time never reads the request for targets it did not need.
func fallsBack(c *call, s *runState, rest []router.Resolved) func() bool {
	var maybe []router.Resolved
	for _, t := range rest {
		if slices.Contains(s.refused, kind{t.Type, t.Model}) {
			continue
		}
		if c.refuses != nil && c.refuses(t) != nil {
			continue
		}
		maybe = append(maybe, t)
	}
	if len(maybe) == 0 {
		return nil
	}
	endpoint, body := c.rec.Endpoint, c.body
	return func() bool {
		var cache *parsed
		for _, t := range maybe {
			if refusal(endpoint, body, &cache, t) == nil {
				return true
			}
		}
		return false
	}
}

// passOver leaves out the full targets whose adapter would refuse the request, and records
// them as skipped, so the call does not wait for one; queue then leaves out the full targets of
// their type and model. It runs only once no free target has answered, so a call that one did
// never reads the request for a target it did not wait for.
func (g *gateway) passOver(c *call, s *runState, full []router.Resolved, fullAt []int) ([]router.Resolved, []int) {
	var keep []router.Resolved
	var keepAt []int
	for k, t := range full {
		i := fullAt[k]
		ae := precheck(c, t)
		if ae == nil {
			keep, keepAt = append(keep, t), append(keepAt, i)
			continue
		}
		// It was left as busy, but the reason it cannot serve the call is the request.
		s.left = slices.DeleteFunc(s.left, func(l leave) bool { return l.at == i && l.reason == "busy" })
		g.use(c, t, s.moved)
		g.skip(s, i, t, g.try(c, i), ae)
	}
	return keep, keepAt
}

// canTake leaves out the full targets of a provider type and model that has refused the
// request: the same adapter would refuse it again, so waiting for one would end in a 429 for
// a request no retry can serve.
func canTake(s *runState, full []router.Resolved, fullAt []int) ([]router.Resolved, []int) {
	if len(s.refused) == 0 {
		return full, fullAt
	}
	var keep []router.Resolved
	var keepAt []int
	for k, t := range full {
		if !slices.Contains(s.refused, kind{t.Type, t.Model}) {
			keep, keepAt = append(keep, t), append(keepAt, fullAt[k])
		}
	}
	return keep, keepAt
}

// healthyFirst leaves out the full targets in cooldown or found down while any other is full:
// their attempts fail fast, so they free slots first, and a queued call would be fed to them.
// Once the healthy ones are used up they are waited for, as a plan tries them last.
func healthyFirst(full []router.Resolved) []router.Resolved {
	var keep []router.Resolved
	for _, t := range full {
		if !t.Failing {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		return full
	}
	return keep
}

// attemptOn runs attempt on t, target i of the plan, counted as running for the least-busy
// order and the in-flight gauge, and holding the slot release gives back, until it returns
// or panics; net/http recovers a panic such as http.ErrAbortHandler, and a count or slot left
// behind would make the target look busy for good.
func (g *gateway) attemptOn(c *call, i int, t router.Resolved, attempt func() error, release func()) error {
	defer release()
	end := g.running(c, i, t)
	defer end()
	c.inFlight = true
	err := attempt()
	// Still set if the call's context ended during the attempt, not after it, such as in the
	// queue, where no provider had the request.
	c.inFlight = c.r.Context().Err() != nil
	return err
}

// running counts an attempt on t, target i of the plan, as running until the returned
// function is called. The first target's count was taken when the call was planned, and the
// attempt takes it over.
func (g *gateway) running(c *call, i int, t router.Resolved) func() {
	var end func()
	if i == 0 && c.claimed != nil {
		end, c.claimed = c.claimed, nil
	} else {
		end = c.router.Begin(t)
	}
	m := g.d.Metrics
	if m == nil {
		return end
	}
	prov, model := t.Provider.Name(), m.UpstreamModel(t.Model, t.ModelFromCaller)
	m.UpstreamInflight(prov, model, 1)
	return func() {
		end()
		m.UpstreamInflight(prov, model, -1)
	}
}

// rejected answers a request no target of the route can take.
func (g *gateway) rejected(c *call, err error) {
	var bad *openai.RequestError
	switch {
	case errors.Is(err, provider.ErrUnsupported):
		g.upstreamFailed(c, err, false)
	case errors.As(err, &bad):
		c.fail(c.w, http.StatusBadRequest, "invalid_request_error", bad.Code, bad.Param, bad.Message)
	default:
		c.fail(c.w, http.StatusBadRequest, "invalid_request_error", "", "", err.Error())
	}
}

// upstreamFailed answers a failed provider call and records it. A bad request from an upstream of
// the caller's dialect is passed on as is, since it would fail the same way anywhere.
func (g *gateway) upstreamFailed(c *call, err error, sameDialect bool) {
	ctx := c.r.Context()
	if g.callerLeft(c) {
		return
	}
	g.d.Logger.WarnContext(ctx, "provider call failed", "provider", c.rec.Provider, "err", err)
	var pe *provider.Error
	switch {
	case sameDialect && errors.As(err, &pe) && pe.Status >= 400 && pe.Status < 500 && !pe.Retryable:
		setUsageHeaders(c.w.Header(), zeroUsage, 0)
		c.w.Header().Set("Content-Type", "application/json")
		c.w.WriteHeader(pe.Status)
		_, _ = c.w.Write(pe.Body)
		c.rec.Status = pe.Status
	case errors.As(err, &pe) && pe.Status >= 400 && pe.Status < 500 && !pe.Retryable:
		// A request the provider rejects as wrong fails the same way on a retry, so the caller
		// gets the provider's status and reason in its own dialect rather than a retryable 502.
		c.fail(c.w, pe.Status, "invalid_request_error", "upstream_error", "", "the provider rejected the request: "+upstreamMessage(pe.Body))
		c.rec.Status = pe.Status
	case errors.Is(err, errUpstreamTooLarge):
		c.fail(c.w, http.StatusBadGateway, "api_error", "upstream_too_large", "", "the provider's response is larger than 64 MiB; ask for fewer inputs or base64 encoding")
		c.rec.Status = http.StatusBadGateway
	case errors.Is(err, provider.ErrUnsupported):
		msg := "the provider for this model cannot serve this request"
		// Name the content that could not be carried, so the caller knows what to change.
		var ce *schema.ContentError
		if errors.As(err, &ce) {
			msg += ": " + ce.Reason
		}
		c.fail(c.w, http.StatusBadRequest, "invalid_request_error", "unsupported", "model", msg)
		c.rec.Status = http.StatusBadRequest
	default:
		c.fail(c.w, http.StatusBadGateway, "api_error", "upstream_error", "", "no provider for this model could answer")
		c.rec.Status = http.StatusBadGateway
	}
	g.recordCall(ctx, c)
}

// busy answers a call that found every target it had left at its concurrency cap and waited
// for a slot in vain. It is a 429 so an SDK retries after a moment, as it would for a
// provider's own rate limit.
func (g *gateway) busy(c *call) {
	ctx := c.r.Context()
	if g.callerLeft(c) {
		return
	}
	g.d.Metrics.Limited("upstream_busy")
	g.d.Logger.WarnContext(ctx, "every provider is at its concurrency limit", "route", c.plan.Route)
	c.w.Header().Set("Retry-After", "1")
	c.fail(c.w, http.StatusTooManyRequests, "rate_limit_error", "upstream_busy", "",
		"every provider for this model is at its concurrency limit; retry after 1 second")
	c.rec.Status = http.StatusTooManyRequests
	g.recordCall(ctx, c)
}

// overloaded answers a call whose slot could not be counted because the shared store failed,
// as a limit the store cannot check is answered.
func (g *gateway) overloaded(c *call, err error) {
	ctx := c.r.Context()
	if g.callerLeft(c) {
		return
	}
	g.d.Metrics.Limited("overloaded")
	g.d.Logger.WarnContext(ctx, "the shared concurrency slots cannot be counted", "route", c.plan.Route, "err", err)
	c.w.Header().Set("Retry-After", "1")
	c.fail(c.w, http.StatusServiceUnavailable, "server_error", "overloaded", "",
		"the concurrency limits cannot be checked right now; retry shortly")
	c.rec.Status = http.StatusServiceUnavailable
	g.recordCall(ctx, c)
}

// callerLeft answers and records a call whose caller hung up before its answer, and reports
// whether it did.
func (g *gateway) callerLeft(c *call) bool {
	if !callerGone(c) {
		return false
	}
	ctx := c.r.Context()
	g.d.Logger.InfoContext(ctx, "caller left before the answer", "provider", c.rec.Provider)
	c.w.WriteHeader(statusCallerGone)
	c.rec.Status = statusCallerGone
	g.recordCall(ctx, c)
	return true
}

// rateLimited answers a call whose every attempt was rate limiting, with the shortest wait
// a provider asked for, so an SDK backs off instead of treating the gateway as broken.
func (g *gateway) rateLimited(c *call, wait time.Duration) {
	ctx := c.r.Context()
	if g.callerLeft(c) {
		return
	}
	if wait <= 0 {
		wait = time.Second
	}
	secs := int((wait + time.Second - 1) / time.Second)
	g.d.Logger.WarnContext(ctx, "every provider is rate limiting", "provider", c.rec.Provider, "retry_after", secs)
	c.w.Header().Set("Retry-After", strconv.Itoa(secs))
	c.fail(c.w, http.StatusTooManyRequests, "api_error", "upstream_rate_limited", "",
		"every provider for this model is rate limiting; retry after "+waitText(secs))
	c.rec.Status = http.StatusTooManyRequests
	g.recordCall(ctx, c)
}

// waitText says how long to wait, in whole seconds, in a sentence.
func waitText(secs int) string {
	if secs == 1 {
		return "1 second"
	}
	return strconv.Itoa(secs) + " seconds"
}

// statusCallerGone records a call whose caller closed the connection before the answer ended,
// as nginx does.
const statusCallerGone = 499

// callerGone reports whether the caller hung up. A request that ran out of time ends with
// DeadlineExceeded instead, and counts as the provider's failure.
func callerGone(c *call) bool {
	return errors.Is(c.r.Context().Err(), context.Canceled)
}

// streamBroke handles a stream that stopped before its end, after the caller had its first
// byte. It reports whether to send the caller an error event; a caller who left gets none.
func (g *gateway) streamBroke(ctx context.Context, c *call, err error) bool {
	c.cut = true
	if callerGone(c) {
		g.d.Logger.InfoContext(ctx, "caller left in the middle of the stream", "provider", c.rec.Provider)
		return false
	}
	g.d.Logger.WarnContext(ctx, "upstream stream broke", "provider", c.rec.Provider, "err", err)
	return true
}

// streamStatus is the status recorded for a stream that began.
func streamStatus(c *call) int {
	if c.cut && callerGone(c) {
		return statusCallerGone
	}
	return http.StatusOK
}

var errUpstreamTooLarge = errors.New("the provider's response is larger than the gateway accepts")

func readUpstream(resp *http.Response) ([]byte, error) {
	b, err := provider.ReadBody(io.LimitReader(resp.Body, maxUpstreamBytes+1), resp.ContentLength, maxUpstreamBytes+1)
	if err == nil && int64(len(b)) > maxUpstreamBytes {
		return nil, errUpstreamTooLarge
	}
	return b, err
}

func estimateTokens(s string) int64 {
	return tokens.Estimate(s)
}

// upstreamMessage reads error.message, which OpenAI, Anthropic and Gemini all use, from an
// upstream error body.
func upstreamMessage(body []byte) string {
	var w struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &w) == nil && w.Error.Message != "" {
		return w.Error.Message
	}
	const limit = 200
	if len(body) > limit {
		body = body[:limit]
	}
	return strings.TrimSpace(string(body))
}
