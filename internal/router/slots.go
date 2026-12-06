package router

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// beforeTakeLock, when set by a test, runs in Take between reading the cap and taking the
// lock, where a reload can land.
var beforeTakeLock func()

// ErrBusy means every target a call has left is at its concurrency cap and none freed a slot
// in time.
var ErrBusy = errors.New("router: every target left is at its concurrency cap")

// waiter is a call queued for a slot on any of several targets. got receives the index of
// the target whose slot it was handed; served is set, under the table's lock, once it has one
// or has left, so it is handed at most one slot.
type waiter struct {
	got    chan int
	served bool
	keys   []targetKey
}

// Take takes a slot on t for one attempt. ok is false when t is at its cap. A target with no
// cap always has a slot. release gives the slot back and may be called more than once.
func (r *Router) Take(_ context.Context, t Resolved) (release func(), ok bool, err error) {
	if r.capOf(t) <= 0 {
		return func() {}, true, nil
	}
	if beforeTakeLock != nil {
		beforeTakeLock()
	}
	_, _, now := r.settings()
	tab := r.health
	key := healthKey(t)
	tab.mu.Lock()
	defer tab.mu.Unlock()
	// Read again under the lock: a reload publishes its router before it locks to apply the
	// new caps, so a cap read here is never older than the one in force.
	n := r.capOf(t)
	if n <= 0 {
		return func() {}, true, nil
	}
	h := tab.entry(key, now)
	tab.setCap(key, h, n)
	// A queued call is served before a new one, so a slot freed while calls wait is theirs.
	if h.slots >= n || len(h.waiters) > 0 {
		if h.idle() {
			delete(tab.m, key)
		}
		return nil, false, nil
	}
	h.slots++
	return tab.releaser(key), true, nil
}

// setCap sets the cap of key, which a reload may have changed. Room a raised cap makes goes
// to the calls already queued, first in, first out. The caller holds the lock.
func (tab *healthTable) setCap(key targetKey, h *health, n int) {
	h.cap = n
	for h.slots < h.cap && tab.handOn(key, h) {
		h.slots++
	}
}

// releaser returns the function that gives back one slot on key. The slot goes to the first
// call queued for it, if any, unless a lowered cap leaves more slots taken than it allows,
// and is otherwise freed.
func (tab *healthTable) releaser(key targetKey) func() {
	return sync.OnceFunc(func() {
		tab.mu.Lock()
		defer tab.mu.Unlock()
		h := tab.m[key]
		if h == nil {
			return
		}
		if h.slots <= h.cap && tab.handOn(key, h) {
			return
		}
		h.slots--
		if h.idle() {
			delete(tab.m, key)
		}
	})
}

// handOn gives one slot on key to the first call queued for it, if any, and reports whether
// it did. The slot count is the caller's to change. The caller holds the lock.
func (tab *healthTable) handOn(key targetKey, h *health) bool {
	for len(h.waiters) > 0 {
		w := h.waiters[0]
		h.waiters = h.waiters[1:]
		if w.served {
			continue
		}
		w.served = true
		tab.unqueue(w, key)
		w.got <- slices.Index(w.keys, key)
		return true
	}
	return false
}

// unqueue takes w off the queues of its targets other than except. The caller holds the lock.
func (tab *healthTable) unqueue(w *waiter, except targetKey) {
	for _, k := range w.keys {
		if k == except {
			continue
		}
		h := tab.m[k]
		if h == nil {
			continue
		}
		h.waiters = slices.DeleteFunc(h.waiters, func(o *waiter) bool { return o == w })
		if h.idle() {
			delete(tab.m, k)
		}
	}
}

// Wait queues the call for a slot on any of full, which hold the targets it has left in plan
// order, and returns the first target to free one, with its release. When several targets
// have a slot free at once, the first in plan order wins. Wait returns ErrBusy once timeout
// has passed, and the context's error when it ends first. Calls are served first in, first
// out on this replica.
func (r *Router) Wait(ctx context.Context, full []Resolved, timeout time.Duration) (Resolved, func(), error) {
	_, _, now := r.settings()
	tab := r.health
	w := &waiter{got: make(chan int, 1)}
	tab.mu.Lock()
	for i, t := range full {
		n := r.capOf(t)
		if n <= 0 {
			tab.mu.Unlock()
			return full[i], func() {}, nil
		}
		key := healthKey(t)
		h := tab.entry(key, now)
		tab.setCap(key, h, n)
		if h.slots < n && len(h.waiters) == 0 {
			h.slots++
			tab.mu.Unlock()
			return full[i], tab.releaser(key), nil
		}
		w.keys = append(w.keys, key)
	}
	if timeout <= 0 {
		tab.dropEmpty(w.keys)
		tab.mu.Unlock()
		return Resolved{}, nil, ErrBusy
	}
	for _, k := range w.keys {
		h := tab.m[k]
		h.waiters = append(h.waiters, w)
	}
	tab.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var err error
	select {
	case i := <-w.got:
		return full[i], tab.releaser(w.keys[i]), nil
	case <-timer.C:
		err = ErrBusy
	case <-ctx.Done():
		err = ctx.Err()
	}
	tab.mu.Lock()
	if w.served {
		// A slot was handed over as the wait ended. A caller still here takes it; one that
		// left passes it on.
		tab.mu.Unlock()
		i := <-w.got
		release := tab.releaser(w.keys[i])
		if ctx.Err() == nil {
			return full[i], release, nil
		}
		release()
		return Resolved{}, nil, err
	}
	w.served = true
	tab.unqueue(w, targetKey{})
	tab.mu.Unlock()
	return Resolved{}, nil, err
}

// dropEmpty deletes the entries of keys that hold nothing. The caller holds the lock.
func (tab *healthTable) dropEmpty(keys []targetKey) {
	for _, k := range keys {
		if h := tab.m[k]; h != nil && h.idle() {
			delete(tab.m, k)
		}
	}
}
