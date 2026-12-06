package router

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/provider/echo"
)

// capped returns a router over one route of targets with the given caps, and its plan.
func capped(t *testing.T, caps ...int) (*Router, []Resolved) {
	t.Helper()
	var targets []Target
	for i, c := range caps {
		targets = append(targets, Target{Provider: echo.New("gpu" + string(rune('1'+i))), MaxConcurrency: c})
	}
	r := New([]Route{{Match: "m", Targets: targets, QueueTimeout: time.Minute}})
	p, err := r.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	return r, p.Targets
}

func take(t *testing.T, r *Router, target Resolved) func() {
	t.Helper()
	release, ok, err := r.Take(t.Context(), target)
	if err != nil || !ok {
		t.Fatalf("Take = %v, %v", ok, err)
	}
	return release
}

func TestTakeCap(t *testing.T) {
	r, targets := capped(t, 2)
	gpu := targets[0]
	if gpu.MaxConcurrency != 2 {
		t.Fatalf("resolved cap %d", gpu.MaxConcurrency)
	}
	first := take(t, r, gpu)
	take(t, r, gpu)
	if _, ok, err := r.Take(t.Context(), gpu); ok || err != nil {
		t.Fatalf("a third take = %v, %v", ok, err)
	}
	first()
	first()
	take(t, r, gpu)
	if _, ok, _ := r.Take(t.Context(), gpu); ok {
		t.Fatal("a release called twice freed two slots")
	}
	if got := r.Upstreams(); len(got) != 1 || got[0].MaxConcurrency != 2 {
		t.Fatalf("upstreams %+v", got)
	}

	// A target without a cap always takes a call.
	free, plain := capped(t, 0)
	for range 100 {
		take(t, free, plain[0])
	}
}

func TestWaitFirstFreed(t *testing.T) {
	r, targets := capped(t, 1, 1)
	take(t, r, targets[0])
	second := take(t, r, targets[1])
	got := make(chan Resolved)
	go func() {
		res, _, err := r.Wait(t.Context(), targets, time.Minute)
		if err != nil {
			t.Error(err)
		}
		got <- res
	}()
	waitForWaiters(t, r, targets[1], 1)
	second()
	if res := <-got; res.Provider.Name() != "gpu2" {
		t.Fatalf("Wait returned %s", res.Provider.Name())
	}
}

func TestWaitFIFO(t *testing.T) {
	r, targets := capped(t, 1)
	hold := take(t, r, targets[0])
	order := make(chan int, 2)
	releases := make(chan func(), 2)
	for i := range 2 {
		go func() {
			_, release, err := r.Wait(t.Context(), targets, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			order <- i
			releases <- release
		}()
		waitForWaiters(t, r, targets[0], i+1)
	}
	// A call that arrives now does not jump the queue.
	if _, ok, _ := r.Take(t.Context(), targets[0]); ok {
		t.Fatal("a new call took the slot from the waiters")
	}
	hold()
	if first := <-order; first != 0 {
		t.Fatalf("waiter %d was served first", first)
	}
	(<-releases)()
	if second := <-order; second != 1 {
		t.Fatalf("waiter %d was served second", second)
	}
}

func TestWaitTimeout(t *testing.T) {
	r, targets := capped(t, 1)
	take(t, r, targets[0])
	if _, _, err := r.Wait(t.Context(), targets, 0); !errors.Is(err, ErrBusy) {
		t.Fatalf("Wait with no time = %v", err)
	}
	if _, _, err := r.Wait(t.Context(), targets, 10*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Fatalf("Wait = %v", err)
	}
	if n := waiters(r, targets[0]); n != 0 {
		t.Fatalf("%d waiters left after a timeout", n)
	}
}

func TestWaitCallerGone(t *testing.T) {
	r, targets := capped(t, 1)
	take(t, r, targets[0])
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() {
		_, _, err := r.Wait(ctx, targets, time.Minute)
		done <- err
	}()
	waitForWaiters(t, r, targets[0], 1)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %v", err)
	}
	if n := waiters(r, targets[0]); n != 0 {
		t.Fatalf("%d waiters left after the caller left", n)
	}
}

// A slot taken on one router and given back after a reload frees it on the new one.
func TestSlotsAcrossReload(t *testing.T) {
	old, targets := capped(t, 1)
	release := take(t, old, targets[0])
	next := New(old.routes)
	next.KeepHealth(old)
	p, err := next.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := next.Take(t.Context(), p.Targets[0]); ok {
		t.Fatal("the slot taken before the reload was lost")
	}
	release()
	take(t, next, p.Targets[0])
}

// The cap is shown while the target holds slots or calls wait for one. After that it may be
// one a reload has since removed, so it is not shown.
func TestUpstreamsCapAfterReload(t *testing.T) {
	old, targets := capped(t, 2)
	release := take(t, old, targets[0])
	// A failure keeps the entry once its slot is given back.
	old.Report(targets[0], false)
	if got := old.Upstreams(); len(got) != 1 || got[0].MaxConcurrency != 2 {
		t.Fatalf("upstreams with a slot taken: %+v", got)
	}
	release()
	next := New([]Route{{Match: "m", Targets: []Target{{Provider: echo.New("gpu1")}}}})
	next.KeepHealth(old)
	if got := next.Upstreams(); len(got) != 1 || got[0].MaxConcurrency != 0 || got[0].Queued != 0 {
		t.Fatalf("upstreams after a reload that removed the cap: %+v", got)
	}
}

// A call planned before a reload takes its slot under the cap of the newest config, so calls
// still running on the old router neither restore an old cap nor skip a new one.
func TestOldPlanTakesNewCap(t *testing.T) {
	for _, tt := range []struct {
		name  string
		model string
		// newProvider replaces the target's provider in the new config, when set.
		newProvider   string
		oldCap        int
		newCap        int
		takenByNew    int
		oldTakes      int
		wantLastTaken bool
	}{
		{name: "target gone keeps the old cap", newProvider: "gpu2", oldCap: 1, newCap: 4, oldTakes: 2, wantLastTaken: false},
		{name: "lowered", oldCap: 2, newCap: 1, takenByNew: 1, oldTakes: 1, wantLastTaken: false},
		{name: "lowered on a named model", model: "x", oldCap: 2, newCap: 1, takenByNew: 1, oldTakes: 1, wantLastTaken: false},
		{name: "added", oldCap: 0, newCap: 1, takenByNew: 1, oldTakes: 1, wantLastTaken: false},
		{name: "removed", oldCap: 1, newCap: 0, oldTakes: 3, wantLastTaken: true},
		{name: "raised", oldCap: 1, newCap: 2, takenByNew: 1, oldTakes: 1, wantLastTaken: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			routes := func(provider string, n int) []Route {
				return []Route{{Match: "m", Targets: []Target{{Provider: echo.New(provider), Model: tt.model, MaxConcurrency: n}}}}
			}
			old := New(routes("gpu1", tt.oldCap))
			oldPlan, err := old.Plan("m")
			if err != nil {
				t.Fatal(err)
			}
			newProvider := cmp.Or(tt.newProvider, "gpu1")
			next := New(routes(newProvider, tt.newCap))
			next.KeepHealth(old)
			newPlan, err := next.Plan("m")
			if err != nil {
				t.Fatal(err)
			}
			for range tt.takenByNew {
				defer take(t, next, newPlan.Targets[0])()
			}
			var ok bool
			for range tt.oldTakes {
				var release func()
				release, ok, _ = old.Take(t.Context(), oldPlan.Targets[0])
				if ok {
					defer release()
				}
			}
			if ok != tt.wantLastTaken {
				t.Fatalf("the last Take on the old plan = %v, want %v; upstreams %+v", ok, tt.wantLastTaken, next.Upstreams())
			}
			if !tt.wantLastTaken {
				if _, _, err := old.Wait(t.Context(), oldPlan.Targets, 0); !errors.Is(err, ErrBusy) {
					t.Fatalf("Wait on the old plan = %v, want ErrBusy", err)
				}
				if got := next.Upstreams(); newProvider == "gpu1" && (len(got) != 1 || got[0].MaxConcurrency != tt.newCap) {
					t.Fatalf("upstreams %+v, want the cap %d", got, tt.newCap)
				}
			}
		})
	}
}

// capFor follows plan's choice of route and, should two targets give one provider and model
// different caps (config validation refuses that), keeps the strictest.
func TestCapFor(t *testing.T) {
	gpu := echo.New("gpu1")
	r := New([]Route{
		{Match: "q*"},
		{Match: "named-a", Targets: []Target{{Provider: gpu, Model: "x", MaxConcurrency: 4}}},
		{Match: "named-b", Targets: []Target{{Provider: gpu, Model: "x", MaxConcurrency: 2}}},
		{Match: "named-c", Targets: []Target{{Provider: gpu, Model: "x"}}},
		{Match: "q*", Targets: []Target{{Provider: gpu, MaxConcurrency: 3}}},
	})
	for _, tt := range []struct {
		model string
		want  int
		found bool
	}{
		{"x", 2, true},
		{"qwen", 3, true},
		{"other", 0, false},
	} {
		n, found := r.capFor(gpu.Name(), tt.model)
		if n != tt.want || found != tt.found {
			t.Errorf("capFor(%q) = %d, %v, want %d, %v", tt.model, n, found, tt.want, tt.found)
		}
	}
}

// While slots are held, status shows the cap of the newest config from the reload on, not
// the one the slots were taken under.
func TestUpstreamsCapWhileHeldAcrossReload(t *testing.T) {
	old, targets := capped(t, 2)
	defer take(t, old, targets[0])()
	next := New([]Route{{Match: "m", Targets: []Target{{Provider: echo.New("gpu1"), MaxConcurrency: 1}}}})
	next.KeepHealth(old)
	if got := next.Upstreams(); len(got) != 1 || got[0].MaxConcurrency != 1 {
		t.Fatalf("upstreams after a reload that lowered the cap: %+v", got)
	}
}

// A reload between a call on the old router reading its cap and taking the lock does not let
// that call write the old cap back and take a slot over the new one.
func TestTakeRacingReload(t *testing.T) {
	old, targets := capped(t, 2)
	defer take(t, old, targets[0])()
	old.beforeTakeLock = func() {
		next := New([]Route{{Match: "m", Targets: []Target{{Provider: echo.New("gpu1"), MaxConcurrency: 1}}}})
		next.KeepHealth(old)
	}
	if release, ok, _ := old.Take(t.Context(), targets[0]); ok {
		release()
		t.Fatal("a call planned before the reload took a slot over the new cap of 1")
	}
}

// recap returns targets with every cap set to n, as a reload that changed the cap would plan
// them.
func recap(targets []Resolved, n int) []Resolved {
	out := slices.Clone(targets)
	for i := range out {
		out[i].MaxConcurrency = n
	}
	return out
}

// A reload that raises a cap hands the new room to the calls already queued before any new
// call, and one that lowers it hands no slot on while more are taken than the new cap.
func TestCapChangeWithCallsQueued(t *testing.T) {
	t.Run("raised", func(t *testing.T) {
		r, targets := capped(t, 1)
		take(t, r, targets[0])
		got := make(chan error)
		go func() {
			_, _, err := r.Wait(t.Context(), targets, time.Minute)
			got <- err
		}()
		waitForWaiters(t, r, targets[0], 1)
		raised := recap(targets, 2)
		if _, ok, _ := r.Take(t.Context(), raised[0]); ok {
			t.Fatal("a new call took the room a queued call was waiting for")
		}
		select {
		case err := <-got:
			if err != nil {
				t.Fatalf("Wait = %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the queued call was not handed the slot the raised cap freed")
		}
	})
	t.Run("lowered", func(t *testing.T) {
		r, targets := capped(t, 2)
		first, second := take(t, r, targets[0]), take(t, r, targets[0])
		lowered := recap(targets, 1)
		got := make(chan error, 1)
		go func() {
			_, _, err := r.Wait(t.Context(), lowered, 50*time.Millisecond)
			got <- err
		}()
		waitForWaiters(t, r, targets[0], 1)
		first()
		if err := <-got; !errors.Is(err, ErrBusy) {
			t.Fatalf("a slot was handed on with 1 still taken under a cap of 1: %v", err)
		}
		second()
		take(t, r, lowered[0])
	})
	// A reload serves the calls queued under the old cap as soon as the new one has room,
	// without waiting for a slot to come back.
	for _, tt := range []struct {
		name   string
		newCap int
	}{{"removed by a reload", 0}, {"raised by a reload", 2}} {
		t.Run(tt.name, func(t *testing.T) {
			old, targets := capped(t, 1)
			defer take(t, old, targets[0])()
			got := make(chan error, 1)
			go func() {
				_, release, err := old.Wait(t.Context(), targets, time.Minute)
				if err == nil {
					release()
				}
				got <- err
			}()
			waitForWaiters(t, old, targets[0], 1)
			next := New([]Route{{Match: "m", Targets: []Target{{Provider: echo.New("gpu1"), MaxConcurrency: tt.newCap}}, QueueTimeout: time.Minute}})
			next.KeepHealth(old)
			select {
			case err := <-got:
				if err != nil {
					t.Fatalf("Wait = %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the queued call was not served after the reload")
			}
		})
	}
}

// The slot table stays bounded: a target whose slots are all back and has no waiters leaves
// no entry.
func TestSlotsLeaveNoEntry(t *testing.T) {
	r, targets := capped(t, 3)
	for range 50 {
		take(t, r, targets[0])()
	}
	if n := len(r.health.m); n != 0 {
		t.Fatalf("%d entries left", n)
	}
}

// fakeSlots is a shared slot store with free slots left, as other replicas would leave it.
type fakeSlots struct {
	mu    sync.Mutex
	free  int
	err   error
	asked []slotAsk
	// hold, when set, keeps a release from returning until it is closed, as a slow database
	// would.
	hold chan struct{}
}

type slotAsk struct {
	key   string
	limit int64
}

func (f *fakeSlots) Acquire(_ context.Context, key string, limit int64) (bool, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, slotAsk{key, limit})
	if f.err != nil {
		return false, func() {}, f.err
	}
	// A cap of 0 has no slot to give, as the Postgres count finds.
	if f.free <= 0 || limit <= 0 {
		return false, func() {}, nil
	}
	f.free--
	hold := f.hold
	return true, sync.OnceFunc(func() {
		if hold != nil {
			<-hold
		}
		f.mu.Lock()
		f.free++
		f.mu.Unlock()
	}), nil
}

func (f *fakeSlots) set(free int, err error) {
	f.mu.Lock()
	f.free, f.err = free, err
	f.mu.Unlock()
}

func (f *fakeSlots) asks() []slotAsk {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// shared returns a router whose one target has cap 2 and counts its slots in a fake store,
// and the channel that stands in for its poll ticker.
func shared(t *testing.T, free int) (*Router, Resolved, *fakeSlots, chan time.Time) {
	t.Helper()
	r, targets := capped(t, 2)
	store := &fakeSlots{free: free}
	r.SetSlotStore(store)
	ticks := make(chan time.Time)
	r.newTicker = func(d time.Duration) (<-chan time.Time, func()) {
		if d != 250*time.Millisecond {
			t.Errorf("polls every %s", d)
		}
		return ticks, func() {}
	}
	return r, targets[0], store, ticks
}

func TestSharedSlots(t *testing.T) {
	errDown := errors.New("store down")
	type result struct {
		res Resolved
		err error
	}
	wait := func(r *Router, target Resolved, timeout time.Duration) chan result {
		got := make(chan result, 1)
		go func() {
			res, release, err := r.Wait(t.Context(), []Resolved{target}, timeout)
			if release != nil {
				defer release()
			}
			got <- result{res, err}
		}()
		return got
	}
	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"take asks the store with the target key and the cap", func(t *testing.T) {
			r, gpu, store, _ := shared(t, 1)
			take(t, r, gpu)
			if _, ok, err := r.Take(t.Context(), gpu); ok || err != nil {
				t.Fatalf("a take the store refused = %v, %v", ok, err)
			}
			want := []slotAsk{{"target:4:gpu1/m", 2}, {"target:4:gpu1/m", 2}}
			if got := store.asks(); !slices.Equal(got, want) {
				t.Fatalf("asked %v, want %v", got, want)
			}
		}},
		{"a reload that removes the cap during take frees the call", func(t *testing.T) {
			r, gpu, store, _ := shared(t, 1)
			r.beforeTakeLock = func() {
				next := New([]Route{{Match: "m", Targets: []Target{{Provider: echo.New("gpu1")}}}})
				next.KeepHealth(r)
			}
			release, ok, err := r.Take(t.Context(), gpu)
			if !ok || err != nil {
				t.Fatalf("Take = %v, %v after the cap was removed", ok, err)
			}
			release()
			if n := len(store.asks()); n != 0 {
				t.Fatalf("asked the store %d times for a target with no cap", n)
			}
		}},
		{"a call planned before the reload that brings the store counts in it", func(t *testing.T) {
			// The first config had no cap, so no counters and no store; a reload adds both.
			old, targets := capped(t, 0)
			store := &fakeSlots{free: 1}
			next := New([]Route{{Match: "m", Targets: []Target{{Provider: echo.New("gpu1"), MaxConcurrency: 2}}}})
			next.SetSlotStore(store)
			next.KeepHealth(old)
			take(t, old, targets[0])
			if _, _, err := old.Wait(t.Context(), targets, 0); !errors.Is(err, ErrBusy) {
				t.Fatalf("Wait = %v with the store's one slot taken", err)
			}
			if n := len(store.asks()); n != 2 {
				t.Fatalf("the store was asked %d times, want 2", n)
			}
		}},
		{"a store error goes back to the caller of Take", func(t *testing.T) {
			r, gpu, store, _ := shared(t, 1)
			store.set(1, errDown)
			if _, ok, err := r.Take(t.Context(), gpu); ok || !errors.Is(err, errDown) {
				t.Fatalf("Take = %v, %v", ok, err)
			}
		}},
		{"a caller whose context ended gets its error, not the store's", func(t *testing.T) {
			r, gpu, store, _ := shared(t, 1)
			store.set(1, errDown)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, ok, err := r.Take(ctx, gpu); ok || !errors.Is(err, context.Canceled) {
				t.Fatalf("Take = %v, %v", ok, err)
			}
		}},
		{"a store error goes back to the caller of Wait", func(t *testing.T) {
			r, gpu, store, _ := shared(t, 0)
			store.set(0, errDown)
			if _, _, err := r.Wait(t.Context(), []Resolved{gpu}, time.Minute); !errors.Is(err, errDown) {
				t.Fatalf("Wait = %v", err)
			}
		}},
		{"wait asks again on every tick", func(t *testing.T) {
			r, gpu, store, ticks := shared(t, 0)
			got := wait(r, gpu, time.Minute)
			waitForWaiters(t, r, gpu, 1)
			for n := 2; n <= 3; n++ {
				ticks <- time.Time{}
				waitForAsks(t, store, n)
			}
			store.set(1, nil)
			ticks <- time.Time{}
			if res := <-got; res.err != nil || res.res.Provider.Name() != "gpu1" {
				t.Fatalf("Wait = %+v", res)
			}
			if n := len(store.asks()); n != 4 {
				t.Fatalf("asked %d times, want 4", n)
			}
		}},
		{"a local release wakes the waiter at once", func(t *testing.T) {
			r, gpu, _, _ := shared(t, 1)
			release := take(t, r, gpu)
			got := wait(r, gpu, time.Minute)
			waitForWaiters(t, r, gpu, 1)
			release()
			if res := <-got; res.err != nil {
				t.Fatalf("Wait = %v", res.err)
			}
		}},
		{"giving a slot back does not wait for the store", func(t *testing.T) {
			// The release runs before the handler returns, so a slow store would hold up the
			// end of every answer.
			r, gpu, store, _ := shared(t, 1)
			hold := make(chan struct{})
			store.mu.Lock()
			store.hold = hold
			store.mu.Unlock()
			release := take(t, r, gpu)
			got := wait(r, gpu, time.Minute)
			waitForWaiters(t, r, gpu, 1)
			done := make(chan struct{})
			go func() {
				release()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				close(hold)
				t.Fatal("release waited for the store")
			}
			// The queued call is woken once the store has the slot back.
			close(hold)
			if res := <-got; res.err != nil {
				t.Fatalf("Wait = %v", res.err)
			}
		}},
		{"a queued call survives a sweep of a full table", func(t *testing.T) {
			// The slots are held on other replicas, so the entry holds only the queued call.
			r, gpu, store, ticks := shared(t, 0)
			got := wait(r, gpu, time.Minute)
			waitForWaiters(t, r, gpu, 1)
			for i := range 2 * maxHealth {
				r.Report(Resolved{Provider: gpu.Provider, Model: "made-up-" + strconv.Itoa(i)}, false)
			}
			if r.health.sweeps == 0 || waiters(r, gpu) != 1 {
				t.Errorf("%d sweeps, %d waiters after them", r.health.sweeps, waiters(r, gpu))
			}
			store.set(1, nil)
			ticks <- time.Time{}
			if res := <-got; res.err != nil {
				t.Fatalf("Wait = %v", res.err)
			}
		}},
		{"wait gives up at its timeout", func(t *testing.T) {
			r, gpu, _, _ := shared(t, 0)
			if _, _, err := r.Wait(t.Context(), []Resolved{gpu}, 0); !errors.Is(err, ErrBusy) {
				t.Fatalf("Wait with no time = %v", err)
			}
			if _, _, err := r.Wait(t.Context(), []Resolved{gpu}, 10*time.Millisecond); !errors.Is(err, ErrBusy) {
				t.Fatalf("Wait = %v", err)
			}
			if n := waiters(r, gpu); n != 0 || len(r.health.m) != 0 {
				t.Fatalf("%d waiters and %d entries left", n, len(r.health.m))
			}
		}},
		{"a target with no cap never asks", func(t *testing.T) {
			r, targets := capped(t, 0)
			store := &fakeSlots{}
			r.SetSlotStore(store)
			take(t, r, targets[0])
			if n := len(store.asks()); n != 0 {
				t.Fatalf("asked %d times", n)
			}
		}},
		{"held slots show on the status page", func(t *testing.T) {
			r, gpu, _, _ := shared(t, 1)
			release := take(t, r, gpu)
			if got := r.Upstreams(); len(got) != 1 || got[0].MaxConcurrency != 2 {
				t.Fatalf("upstreams %+v", got)
			}
			release()
			if n := len(r.health.m); n != 0 {
				t.Fatalf("%d entries left", n)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.run)
	}
}

// A caller's model name has no length bound, and a key past what the store's index takes
// would fail as an outage, so a long one is hashed: bounded, and still one key per name.
func TestSlotKey(t *testing.T) {
	gpu := echo.New("gpu1")
	long := strings.Repeat("m", maxKeyModel+1)
	hashed := func(model string) string {
		sum := sha256.Sum256([]byte(model))
		return "target:4:gpu1/sha256:" + hex.EncodeToString(sum[:])
	}
	for _, tt := range []struct {
		name, model, want string
	}{
		{"a short name is kept", "qwen3-32b", "target:4:gpu1/qwen3-32b"},
		{"a name at the bound is kept", long[:maxKeyModel], "target:4:gpu1/" + long[:maxKeyModel]},
		{"a longer name is hashed", long, hashed(long)},
		{"a huge name is hashed", strings.Repeat("x", 1<<20), hashed(strings.Repeat("x", 1<<20))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := slotKey(Resolved{Provider: gpu, Model: tt.model}); got != tt.want {
				t.Fatalf("key %.80q (%d bytes), want %.80q", got, len(got), tt.want)
			}
		})
	}
	if slotKey(Resolved{Provider: gpu, Model: long}) == slotKey(Resolved{Provider: gpu, Model: long + "x"}) {
		t.Fatal("two long names share a key")
	}
	// Provider names may hold a slash too, and model names often do.
	if slotKey(Resolved{Provider: echo.New("a/b"), Model: "c"}) == slotKey(Resolved{Provider: echo.New("a"), Model: "b/c"}) {
		t.Fatal("provider a/b with model c and provider a with model b/c share a key")
	}
	// A short name that looks like a hashed one must not take that long name's slots.
	if fake := strings.TrimPrefix(hashed(long), "target:4:gpu1/"); slotKey(Resolved{Provider: gpu, Model: fake}) == hashed(long) {
		t.Fatal("a model named like a hash shares the long name's key")
	}
}

// waitForAsks waits until the store has been asked n times.
func waitForAsks(t *testing.T, store *fakeSlots, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(store.asks()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("asked %d times, want %d", len(store.asks()), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func waiters(r *Router, t Resolved) int {
	r.health.mu.Lock()
	defer r.health.mu.Unlock()
	if h := r.health.m[healthKey(t)]; h != nil {
		return len(h.waiters) + len(h.pollers)
	}
	return 0
}

// waitForWaiters waits until n calls are queued on t.
func waitForWaiters(t *testing.T, r *Router, target Resolved, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for waiters(r, target) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d waiters, want %d", waiters(r, target), n)
		}
		time.Sleep(time.Millisecond)
	}
}
