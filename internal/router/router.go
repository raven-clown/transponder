// Package router picks the provider that serves a requested model.
package router

import (
	"errors"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/params"
	"github.com/raven-clown/transponder/internal/provider"
)

// ErrNoRoute means no route matches the requested model.
var ErrNoRoute = errors.New("router: no route matches the model")

// Target is one provider a route may use. An empty Model keeps the requested model.
type Target struct {
	Provider provider.Provider
	Type     string
	Free     bool
	Model    string
	// Tier groups targets: a lower tier is tried first, and inside a tier the least busy
	// target goes first. When no target of a route sets it, each is its own tier in the order
	// listed.
	Tier int
	// Weight is how much of a tier's calls a target takes, relative to the others. Zero is 1.
	Weight int
	// MaxConcurrency caps the attempts running on the target. Zero is no cap.
	MaxConcurrency int
	// AttemptTimeout is the provider's own wait for the first event of a stream. Zero leaves
	// it to the gateway's.
	AttemptTimeout time.Duration
}

// Route sends models matching Match, an exact name or a glob, to its targets in order, for the
// callers Access lets in, with Params set on each call's body.
type Route struct {
	Match   string
	Access  Access
	Params  *params.Policy
	Targets []Target
	// QueueTimeout is how long a call waits for a slot when every target it has left is full.
	QueueTimeout time.Duration
	// MaxQueued limits waiting calls per replica. Zero allows any number.
	MaxQueued int
}

// Resolved is the target chosen for one call.
type Resolved struct {
	Route    string
	Provider provider.Provider
	Type     string
	Free     bool
	Model    string
	// ModelFromCaller is true when Model is whatever name the caller sent: the target sets no
	// model and the route matches by wildcard. Metrics use it to keep such names off labels.
	ModelFromCaller bool
	Tier, Weight    int
	MaxConcurrency  int
	AttemptTimeout  time.Duration
	// Failing is set when the plan put the target last for being in cooldown or found down
	// by a health check.
	Failing bool
}

// Plan is the targets to try for one call, in order, who may make the call and the route's
// params, nil when it sets none.
type Plan struct {
	Route   string
	Access  Access
	Params  *params.Policy
	Targets []Resolved
	// QueueTimeout is the route's wait for a slot when every target left is full.
	QueueTimeout time.Duration
	queue        *routeQueue
}

// routeQueue counts the calls waiting on a route on this replica. A reload changes the limit
// in place, so it holds for calls planned before it too. Zero is no limit.
type routeQueue struct{ waiting, limit atomic.Int64 }

// TryQueue reserves a place in the route's queue until Unqueue is called, and reports false
// when max_queued calls wait already. A route without a limit counts its calls too, since a
// reload can set one while they wait.
func (p *Plan) TryQueue() bool {
	for {
		n, limit := p.queue.waiting.Load(), p.queue.limit.Load()
		if limit > 0 && n >= limit {
			return false
		}
		if p.queue.waiting.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// Unqueue gives back the place TryQueue reserved.
func (p *Plan) Unqueue() { p.queue.waiting.Add(-1) }

// Defaults for the cooldown of a target that keeps failing.
const (
	DefaultCooldownFailures = 3
	DefaultCooldown         = 30 * time.Second
)

// maxHealth is how many targets the router tracks before it drops the ones not in cooldown.
const maxHealth = 1024

type health struct {
	fails int
	until time.Time
	// route is the route whose target last failed, for the status page. The key does not
	// hold it, since one provider and model can be a target of several routes.
	route string
	// inflight is the number of attempts running on the target.
	inflight int
	// slots is the number of slots taken under the cap, cap the cap last asked for, and
	// waiters the calls queued for a slot, first come first.
	slots   int
	cap     int
	waiters []*waiter
	// pollers are the calls queued for a slot in the shared store, woken when one held
	// here is given back.
	pollers []*waiter
}

// idle reports whether the entry holds nothing worth keeping once its cooldown is over.
func (h *health) idle() bool {
	return h.inflight <= 0 && h.fails == 0 && h.slots <= 0 && len(h.waiters) == 0 && len(h.pollers) == 0
}

// healthTable is the failure record and the running attempts of targets, which routers built
// by a reload share.
type healthTable struct {
	mu sync.Mutex
	m  map[targetKey]*health
	// newest is the last router to share the table, whose caps are the ones in force.
	newest atomic.Pointer[Router]
	// sweepAt is the size that starts the next sweep, 0 for maxHealth, and sweeps counts them
	// for tests.
	sweepAt, sweeps int
	// queues holds the queue of each route, by its match.
	queues map[string]*routeQueue
}

// shareQueues returns the queue of each route with its limit set. A route that is gone keeps
// its queue while calls wait in it, in case it comes back. The caller holds mu.
func (tab *healthTable) shareQueues(routes []Route) []*routeQueue {
	maps.DeleteFunc(tab.queues, func(match string, q *routeQueue) bool {
		return q.waiting.Load() == 0 && !slices.ContainsFunc(routes, func(rt Route) bool { return rt.Match == match })
	})
	if tab.queues == nil {
		tab.queues = make(map[string]*routeQueue, len(routes))
	}
	out := make([]*routeQueue, len(routes))
	for i, rt := range routes {
		q := tab.queues[rt.Match]
		if q == nil {
			q = &routeQueue{}
			tab.queues[rt.Match] = q
		}
		// Stored routes can repeat a match, and only the first one serves.
		if !slices.ContainsFunc(routes[:i], func(o Route) bool { return o.Match == rt.Match }) {
			q.limit.Store(int64(rt.MaxQueued))
		}
		out[i] = q
	}
	return out
}

// Router holds the routes in priority order and remembers which targets keep failing.
type Router struct {
	routes []Route
	globs  []*regexp.Regexp
	// wild says which routes match by * or ?, worked out once instead of on every call.
	wild []bool
	// pooled says which routes have a tier of more than one target, the only ones whose order
	// depends on load.
	pooled []bool

	// cool is read on every call, so it is swapped whole instead of guarded by a lock.
	cool   atomic.Pointer[cooldownSettings]
	health *healthTable
	// caps holds the cap of each target that names its model, for calls planned on an older
	// router to take their slots under.
	caps map[targetKey]int
	// beforeTakeLock, set only by a test, runs in Take between reading the cap and taking
	// the lock, where a reload can land.
	beforeTakeLock func()
	intn           func(n int) int
	prober         *Prober
	// slotStore, when set, counts the target slots of every replica sharing it.
	slotStore SlotStore
	// newTicker, set only by a test, replaces the clock a call queued on slotStore polls by.
	newTicker func(d time.Duration) (<-chan time.Time, func())
	// queues holds the queue of each route, shared through health.
	queues []*routeQueue
}

type cooldownSettings struct {
	failures int
	cooldown time.Duration
	now      func() time.Time
}

// New returns a router over routes, first match wins. In Match, * stands for any run of
// characters, slashes included, since model names such as hf.co/user/repo have them.
//
// A route whose targets set no tier gets one tier per target in the order listed, and a
// weight of zero becomes 1. Targets are kept sorted by tier, so a plan only sorts inside a tier.
func New(routes []Route) *Router {
	r := &Router{
		routes: make([]Route, len(routes)), globs: make([]*regexp.Regexp, len(routes)),
		wild: make([]bool, len(routes)), pooled: make([]bool, len(routes)),
		health: &healthTable{m: map[targetKey]*health{}}, intn: rand.IntN,
		caps: map[targetKey]int{},
	}
	r.health.newest.Store(r)
	r.cool.Store(&cooldownSettings{failures: DefaultCooldownFailures, cooldown: DefaultCooldown, now: time.Now})
	for i, rt := range routes {
		for _, t := range rt.Targets {
			// Config validation refuses two caps for one provider and model; should a
			// router be built without it, the strictest holds.
			if t.Model != "" {
				key := targetKey{t.Provider.Name(), t.Model}
				if n, ok := r.caps[key]; ok {
					r.caps[key] = stricter(n, t.MaxConcurrency)
				} else {
					r.caps[key] = t.MaxConcurrency
				}
			}
		}
		rt.Targets, r.pooled[i] = tiered(rt.Targets)
		r.routes[i] = rt
		r.wild[i] = strings.ContainsAny(rt.Match, "*?")
		re := regexp.QuoteMeta(rt.Match)
		re = strings.ReplaceAll(re, `\*`, ".*")
		re = strings.ReplaceAll(re, `\?`, ".")
		r.globs[i] = regexp.MustCompile("^" + re + "$")
	}
	r.queues = r.health.shareQueues(r.routes)
	return r
}

// tiered returns a copy of targets with tiers and weights filled in, sorted by tier, and
// whether any tier has more than one target.
func tiered(targets []Target) ([]Target, bool) {
	out := slices.Clone(targets)
	set := slices.ContainsFunc(out, func(t Target) bool { return t.Tier != 0 })
	for i := range out {
		if !set {
			out[i].Tier = i + 1
		}
		if out[i].Weight <= 0 {
			out[i].Weight = 1
		}
	}
	slices.SortStableFunc(out, func(a, b Target) int { return a.Tier - b.Tier })
	pooled := false
	for i := 1; i < len(out); i++ {
		pooled = pooled || out[i].Tier == out[i-1].Tier
	}
	return out, pooled
}

// SetRand replaces the source of the random numbers that break ties inside a tier. intn
// returns a number from 0 to n-1 and must be safe to call from several goroutines. Call it
// before r serves.
func (r *Router) SetRand(intn func(n int) int) { r.intn = intn }

// SetProber makes plans put the targets of providers p finds down last, as targets in
// cooldown are. Call it before r serves.
func (r *Router) SetProber(p *Prober) { r.prober = p }

// SetCooldown changes how many failures in a row put a target last, and for how long.
func (r *Router) SetCooldown(failures int, d time.Duration, now func() time.Time) {
	r.cool.Store(&cooldownSettings{failures: failures, cooldown: d, now: now})
}

// KeepHealth makes r share prev's record of failing targets, so a reload keeps the cooldowns,
// and failures that calls still running on prev report reach r. The calls waiting on a route
// stay counted too. Call it before r serves.
func (r *Router) KeepHealth(prev *Router) {
	if prev == nil {
		r.health = &healthTable{m: map[targetKey]*health{}}
	} else {
		r.health = prev.health
	}
	tab := r.health
	tab.newest.Store(r)
	// Calls queued under an old cap get the room the new one makes now, not when a slot
	// comes back, which a long stream may hold for minutes, and status shows the new cap.
	tab.mu.Lock()
	defer tab.mu.Unlock()
	r.queues = tab.shareQueues(r.routes)
	for key, h := range tab.m {
		// Calls queued on the shared store ask it again under the new cap.
		for _, w := range h.pollers {
			w.wake()
		}
		if len(h.waiters) == 0 && h.slots <= 0 {
			continue
		}
		n, ok := r.capFor(key.provider, key.model)
		switch {
		case !ok:
		case n <= 0:
			h.cap = 0
			for tab.handOn(key, h) {
				h.slots++
			}
		default:
			tab.setCap(key, h, n)
		}
	}
}

// capOf is the cap t takes its slot under: the one of the newest router sharing r's table,
// so a call planned before a reload neither brings back an old cap nor skips a new one.
func (r *Router) capOf(t Resolved) int {
	newest := r.health.newest.Load()
	if newest == nil || newest == r {
		return t.MaxConcurrency
	}
	// A target the newest config no longer has keeps the cap it was planned with, so the
	// calls still running on it stay capped.
	if n, ok := newest.capFor(t.Provider.Name(), t.Model); ok {
		return n
	}
	return t.MaxConcurrency
}

// capFor returns the cap r gives a provider and model, and whether r has that target at all:
// a target naming the model, or else one sending the caller's model on the route plan would
// pick for it.
func (r *Router) capFor(name, model string) (int, bool) {
	if n, ok := r.caps[targetKey{name, model}]; ok {
		return n, true
	}
	for i, g := range r.globs {
		if len(r.routes[i].Targets) == 0 || !g.MatchString(model) {
			continue
		}
		for _, rt := range r.routes[i].Targets {
			if rt.Model == "" && rt.Provider.Name() == name {
				return rt.MaxConcurrency, true
			}
		}
		return 0, false
	}
	return 0, false
}

// stricter returns the stricter of two caps, where 0 is no cap.
func stricter(a, b int) int {
	if a <= 0 || b > 0 && b < a {
		return b
	}
	return a
}

func (r *Router) settings() (failures int, cooldown time.Duration, now time.Time) {
	c := r.cool.Load()
	return c.failures, c.cooldown, c.now()
}

// Plan returns the targets of the first route matching model: by tier, lowest first, and
// inside a tier the least busy for its weight first. Targets in cooldown, and those whose
// provider a health check finds down, come last, so they are only tried once the others have
// failed. It is a look at the order and counts nothing; a call uses Claim.
func (r *Router) Plan(model string) (Plan, error) {
	p, _, err := r.plan(model, false)
	return p, err
}

// Claim plans a call as Plan does and counts it as running on the plan's first target at once,
// under the same lock as the order, so calls planned at the same moment spread out instead of
// all seeing the same counts. end gives the count back; the first attempt on that target takes
// it over instead of calling Begin. It may be called more than once.
func (r *Router) Claim(model string) (Plan, func(), error) {
	return r.plan(model, true)
}

func (r *Router) plan(model string, claim bool) (Plan, func(), error) {
	probed := r.prober != nil && r.prober.anyDown()
	for i, rt := range r.routes {
		if len(rt.Targets) == 0 || !r.globs[i].MatchString(model) {
			continue
		}
		p := Plan{Route: rt.Match, Access: rt.Access, Params: rt.Params, Targets: make([]Resolved, 0, len(rt.Targets)),
			QueueTimeout: rt.QueueTimeout, queue: r.queues[i],
		}
		wildcard, pooled := r.wild[i], r.pooled[i]
		var cooling []Resolved
		var loadBuf [8]int
		loads := loadBuf[:0]
		now := r.cool.Load().now()
		r.health.mu.Lock()
		for _, t := range rt.Targets {
			up := t.Model
			if up == "" {
				up = model
			}
			res := Resolved{
				Route: rt.Match, Provider: t.Provider, Type: t.Type, Free: t.Free, Model: up,
				ModelFromCaller: t.Model == "" && wildcard, Tier: t.Tier, Weight: t.Weight,
				MaxConcurrency: t.MaxConcurrency, AttemptTimeout: t.AttemptTimeout,
			}
			h, ok := r.health.m[healthKey(res)]
			if (ok && now.Before(h.until)) || (probed && !r.prober.Up(res.Provider.Name())) {
				res.Failing = true
				cooling = append(cooling, res)
				continue
			}
			p.Targets = append(p.Targets, res)
			if pooled {
				n := 0
				if ok {
					n = h.inflight
				}
				loads = append(loads, n)
			}
		}
		if pooled {
			r.leastBusy(p.Targets, loads)
		}
		p.Targets = append(p.Targets, cooling...)
		end := func() {}
		if claim {
			key := healthKey(p.Targets[0])
			r.health.entry(key, now).inflight++
			end = r.health.ender(key)
		}
		r.health.mu.Unlock()
		return p, end, nil
	}
	return Plan{}, nil, ErrNoRoute
}

// leastBusy sorts each tier of targets, which come sorted by tier, by (in flight + 1) / weight,
// lowest first, with ties in a random order. loads holds the in-flight count of each target.
func (r *Router) leastBusy(targets []Resolved, loads []int) {
	var keyBuf [8]int
	keys := keyBuf[:0]
	for start := 0; start < len(targets); {
		end := start + 1
		for end < len(targets) && targets[end].Tier == targets[start].Tier {
			end++
		}
		if end-start > 1 {
			keys = keys[:0]
			for range end - start {
				keys = append(keys, r.intn(1<<30))
			}
			sortTier(targets[start:end], loads[start:end], keys)
		}
		start = end
	}
}

// sortTier is an insertion sort, since a tier holds a few targets and this keeps the plan
// free of allocations. The scores are compared as cross products, so no division rounds.
func sortTier(t []Resolved, loads, keys []int) {
	before := func(i, j int) bool {
		a, b := (loads[i]+1)*t[j].Weight, (loads[j]+1)*t[i].Weight
		return a < b || (a == b && keys[i] < keys[j])
	}
	for i := 1; i < len(t); i++ {
		for j := i; j > 0 && before(j, j-1); j-- {
			t[j], t[j-1] = t[j-1], t[j]
			loads[j], loads[j-1] = loads[j-1], loads[j]
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
}

// Resolve returns the first target of the plan for model.
func (r *Router) Resolve(model string) (Resolved, error) {
	p, err := r.Plan(model)
	if err != nil {
		return Resolved{}, err
	}
	return p.Targets[0], nil
}

// targetKey names a target by provider and upstream model, whichever route uses it.
type targetKey struct{ provider, model string }

func healthKey(t Resolved) targetKey { return targetKey{t.Provider.Name(), t.Model} }

// Report tells the router how an attempt on t went. A success clears its failures. After the
// configured number of failures in a row the target cools down; once the cooldown ends, one
// more failure starts it again.
func (r *Router) Report(t Resolved, ok bool) {
	failures, cooldown, now := r.settings()
	tab := r.health
	tab.mu.Lock()
	defer tab.mu.Unlock()
	key := healthKey(t)
	if ok {
		if h := tab.m[key]; h != nil {
			h.fails, h.until = 0, time.Time{}
			if h.idle() {
				delete(tab.m, key)
			}
		}
		return
	}
	h := tab.entry(key, now)
	h.fails++
	h.route = t.Route
	if h.fails >= failures {
		h.until = now.Add(cooldown)
	}
}

// entry returns the entry of key, made if missing. The caller holds the lock.
func (tab *healthTable) entry(key targetKey, now time.Time) *health {
	h := tab.m[key]
	if h != nil {
		return h
	}
	// A target that keeps the caller's model has one entry per model name, so the table is
	// swept before it can grow without end. Targets in cooldown or with attempts running are
	// kept. The next sweep waits until the table has doubled from what this one kept, so a
	// table that is mostly in use is not scanned on every new name. Once the calls that held
	// it up have ended and the table has shrunk to a quarter of that, the bound is maxHealth
	// again.
	if tab.sweepAt > 0 && len(tab.m) <= tab.sweepAt/4 {
		tab.sweepAt = 0
	}
	if len(tab.m) >= max(maxHealth, tab.sweepAt) {
		tab.sweeps++
		for k, e := range tab.m {
			// A failure count with its cooldown over is no reason to keep the entry.
			if !now.Before(e.until) && e.inflight <= 0 && e.slots <= 0 && len(e.waiters) == 0 && len(e.pollers) == 0 {
				delete(tab.m, k)
			}
		}
		tab.sweepAt = 2 * len(tab.m)
	}
	h = &health{}
	tab.m[key] = h
	return h
}

// Begin counts an attempt on t as running until the returned end is called. end may be
// called more than once; only the first call counts. The count is shared with routers that
// KeepHealth passes it on to, so an attempt begun before a reload ends on the new router.
func (r *Router) Begin(t Resolved) (end func()) {
	_, _, now := r.settings()
	tab := r.health
	key := healthKey(t)
	tab.mu.Lock()
	tab.entry(key, now).inflight++
	tab.mu.Unlock()
	return tab.ender(key)
}

// ender returns the function that takes one running attempt off key, once.
func (tab *healthTable) ender(key targetKey) func() {
	return sync.OnceFunc(func() {
		tab.mu.Lock()
		defer tab.mu.Unlock()
		h := tab.m[key]
		if h == nil {
			return
		}
		h.inflight--
		if h.idle() {
			delete(tab.m, key)
		}
	})
}

// Upstream is one provider and model this replica has seen, with the attempts running on it.
type Upstream struct {
	Provider string
	Model    string
	InFlight int
	// MaxConcurrency is the target's cap while it holds slots or calls wait for one, and
	// Queued the calls waiting.
	MaxConcurrency int
	Queued         int
	// Health is what the health checks of the provider found, nil when it is not probed.
	Health *ProbeState
}

// Upstreams returns the targets with attempts running, slots taken, calls queued or a
// failure on record, and every probed provider, sorted by provider and model. A probed
// provider with none of these is listed once with an empty model. It is a copy.
func (r *Router) Upstreams() []Upstream {
	var states map[string]ProbeState
	if r.prober != nil {
		states = r.prober.states()
	}
	tab := r.health
	tab.mu.Lock()
	out := make([]Upstream, 0, len(tab.m)+len(states))
	seen := map[string]bool{}
	for k, h := range tab.m {
		u := Upstream{Provider: k.provider, Model: k.model, InFlight: h.inflight}
		// With no slot held and no call waiting, the cap last asked for may be one a reload
		// has removed.
		if h.slots > 0 || len(h.waiters) > 0 || len(h.pollers) > 0 {
			u.MaxConcurrency, u.Queued = h.cap, len(h.waiters)+len(h.pollers)
		}
		if st, ok := states[k.provider]; ok {
			u.Health = &st
		}
		seen[k.provider] = true
		out = append(out, u)
	}
	tab.mu.Unlock()
	for name, st := range states {
		if !seen[name] {
			out = append(out, Upstream{Provider: name, Health: &st})
		}
	}
	slices.SortFunc(out, func(a, b Upstream) int {
		if c := strings.Compare(a.Provider, b.Provider); c != 0 {
			return c
		}
		return strings.Compare(a.Model, b.Model)
	})
	return out
}

// Cooldown is a target that failed enough times in a row to be tried last until Until. The
// cooldown belongs to the provider and model, so every route with that target is affected;
// Route is the one whose attempt failed last.
type Cooldown struct {
	Route    string
	Provider string
	Model    string
	// Failures is the count in a row since the target last succeeded, which is at least the
	// number that put it in cooldown.
	Failures int
	Until    time.Time
}

// Cooldowns returns the targets in cooldown, sorted by route, provider and model. It is a
// copy, so a caller may keep it, and it leaves out entries whose cooldown has ended.
func (r *Router) Cooldowns() []Cooldown {
	now := r.cool.Load().now()
	tab := r.health
	tab.mu.Lock()
	defer tab.mu.Unlock()
	out := make([]Cooldown, 0, len(tab.m))
	for k, h := range tab.m {
		if !now.Before(h.until) {
			continue
		}
		out = append(out, Cooldown{Route: h.route, Provider: k.provider, Model: k.model, Failures: h.fails, Until: h.until})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Route != out[j].Route {
			return out[i].Route < out[j].Route
		}
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// Models returns the names a caller can ask for: every route match without a wildcard,
// sorted and without duplicates. The models targets send upstream are left out, since a
// caller asking for one of them would not reach that route.
func (r *Router) Models() []string {
	return r.models(func(Access) bool { return true })
}

// ModelsFor returns the names of Models whose route lets id in.
func (r *Router) ModelsFor(id auth.Identity) []string {
	return r.models(func(a Access) bool { return a.Permits(id) })
}

func (r *Router) models(permits func(Access) bool) []string {
	seen := map[string]bool{}
	for i, rt := range r.routes {
		if r.wild[i] {
			continue
		}
		// A call goes to the first route that matches the name, so that route decides who
		// may see the name, as it does for a call.
		for j, first := range r.routes {
			if len(first.Targets) == 0 || !r.globs[j].MatchString(rt.Match) {
				continue
			}
			if permits(first.Access) {
				seen[rt.Match] = true
			}
			break
		}
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}
