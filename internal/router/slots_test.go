package router

import (
	"context"
	"errors"
	"slices"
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

func waiters(r *Router, t Resolved) int {
	r.health.mu.Lock()
	defer r.health.mu.Unlock()
	if h := r.health.m[healthKey(t)]; h != nil {
		return len(h.waiters)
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
