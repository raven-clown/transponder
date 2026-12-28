package server_test

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/limits"
	"github.com/raven-clown/transponder/internal/provider/gemini"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/server"
	"github.com/raven-clown/transponder/internal/store"
)

// oneSlot returns target with a concurrency cap of 1.
func oneSlot(target router.Target) router.Target {
	target.MaxConcurrency = 1
	return target
}

// hold takes the one slot of the first target of route m and returns its release.
func hold(t *testing.T, r *router.Router) func() {
	t.Helper()
	p, err := r.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	release, ok, err := r.Take(t.Context(), p.Targets[0])
	if !ok || err != nil {
		t.Fatalf("Take = %v, %v", ok, err)
	}
	return release
}

func withRouter(r *router.Router) func(*server.Deps) {
	return func(d *server.Deps) { d.Router = r }
}

func TestBusyTargetSkipped(t *testing.T) {
	a := countedUpstream(t, status(200, okChat))
	b := countedUpstream(t, status(200, okChat))
	r := router.New(route("m", oneSlot(oaTarget("a", "", a)), oaTarget("b", "", b)))
	defer hold(t, r)()
	e := setupMetered(t, nil, withRouter(r))
	rec := e.chat(t, ping)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Transponder-Provider") != "b" || rec.Header().Get("X-Transponder-Fallbacks") != "1" {
		t.Fatalf("status %d, headers %v: %s", rec.Code, rec.Header(), rec.Body)
	}
	if a.calls.Load() != 0 {
		t.Fatal("the full target was called")
	}
	wantMetrics(t, e.scrape(t), `transponder_fallbacks_total{route="m",from="a",to="b",reason="busy"} 1`)
	for range 5 {
		e.chat(t, ping)
	}
	if cd := r.Cooldowns(); len(cd) != 0 {
		t.Fatalf("a full target was put in cooldown: %+v", cd)
	}
}

// A call planned on a full target gives back the count it took there as soon as it moves on,
// so while it runs elsewhere the full target does not look busier to the calls planned next.
func TestBusyTargetGivesBackClaim(t *testing.T) {
	opened, finish := make(chan struct{}), make(chan struct{})
	a := countedUpstream(t, status(200, okChat))
	b := countedUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		close(opened)
		<-finish
		status(200, okChat)(w, r)
	})
	ta, tb := oneSlot(oaTarget("a", "", a)), oaTarget("b", "", b)
	ta.Tier, ta.Weight, tb.Tier, tb.Weight = 1, 2, 1, 1
	r := router.New(route("m", ta, tb))
	defer hold(t, r)()
	e := setupMetered(t, nil, withRouter(r))
	done := make(chan int)
	go func() { done <- e.chat(t, ping).Code }()
	<-opened
	for _, u := range r.Upstreams() {
		if u.Provider == "a" && u.InFlight != 0 {
			t.Errorf("the full target still counts %d calls while the call runs on b", u.InFlight)
		}
	}
	close(finish)
	if code := <-done; code != http.StatusOK || a.calls.Load() != 0 {
		t.Fatalf("status %d, calls on a %d", code, a.calls.Load())
	}
}

func TestBusyAnswer(t *testing.T) {
	for _, tt := range []struct {
		name, path, body string
		target           func(*counted) router.Target
	}{
		{"chat", "/v1/chat/completions", ping, func(up *counted) router.Target { return oaTarget("a", "", up) }},
		{"messages", "/v1/messages", strings.Replace(messagesPing, "claude-test", "m", 1), func(up *counted) router.Target { return anTarget("", up) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			up := countedUpstream(t, status(200, okChat))
			r := router.New(route("m", oneSlot(tt.target(up))))
			defer hold(t, r)()
			e := setupMetered(t, nil, withRouter(r))
			rec := e.call(http.MethodPost, tt.path, e.keys["member"], tt.body)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
				t.Fatalf("status %d, Retry-After %q: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
			}
			if code := errorCode(t, result{status: rec.Code, body: rec.Body.Bytes()}); code != "upstream_busy" {
				t.Fatalf("error code %q: %s", code, rec.Body)
			}
			if tt.name == "messages" {
				if typ := anthropicErrorType(t, result{status: rec.Code, body: rec.Body.Bytes()}); typ != "rate_limit_error" {
					t.Fatalf("error type %q", typ)
				}
			}
			if up.calls.Load() != 0 {
				t.Fatal("the full target was called")
			}
			wantMetrics(t, e.scrape(t), `transponder_limited_total{reason="upstream_busy"} 1`)
		})
	}
}

func TestQueueMaxQueued(t *testing.T) {
	routes := route("m", oneSlot(echoTarget()))
	routes[0].QueueTimeout = time.Minute
	routes[0].MaxQueued = 1
	r := router.New(routes)
	e := setupMetered(t, nil, withRouter(r))

	// Fill the queue again after the first waiter has been served.
	for round := 1; round <= 2; round++ {
		release := sync.OnceFunc(hold(t, r))
		defer release()
		done := make(chan int, 1)
		go func() { done <- e.chat(t, ping).Code }()
		waitQueued(t, e)

		overflow := make(chan *httptest.ResponseRecorder, 1)
		go func() { overflow <- e.chat(t, ping) }()
		select {
		case rec := <-overflow:
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
				t.Errorf("status %d, headers %v: %s", rec.Code, rec.Header(), rec.Body)
			}
			if code := errorCode(t, result{status: rec.Code, body: rec.Body.Bytes()}); code != "upstream_busy" {
				t.Errorf("error code %q", code)
			}
		case <-time.After(5 * time.Second):
			release()
			t.Fatal("overflow request waited for a slot")
		}
		wantMetrics(t, e.scrape(t),
			`transponder_queued_requests{route="m"} 1`,
			`transponder_limited_total{reason="upstream_busy"} `+strconv.Itoa(round),
		)
		release()
		if code := <-done; code != http.StatusOK {
			t.Fatalf("queued request returned %d", code)
		}
		wantMetrics(t, e.scrape(t), `transponder_queued_requests{route="m"} 0`)
	}
}

// A queued call whose attempt fails still falls back to a target that is free, even when other
// calls have filled the route's queue in the meantime.
func TestMaxQueuedKeepsFallback(t *testing.T) {
	opened, finish := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	a := countedUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(opened)
			<-finish
		}
		status(http.StatusServiceUnavailable, "down")(w, r)
	})
	b := countedUpstream(t, status(200, okChat))
	routes := route("m", oneSlot(oaTarget("a", "", a)), oaTarget("b", "", b))
	routes[0].QueueTimeout = time.Minute
	routes[0].MaxQueued = 1
	r := router.New(routes)
	r.SetCooldown(1, time.Minute, time.Now)
	p, err := r.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	full := p.Targets[0]
	r.Report(p.Targets[1], false)
	release := hold(t, r)
	e := setupMetered(t, nil, withRouter(r))

	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- e.chat(t, ping) }()
	waitQueued(t, e)
	release()
	<-opened

	// Another route's call is next for a's slot, so the second call stays queued.
	other := make(chan func(), 1)
	go func() {
		_, free, _ := r.Wait(context.Background(), []router.Resolved{full}, time.Minute)
		other <- free
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !slices.ContainsFunc(r.Upstreams(), func(u router.Upstream) bool { return u.Queued > 0 }) {
		if time.Now().After(deadline) {
			t.Fatal("the other route's call never queued")
		}
		time.Sleep(time.Millisecond)
	}
	second := make(chan int, 1)
	go func() { second <- e.chat(t, ping).Code }()
	waitQueued(t, e)
	close(finish)

	rec := <-first
	if rec.Code != http.StatusOK || rec.Header().Get("X-Transponder-Provider") != "b" {
		t.Errorf("status %d from %q: %s", rec.Code, rec.Header().Get("X-Transponder-Provider"), rec.Body)
	}
	if free := <-other; free != nil {
		free()
	}
	if code := <-second; code != http.StatusOK {
		t.Errorf("second call: status %d", code)
	}
}

// askSlots answers each ask for a slot with the next of its functions.
type askSlots struct {
	n    atomic.Int32
	asks []func() bool
}

func (s *askSlots) Acquire(context.Context, string, int64) (bool, func(), error) {
	return s.asks[s.n.Add(1)-1](), func() {}, nil
}

// Without queue_timeout no call waits, so max_queued refuses none.
func TestMaxQueuedWithoutQueueTimeout(t *testing.T) {
	asking, goOn := make(chan struct{}), make(chan struct{})
	busy := func() bool { return false }
	routes := route("m", oneSlot(echoTarget()))
	routes[0].MaxQueued = 1
	r := router.New(routes)
	r.SetSlotStore(&askSlots{asks: []func() bool{
		busy,
		func() bool { close(asking); <-goOn; return true },
		busy,
		func() bool { return true },
	}})
	e := setupMetered(t, nil, withRouter(r))
	first := make(chan int, 1)
	go func() { first <- e.chat(t, ping).Code }()
	<-asking
	second := e.chat(t, ping).Code
	close(goOn)
	if code := <-first; code != http.StatusOK || second != http.StatusOK {
		t.Fatalf("first %d, second %d", code, second)
	}
}

func TestQueuePlaceGivenBackOnPanic(t *testing.T) {
	routes := route("m", oneSlot(echoTarget()))
	routes[0].QueueTimeout = time.Minute
	routes[0].MaxQueued = 1
	r := router.New(routes)
	r.SetSlotStore(&askSlots{asks: []func() bool{
		func() bool { return false },
		func() bool { panic(http.ErrAbortHandler) },
	}})
	e := setupMetered(t, nil, withRouter(r))
	func() {
		defer func() { _ = recover() }()
		e.chat(t, ping)
	}()
	wantMetrics(t, e.scrape(t), `transponder_queued_requests{route="m"} 0`)
	p, err := r.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	if !p.TryQueue() {
		t.Fatal("the place of the call that panicked was not given back")
	}
}

func TestQueueServesFreedSlot(t *testing.T) {
	up := countedUpstream(t, status(200, okChat))
	routes := route("m", oneSlot(oaTarget("a", "", up)))
	routes[0].QueueTimeout = time.Minute
	r := router.New(routes)
	release := hold(t, r)
	e := setupMetered(t, nil, withRouter(r))
	done := make(chan int)
	go func() { done <- e.chat(t, ping).Code }()
	waitQueued(t, e)
	release()
	if code := <-done; code != http.StatusOK || up.calls.Load() != 1 {
		t.Fatalf("status %d, calls %d", code, up.calls.Load())
	}
	wantMetrics(t, e.scrape(t),
		`transponder_queued_requests{route="m"} 0`,
		`transponder_queue_wait_seconds_count{route="m",outcome="slot"} 1`,
	)
}

// A queued call that gets the slot of its first target gave back its planned count while it
// waited, so its attempt counts itself again: the target looks as busy as it is.
func TestQueuedAttemptCounted(t *testing.T) {
	opened, finish := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	up := countedUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(opened)
			<-finish
		}
		status(200, okChat)(w, r)
	})
	routes := route("m", oneSlot(oaTarget("a", "", up)))
	routes[0].QueueTimeout = time.Minute
	r := router.New(routes)
	release := hold(t, r)
	e := setupMetered(t, nil, withRouter(r))
	done := make(chan int)
	go func() { done <- e.chat(t, ping).Code }()
	waitQueued(t, e)
	release()
	<-opened
	if got := r.Upstreams(); len(got) != 1 || got[0].InFlight != 1 {
		t.Errorf("upstreams while the queued call runs: %+v", got)
	}
	close(finish)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
}

// The request's deadline ends a wait longer than it, with the answer a queue timeout gets.
func TestQueueEndsAtRequestTimeout(t *testing.T) {
	up := countedUpstream(t, status(200, okChat))
	routes := route("m", oneSlot(oaTarget("a", "", up)))
	routes[0].QueueTimeout = time.Hour
	r := router.New(routes)
	defer hold(t, r)()
	e := setupMetered(t, nil, func(d *server.Deps) { d.Router, d.RequestTimeout = r, 50*time.Millisecond })
	rec := e.chat(t, ping)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if code := errorCode(t, result{status: rec.Code, body: rec.Body.Bytes()}); code != "upstream_busy" {
		t.Fatalf("error code %q", code)
	}
	wantMetrics(t, e.scrape(t), `transponder_queue_wait_seconds_count{route="m",outcome="busy"} 1`)
}

// A wait that ends at queue_timeout with no slot is still counted in the queue wait histogram,
// so the waits under overload show on the dashboard too.
func TestQueueTimeoutWaitCounted(t *testing.T) {
	up := countedUpstream(t, status(200, okChat))
	routes := route("m", oneSlot(oaTarget("a", "", up)))
	routes[0].QueueTimeout = 20 * time.Millisecond
	r := router.New(routes)
	defer hold(t, r)()
	e := setupMetered(t, nil, withRouter(r))
	rec := e.chat(t, ping)
	if rec.Code != http.StatusTooManyRequests || up.calls.Load() != 0 {
		t.Fatalf("status %d, calls %d: %s", rec.Code, up.calls.Load(), rec.Body)
	}
	wantMetrics(t, e.scrape(t),
		`transponder_queued_requests{route="m"} 0`,
		`transponder_queue_wait_seconds_count{route="m",outcome="busy"} 1`,
	)
}

// A caller who leaves while waiting for a slot is counted as gone, apart from the waits that
// ended in a 429.
func TestQueueCallerLeavesWaitCounted(t *testing.T) {
	up := countedUpstream(t, status(200, okChat))
	routes := route("m", oneSlot(oaTarget("a", "", up)))
	routes[0].QueueTimeout = time.Minute
	r := router.New(routes)
	defer hold(t, r)()
	e := setupMetered(t, nil, withRouter(r))
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(ping))
	req.Header.Set("Authorization", "Bearer "+e.keys[auth.RoleMember])
	done := make(chan struct{})
	go func() {
		e.h.ServeHTTP(httptest.NewRecorder(), req)
		close(done)
	}()
	waitQueued(t, e)
	cancel()
	<-done
	if up.calls.Load() != 0 {
		t.Fatalf("calls %d", up.calls.Load())
	}
	wantMetrics(t, e.scrape(t), `transponder_queue_wait_seconds_count{route="m",outcome="gone"} 1`)
}

// A queued call whose attempt fails waits again for the full targets it has not tried, and
// when none is left it is answered with that failure, with no fallback counted after it.
func TestQueuedAttemptFails(t *testing.T) {
	t.Run("waits for the next target", func(t *testing.T) {
		a := countedUpstream(t, status(503, "down"))
		b := countedUpstream(t, status(200, okChat))
		routes := route("m", oneSlot(oaTarget("a", "", a)), oneSlot(oaTarget("b", "", b)))
		routes[0].QueueTimeout = time.Minute
		r := router.New(routes)
		releaseA := hold(t, r)
		p, _ := r.Plan("m")
		releaseB, _, _ := r.Take(t.Context(), p.Targets[1])
		e := setupMetered(t, nil, withRouter(r))
		done := make(chan int)
		go func() { done <- e.chat(t, ping).Code }()
		waitQueued(t, e)
		releaseA()
		releaseB()
		if code := <-done; code != http.StatusOK || a.calls.Load() != 1 || b.calls.Load() != 1 {
			t.Fatalf("status %d, calls a %d b %d", code, a.calls.Load(), b.calls.Load())
		}
	})
	t.Run("the last one fails", func(t *testing.T) {
		a := countedUpstream(t, status(503, "down"))
		routes := route("m", oneSlot(oaTarget("a", "", a)))
		routes[0].QueueTimeout = time.Minute
		r := router.New(routes)
		releaseA := hold(t, r)
		e := setupMetered(t, nil, withRouter(r))
		done := make(chan int)
		go func() { done <- e.chat(t, ping).Code }()
		waitQueued(t, e)
		releaseA()
		if code := <-done; code != http.StatusBadGateway || a.calls.Load() != 1 {
			t.Fatalf("status %d, calls a %d", code, a.calls.Load())
		}
		if got := e.scrape(t); strings.Contains(got, `reason="server_error"`) {
			t.Fatalf("a fallback was counted after the queued attempt:\n%s", got)
		}
	})
}

// A full target that is failing, in cooldown or found down, frees its slots fastest, since
// its attempts fail. A queued call must not be fed to it while a healthy target is full too,
// but once the healthy ones have failed it waits for it, as a plan tries it last.
func TestQueueSkipsFailingTarget(t *testing.T) {
	for _, tt := range []struct {
		name    string
		statusA int
		statusB int
		callsA  int64
		callsB  int64
	}{
		{name: "the healthy one serves", statusA: 503, statusB: 200, callsA: 0, callsB: 1},
		{name: "the failing one after the healthy one fails", statusA: 200, statusB: 503, callsA: 1, callsB: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := countedUpstream(t, status(tt.statusA, okChat))
			b := countedUpstream(t, status(tt.statusB, okChat))
			routes := route("m", oneSlot(oaTarget("a", "", a)), oneSlot(oaTarget("b", "", b)))
			routes[0].QueueTimeout = time.Minute
			r := router.New(routes)
			r.SetCooldown(1, time.Minute, time.Now)
			p, _ := r.Plan("m")
			r.Report(p.Targets[0], false)
			p, _ = r.Plan("m")
			if p.Targets[0].Provider.Name() != "b" {
				t.Fatalf("a in cooldown was not put last: %s first", p.Targets[0].Provider.Name())
			}
			releaseB, _, _ := r.Take(t.Context(), p.Targets[0])
			releaseA, _, _ := r.Take(t.Context(), p.Targets[1])
			e := setupMetered(t, nil, withRouter(r))
			done := make(chan int)
			go func() { done <- e.chat(t, ping).Code }()
			waitQueued(t, e)
			releaseA()
			releaseB()
			if code := <-done; code != http.StatusOK || a.calls.Load() != tt.callsA || b.calls.Load() != tt.callsB {
				t.Fatalf("status %d, calls a %d b %d", code, a.calls.Load(), b.calls.Load())
			}
		})
	}
}

// A target in cooldown with a free slot does not get the call ahead of a healthy target that
// is only full: the call waits for the healthy one, as a plan tries a failing one last.
func TestFailingTargetWaitsBehindFullHealthyOne(t *testing.T) {
	a := countedUpstream(t, status(503, "down"))
	b := countedUpstream(t, status(200, okChat))
	routes := route("m", oneSlot(oaTarget("a", "", a)), oneSlot(oaTarget("b", "", b)))
	routes[0].QueueTimeout = time.Minute
	r := router.New(routes)
	r.SetCooldown(1, time.Minute, time.Now)
	p, _ := r.Plan("m")
	r.Report(p.Targets[0], false)
	p, _ = r.Plan("m")
	if p.Targets[0].Provider.Name() != "b" {
		t.Fatalf("a in cooldown was not put last: %s first", p.Targets[0].Provider.Name())
	}
	releaseB, _, _ := r.Take(t.Context(), p.Targets[0])
	e := setupMetered(t, nil, withRouter(r))
	done := make(chan int)
	go func() { done <- e.chat(t, ping).Code }()
	waitQueued(t, e)
	releaseB()
	if code := <-done; code != http.StatusOK || a.calls.Load() != 0 || b.calls.Load() != 1 {
		t.Fatalf("status %d, calls a %d b %d", code, a.calls.Load(), b.calls.Load())
	}
}

// A fallback is counted once the call lands on another target, from each target it left on
// the way to the one that took it. A call that waits on two full targets and gets the first
// moved nowhere. The header and the usage record give the same count as the metric.
func TestFallbackCountedWhereCallLands(t *testing.T) {
	for _, tt := range []struct {
		name     string
		statuses []int
		full     []bool
		queue    bool
		// free lists the targets whose slot is given back, in order, once the call is queued.
		free      []int
		code      int
		fallbacks int
		want      []string
		absent    []string
	}{
		{
			name: "two full targets skipped", statuses: []int{200, 200, 200}, full: []bool{true, true, false}, code: 200, fallbacks: 2,
			want: []string{
				`transponder_fallbacks_total{route="m",from="a",to="c",reason="busy"} 1`,
				`transponder_fallbacks_total{route="m",from="b",to="c",reason="busy"} 1`,
			},
			absent: []string{`to="b"`},
		},
		{
			name: "queued and served by the first", statuses: []int{200, 200}, full: []bool{true, true}, queue: true, free: []int{0}, code: 200,
			absent: []string{`transponder_fallbacks_total{`},
		},
		{
			name: "queued and served by the second", statuses: []int{200, 200}, full: []bool{true, true}, queue: true, free: []int{1}, code: 200, fallbacks: 1,
			want: []string{`transponder_fallbacks_total{route="m",from="a",to="b",reason="busy"} 1`},
		},
		{
			name: "queued, failed and served by the other", statuses: []int{503, 200}, full: []bool{true, true}, queue: true, free: []int{0, 1}, code: 200, fallbacks: 1,
			want:   []string{`transponder_fallbacks_total{route="m",from="a",to="b",reason="server_error"} 1`},
			absent: []string{`reason="busy"`},
		},
		{
			name: "failed, queued and served by the earlier", statuses: []int{200, 503}, full: []bool{true, false}, queue: true, free: []int{0}, code: 200, fallbacks: 2,
			want: []string{
				`transponder_fallbacks_total{route="m",from="a",to="b",reason="busy"} 1`,
				`transponder_fallbacks_total{route="m",from="b",to="a",reason="server_error"} 1`,
			},
		},
		{
			name: "failed, queued and failed on the earlier", statuses: []int{503, 503}, full: []bool{true, false}, queue: true, free: []int{0}, code: 502, fallbacks: 2,
			want: []string{
				`transponder_fallbacks_total{route="m",from="a",to="b",reason="busy"} 1`,
				`transponder_fallbacks_total{route="m",from="b",to="a",reason="server_error"} 1`,
			},
		},
		{
			name: "failed with only a full target after it", statuses: []int{503, 200}, full: []bool{false, true}, code: 502,
			absent: []string{`transponder_fallbacks_total{`},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var targets []router.Target
			for k, code := range tt.statuses {
				target := oaTarget(string(rune('a'+k)), "", countedUpstream(t, status(code, okChat)))
				if tt.full[k] {
					target = oneSlot(target)
				}
				targets = append(targets, target)
			}
			routes := route("m", targets...)
			if tt.queue {
				routes[0].QueueTimeout = time.Minute
			}
			r := router.New(routes)
			p, err := r.Plan("m")
			if err != nil {
				t.Fatal(err)
			}
			releases := map[int]func(){}
			for k, full := range tt.full {
				if !full {
					continue
				}
				release, ok, _ := r.Take(t.Context(), p.Targets[k])
				if !ok {
					t.Fatalf("Take %d refused", k)
				}
				releases[k] = release
				defer release()
			}
			e := setupMetered(t, nil, withRouter(r))
			done := make(chan *httptest.ResponseRecorder)
			go func() { done <- e.chat(t, ping) }()
			if tt.queue {
				waitQueued(t, e)
			}
			for _, k := range tt.free {
				releases[k]()
			}
			rec := <-done
			if rec.Code != tt.code {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if h := rec.Header().Get("X-Transponder-Fallbacks"); h != strconv.Itoa(tt.fallbacks) {
				t.Errorf("X-Transponder-Fallbacks = %s, want %d", h, tt.fallbacks)
			}
			recs, err := e.db.RecentUsage(t.Context(), store.DefaultOrg, 1)
			if err != nil || len(recs) != 1 || recs[0].Fallbacks != tt.fallbacks {
				t.Errorf("usage %+v, %v; want fallbacks %d", recs, err, tt.fallbacks)
			}
			got := e.scrape(t)
			wantMetrics(t, got, tt.want...)
			for _, s := range tt.absent {
				if strings.Contains(got, s) {
					t.Errorf("metrics hold %s:\n%s", s, got)
				}
			}
		})
	}
}

// A call does not wait for a full target that could never take its request: one the endpoint
// cannot reach at all, or one of a kind that has already refused it. It is refused at once, as
// it would be with no cap.
func TestQueueSkipsTargetThatCannotTake(t *testing.T) {
	gem := func(name string, up *counted) router.Target {
		return router.Target{Provider: gemini.New(name, up.srv.URL, "k", up.srv.Client()), Type: "gemini", Model: "gemini-2.5-flash"}
	}
	for _, tt := range []struct {
		name, path, body string
		targets          func(up *counted) []router.Target
		// full is the target held at its cap.
		full int
	}{
		{
			name: "responses to a target that does not speak them", path: "/v1/responses", body: `{"model":"m","input":"hi"}`,
			targets: func(up *counted) []router.Target { return []router.Target{oneSlot(anTarget("", up))} },
		},
		{
			name: "an image a target of the same kind refused", path: "/v1/chat/completions", body: openaiImage,
			targets: func(up *counted) []router.Target {
				return []router.Target{gem("gem1", up), oneSlot(gem("gem2", up))}
			},
			full: 1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			up := countedUpstream(t, status(200, okChat))
			routes := route("m", tt.targets(up)...)
			routes[0].QueueTimeout = time.Minute
			r := router.New(routes)
			p, err := r.Plan("m")
			if err != nil {
				t.Fatal(err)
			}
			release, ok, _ := r.Take(t.Context(), p.Targets[tt.full])
			if !ok {
				t.Fatal("Take refused")
			}
			defer release()
			e := setupMetered(t, nil, func(d *server.Deps) { d.Router, d.RequestTimeout = r, 5*time.Second })
			rec := e.call(http.MethodPost, tt.path, e.keys["member"], tt.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if up.calls.Load() != 0 {
				t.Fatalf("the upstream was called %d times", up.calls.Load())
			}
		})
	}
}

// A call that left a full target for one that refused its request moved nowhere, so the busy
// answer counts no fallback.
func TestBusyAfterRefusalCountsNoFallback(t *testing.T) {
	a := countedUpstream(t, status(200, okChat))
	gm := countedUpstream(t, status(200, okGenerate))
	r := router.New(route("m", oneSlot(oaTarget("a", "", a)), gmTarget(gm)))
	defer hold(t, r)()
	e := setupMetered(t, nil, withRouter(r))
	rec := e.call(http.MethodPost, "/v1/chat/completions", e.keys["member"], openaiImage)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("X-Transponder-Fallbacks") != "0" {
		t.Fatalf("status %d, headers %v: %s", rec.Code, rec.Header(), rec.Body)
	}
	if recs, err := e.db.RecentUsage(t.Context(), store.DefaultOrg, 1); err != nil || len(recs) != 1 || recs[0].Fallbacks != 0 {
		t.Fatalf("usage %+v, %v", recs, err)
	}
}

// A server's own refusal belongs to that server, so a full target of the same type is still
// waited for: one server without /v1/responses does not turn the call into a 400.
func TestServerRefusalKeepsSameTypeInQueue(t *testing.T) {
	a := countedUpstream(t, status(404, `{"error":{"message":"not found"}}`))
	b := countedUpstream(t, status(200, `{"id":"r","object":"response","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	routes := route("m", oaTarget("a", "", a), oneSlot(oaTarget("b", "", b)))
	routes[0].QueueTimeout = time.Minute
	r := router.New(routes)
	p, _ := r.Plan("m")
	release, _, _ := r.Take(t.Context(), p.Targets[1])
	defer release()
	e := setupMetered(t, nil, withRouter(r))
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		done <- e.call(http.MethodPost, "/v1/responses", e.keys["member"], `{"model":"m","input":"hi"}`)
	}()
	waitQueued(t, e)
	release()
	if rec := <-done; rec.Code != http.StatusOK || a.calls.Load() != 1 || b.calls.Load() != 1 {
		t.Fatalf("status %d, calls a %d b %d: %s", rec.Code, a.calls.Load(), b.calls.Load(), rec.Body)
	}
}

// A target whose adapter refuses the request inside the attempt never took the call, so the
// moves count into the target after it that did.
func TestAdapterRefusalIsNoLanding(t *testing.T) {
	a := countedUpstream(t, status(200, okChat))
	gm := countedUpstream(t, status(200, okGenerate))
	c := countedUpstream(t, status(200, okChat))
	r := router.New(route("m", oneSlot(oaTarget("a", "", a)), gmTarget(gm), oaTarget("c", "", c)))
	defer hold(t, r)()
	e := setupMetered(t, nil, withRouter(r))
	rec := e.call(http.MethodPost, "/v1/chat/completions", e.keys["member"], openaiImage)
	if rec.Code != http.StatusOK || c.calls.Load() != 1 || gm.calls.Load() != 0 {
		t.Fatalf("status %d, calls c %d, gemini %d: %s", rec.Code, c.calls.Load(), gm.calls.Load(), rec.Body)
	}
	got := e.scrape(t)
	wantMetrics(t, got,
		`transponder_fallbacks_total{route="m",from="a",to="c",reason="busy"} 1`,
		`transponder_fallbacks_total{route="m",from="gem",to="c",reason="unsupported"} 1`,
	)
	if strings.Contains(got, `to="gem"`) {
		t.Fatalf("a move into the refusing target was counted:\n%s", got)
	}
}

// A target refused before its attempt was never run, so the call moved nowhere when it is
// served by the full target ahead of it.
func TestRefusedTargetCountsNoFallback(t *testing.T) {
	oa := countedUpstream(t, status(200, `{"id":"r","object":"response","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	an := countedUpstream(t, status(200, okChat))
	routes := route("m", oneSlot(oaTarget("a", "", oa)), anTarget("", an))
	routes[0].QueueTimeout = time.Minute
	r := router.New(routes)
	release := hold(t, r)
	e := setupMetered(t, nil, withRouter(r))
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		done <- e.call(http.MethodPost, "/v1/responses", e.keys["member"], `{"model":"m","input":"hi"}`)
	}()
	waitQueued(t, e)
	release()
	if rec := <-done; rec.Code != http.StatusOK || oa.calls.Load() != 1 || an.calls.Load() != 0 {
		t.Fatalf("status %d, calls a %d, anthropic %d: %s", rec.Code, oa.calls.Load(), an.calls.Load(), rec.Body)
	}
	if got := e.scrape(t); strings.Contains(got, "transponder_fallbacks_total{") {
		t.Fatalf("a fallback was counted:\n%s", got)
	}
}

// A target that failed upstream outranks one that was full: the caller learns of the outage.
func TestUpstreamErrorBeatsBusy(t *testing.T) {
	a := countedUpstream(t, status(503, "down"))
	b := countedUpstream(t, status(200, okChat))
	r := router.New(route("m", oaTarget("a", "", a), oneSlot(oaTarget("b", "", b))))
	p, _ := r.Plan("m")
	release, _, _ := r.Take(t.Context(), p.Targets[1])
	defer release()
	e := setupMetered(t, nil, withRouter(r))
	rec := e.chat(t, ping)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if code := errorCode(t, result{status: rec.Code, body: rec.Body.Bytes()}); code != "upstream_error" {
		t.Fatalf("error code %q", code)
	}
}

// The slot is given back on every way an attempt ends, so the target takes the next call at
// once; while a stream holds it, another call goes elsewhere.
func TestSlotReleasedOnEveryExit(t *testing.T) {
	type upstreamCase struct {
		name    string
		handler func(opened, release chan struct{}) http.HandlerFunc
		stream  bool
		// leave makes the caller hang up once the stream is open.
		leave bool
	}
	firstChunk := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n")
		w.(http.Flusher).Flush()
	}
	for _, tt := range []upstreamCase{
		{name: "success", handler: func(_, _ chan struct{}) http.HandlerFunc { return status(200, okChat) }},
		{name: "upstream error", handler: func(_, _ chan struct{}) http.HandlerFunc { return status(500, "oops") }},
		{name: "stream cut after first byte", stream: true, handler: func(opened, release chan struct{}) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				firstChunk(w)
				close(opened)
				<-release
			}
		}},
		{name: "caller gone mid-stream", stream: true, leave: true, handler: func(opened, _ chan struct{}) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				firstChunk(w)
				close(opened)
				<-r.Context().Done()
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opened, release := make(chan struct{}), make(chan struct{})
			a := countedUpstream(t, tt.handler(opened, release))
			b := countedUpstream(t, status(200, okChat))
			r := router.New(route("m", oneSlot(oaTarget("a", "", a)), oaTarget("b", "", b)))
			e := setupDeps(t, nil, withRouter(r))
			body := ping
			if tt.stream {
				body = streamPing
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/v1/chat/completions", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+e.key)
			resp, err := e.srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if tt.stream {
				<-opened
				if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
					t.Fatal(err)
				}
				if res := e.post(t, ping); res.header.Get("X-Transponder-Provider") != "b" {
					t.Fatalf("a second call during the stream went to %q", res.header.Get("X-Transponder-Provider"))
				}
				if tt.leave {
					cancel()
				} else {
					close(release)
				}
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			p, _ := r.Plan("m")
			deadline := time.Now().Add(5 * time.Second)
			for {
				free, ok, _ := r.Take(t.Context(), p.Targets[0])
				if ok {
					free()
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the slot was not given back")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

// downSlots is a shared slot store that refuses the first refusals asks and then fails, as
// one that goes down while a call waits.
type downSlots struct{ refusals atomic.Int64 }

func (d *downSlots) Acquire(context.Context, string, int64) (bool, func(), error) {
	if d.refusals.Add(-1) >= 0 {
		return false, func() {}, nil
	}
	return false, func() {}, limits.ErrStore
}

// When the shared slot store fails and on_store_error is deny, the call is refused as
// overloaded, the answer a limit the store cannot check gets, and no provider is called. A
// target with no cap needs no slot, so it still serves the call, as a call no limit applies
// to is served under deny.
func TestSlotStoreDown(t *testing.T) {
	for _, tt := range []struct {
		name     string
		refusals int64
		queue    time.Duration
		// bCap is the cap of the second target, -1 for none in the route.
		bCap   int
		served bool
		// path and body default to a non-streamed chat call.
		path, body string
	}{
		{"on take, with an uncapped target after", 0, 0, 0, true, "", ""},
		{"on take, with only capped targets", 0, 0, 1, false, "", ""},
		{"while queued", 1, time.Minute, -1, false, "", ""},
		// The answer is decided before any attempt, so a stream gets it as JSON, not events.
		{"streamed chat", 0, 0, 1, false, "/v1/chat/completions", chatStreamPing},
		{"streamed chat while queued", 1, time.Minute, -1, false, "/v1/chat/completions", chatStreamPing},
		{"streamed messages", 0, 0, 1, false, "/v1/messages", messagesStreamPing},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := countedUpstream(t, status(200, okChat))
			b := countedUpstream(t, status(200, okChat))
			targets := []router.Target{oneSlot(oaTarget("a", "", a))}
			if tt.bCap >= 0 {
				tb := oaTarget("b", "", b)
				tb.MaxConcurrency = tt.bCap
				targets = append(targets, tb)
			}
			routes := route("m", targets...)
			routes[0].QueueTimeout = tt.queue
			r := router.New(routes)
			store := &downSlots{}
			store.refusals.Store(tt.refusals)
			r.SetSlotStore(store)
			e := setupMetered(t, nil, withRouter(r))
			var rec *httptest.ResponseRecorder
			if tt.path == "" {
				rec = e.chat(t, ping)
			} else {
				rec = e.call(http.MethodPost, tt.path, e.keys[auth.RoleMember], tt.body)
			}
			if tt.served {
				if rec.Code != http.StatusOK || rec.Header().Get("X-Transponder-Provider") != "b" || a.calls.Load() != 0 {
					t.Fatalf("status %d from %q, calls on a %d: %s", rec.Code, rec.Header().Get("X-Transponder-Provider"), a.calls.Load(), rec.Body)
				}
				return
			}
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
				t.Fatalf("status %d, Retry-After %q: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("content type %q: %s", ct, rec.Body)
			}
			// Both dialects carry the code, as the limiter's answer for a store it cannot reach does.
			if code := errorCode(t, result{status: rec.Code, body: rec.Body.Bytes()}); code != "overloaded" {
				t.Fatalf("error code %q: %s", code, rec.Body)
			}
			if a.calls.Load()+b.calls.Load() != 0 {
				t.Fatal("a provider was called")
			}
			wantMetrics(t, e.scrape(t), `transponder_limited_total{reason="overloaded"} 1`)
			if tt.queue > 0 {
				wantMetrics(t, e.scrape(t), `transponder_queue_wait_seconds_count{route="m",outcome="error"} 1`)
			}
		})
	}
}

// slowSlots is a shared slot store still at work when the call's deadline passes; it gives
// back the context's error, as limits.Failover does for a call whose context ended.
type slowSlots struct{}

func (slowSlots) Acquire(ctx context.Context, _ string, _ int64) (bool, func(), error) {
	<-ctx.Done()
	return false, func() {}, ctx.Err()
}

// A call whose own deadline passes while it asks the shared store for a slot ran out of
// time; the store is not down. It gets the answer a wait that outlasts the request gets.
func TestSlotTakeOutlivesRequest(t *testing.T) {
	up := countedUpstream(t, status(200, okChat))
	r := router.New(route("m", oneSlot(oaTarget("a", "", up))))
	r.SetSlotStore(slowSlots{})
	e := setupMetered(t, nil, func(d *server.Deps) { d.Router, d.RequestTimeout = r, 50*time.Millisecond })
	rec := e.chat(t, ping)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if code := errorCode(t, result{status: rec.Code, body: rec.Body.Bytes()}); code != "upstream_busy" {
		t.Fatalf("error code %q", code)
	}
	if got := e.scrape(t); strings.Contains(got, `reason="overloaded"`) {
		t.Fatal("a call that ran out of time was counted as a store outage")
	}
}

const chatStreamPing = `{"model":"m","stream":true,"messages":[{"role":"user","content":"ping"}]}`

// hangSlots refuses the first ask, so the call queues, and then works until the ask's context
// ends, as a store blocked on a lock does.
type hangSlots struct{ asked atomic.Int64 }

func (h *hangSlots) Acquire(ctx context.Context, _ string, _ int64) (bool, func(), error) {
	if h.asked.Add(1) == 1 {
		return false, func() {}, nil
	}
	<-ctx.Done()
	return false, func() {}, ctx.Err()
}

// A queued call whose queue_timeout passes while it asks the shared store waited too long
// for a slot; the store is not down, and the call is not held until its caller leaves.
func TestSlotWaitOutlivesQueue(t *testing.T) {
	up := countedUpstream(t, status(200, okChat))
	routes := route("m", oneSlot(oaTarget("a", "", up)))
	routes[0].QueueTimeout = 50 * time.Millisecond
	r := router.New(routes)
	r.SetSlotStore(&hangSlots{})
	e := setupMetered(t, nil, withRouter(r))
	got := make(chan *httptest.ResponseRecorder, 1)
	go func() { got <- e.chat(t, ping) }()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("the call was still waiting on the store long after its queue_timeout")
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if code := errorCode(t, result{status: rec.Code, body: rec.Body.Bytes()}); code != "upstream_busy" {
		t.Fatalf("error code %q", code)
	}
	if got := e.scrape(t); strings.Contains(got, `reason="overloaded"`) {
		t.Fatal("a call that waited out its queue was counted as a store outage")
	}
}

// waitQueued polls the metrics until one call is queued on route m.
func waitQueued(t *testing.T, e *metered) {
	t.Helper()
	const line = `transponder_queued_requests{route="m"} 1`
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(e.scrape(t), line+"\n") {
		if time.Now().After(deadline) {
			t.Fatalf("%q never showed:\n%s", line, e.scrape(t))
		}
		time.Sleep(time.Millisecond)
	}
}
