package router

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrBusy means every target a call has left is at its concurrency cap and none freed a slot
// in time.
var ErrBusy = errors.New("router: every target left is at its concurrency cap")

// SlotStore counts the slots of a target across every replica that shares it. Acquire takes
// one of limit slots for key; release frees it and may be called more than once.
type SlotStore interface {
	Acquire(ctx context.Context, key string, limit int64) (ok bool, release func(), err error)
}

// pollEvery is how often a call queued on a shared store asks it again, since a slot another
// replica frees sends no word here.
const pollEvery = 250 * time.Millisecond

// SetSlotStore makes r count target slots in s, so the replicas sharing s share each cap.
// Without one, each replica counts its own.
func (r *Router) SetSlotStore(s SlotStore) { r.slotStore = s }

// slots is the store the newest router sharing r's table counts in, so a call planned
// before the reload that first made the store, which takes its cap from that router too,
// counts there as well.
func (r *Router) slots() SlotStore {
	if newest := r.health.newest.Load(); newest != nil {
		return newest.slotStore
	}
	return r.slotStore
}

// maxKeyModel is the longest model name a slot key holds as it is.
const maxKeyModel = 128

// slotKey is t's key in the shared store. A caller's model name has no length bound, and a
// key the store's index cannot hold would fail as an outage, so a long name is hashed. The
// provider's length comes first and a name that looks hashed is hashed too, so two targets
// never share a key.
func slotKey(t Resolved) string {
	model := t.Model
	if len(model) > maxKeyModel || strings.HasPrefix(model, hashPrefix) {
		sum := sha256.Sum256([]byte(model))
		model = hashPrefix + hex.EncodeToString(sum[:])
	}
	name := t.Provider.Name()
	return "target:" + strconv.Itoa(len(name)) + ":" + name + "/" + model
}

const hashPrefix = "sha256:"

// waiter is a call queued for a slot on any of several targets. got receives the index of
// the target whose slot it was handed; served is set, under the table's lock, once it has one
// or has left, so it is handed at most one slot. With a shared store a slot is not handed
// over: poke tells the call to ask the store again.
type waiter struct {
	got    chan int
	served bool
	keys   []targetKey
	poke   chan struct{}
}

// wake pokes w without blocking; one poke pending is enough.
func (w *waiter) wake() {
	select {
	case w.poke <- struct{}{}:
	default:
	}
}

// Take takes a slot on t for one attempt. ok is false when t is at its cap. A target with no
// cap always has a slot. release gives the slot back and may be called more than once. err is
// set only when the shared store fails.
func (r *Router) Take(ctx context.Context, t Resolved) (release func(), ok bool, err error) {
	if r.capOf(t) <= 0 {
		return func() {}, true, nil
	}
	if r.beforeTakeLock != nil {
		r.beforeTakeLock()
	}
	if store := r.slots(); store != nil {
		// Read again, as the local count does under its lock: a reload may have landed
		// since, and a cap it removed asks the store for nothing.
		n := r.capOf(t)
		if n <= 0 {
			return func() {}, true, nil
		}
		ok, release, err := store.Acquire(ctx, slotKey(t), int64(n))
		if err != nil && ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if err != nil || !ok {
			return nil, false, err
		}
		return r.held(t, n, release), true, nil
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
	if store := r.slots(); store != nil {
		return r.waitShared(ctx, store, full, timeout)
	}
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

// waitShared is Wait with the slots in the shared store. It asks the store for each target in
// plan order, then again on every poll and whenever a slot of one is given back here. Calls
// queued on several replicas are not served in order.
func (r *Router) waitShared(ctx context.Context, store SlotStore, full []Resolved, timeout time.Duration) (Resolved, func(), error) {
	var w *waiter
	var tick <-chan time.Time
	// The asks end with the wait too, so a store that hangs cannot keep a call past its
	// queue_timeout.
	ask := ctx
	if timeout > 0 {
		// Queued before the first ask, so a slot given back during it still wakes the call.
		w = r.poll(full)
		defer r.unpoll(w)
		c, stop := r.ticker(pollEvery)
		defer stop()
		var cancel context.CancelFunc
		ask, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		tick = c
	}
	// gaveUp is the wait's answer once ask has ended: the caller's error, or busy.
	gaveUp := func() (Resolved, func(), error) {
		if err := ctx.Err(); err != nil {
			return Resolved{}, nil, err
		}
		return Resolved{}, nil, ErrBusy
	}
	for {
		for i, t := range full {
			n := r.capOf(t)
			if n <= 0 {
				return full[i], func() {}, nil
			}
			ok, release, err := store.Acquire(ask, slotKey(t), int64(n))
			if err != nil {
				if ask.Err() != nil {
					return gaveUp()
				}
				return Resolved{}, nil, err
			}
			if ok {
				return full[i], r.held(t, n, release), nil
			}
		}
		if w == nil {
			return Resolved{}, nil, ErrBusy
		}
		select {
		case <-w.poke:
		case <-tick:
		case <-ask.Done():
			return gaveUp()
		}
	}
}

// ticker returns the poll clock: a real ticker unless a test set newTicker.
func (r *Router) ticker(d time.Duration) (<-chan time.Time, func()) {
	if r.newTicker != nil {
		return r.newTicker(d)
	}
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// held records a slot of t taken in the shared store, for the status page, and returns its
// release, which gives it back to the store and then wakes the calls queued here for t.
func (r *Router) held(t Resolved, n int, release func()) func() {
	_, _, now := r.settings()
	tab, key := r.health, healthKey(t)
	tab.mu.Lock()
	h := tab.entry(key, now)
	h.cap = n
	h.slots++
	tab.mu.Unlock()
	return sync.OnceFunc(func() {
		// Given back before the answer ends, so the caller's next call finds the slot free
		// and none is left in flight when the counters close at shutdown.
		release()
		tab.mu.Lock()
		defer tab.mu.Unlock()
		h := tab.m[key]
		if h == nil {
			return
		}
		h.slots--
		for _, w := range h.pollers {
			w.wake()
		}
		if h.idle() {
			delete(tab.m, key)
		}
	})
}

// poll queues a call for a shared slot on full, so a release here wakes it.
func (r *Router) poll(full []Resolved) *waiter {
	_, _, now := r.settings()
	tab := r.health
	w := &waiter{poke: make(chan struct{}, 1)}
	tab.mu.Lock()
	defer tab.mu.Unlock()
	for _, t := range full {
		key := healthKey(t)
		h := tab.entry(key, now)
		h.cap = max(r.capOf(t), 0)
		h.pollers = append(h.pollers, w)
		w.keys = append(w.keys, key)
	}
	return w
}

// unpoll takes w off the queues poll put it on.
func (r *Router) unpoll(w *waiter) {
	tab := r.health
	tab.mu.Lock()
	defer tab.mu.Unlock()
	for _, k := range w.keys {
		h := tab.m[k]
		if h == nil {
			continue
		}
		h.pollers = slices.DeleteFunc(h.pollers, func(o *waiter) bool { return o == w })
		if h.idle() {
			delete(tab.m, k)
		}
	}
}

// dropEmpty deletes the entries of keys that hold nothing. The caller holds the lock.
func (tab *healthTable) dropEmpty(keys []targetKey) {
	for _, k := range keys {
		if h := tab.m[k]; h != nil && h.idle() {
			delete(tab.m, k)
		}
	}
}
