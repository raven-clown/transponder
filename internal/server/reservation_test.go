package server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/limits"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/server"
)

// A call that ends while it waits for a slot sent nothing to a provider then, so its
// reservation is given back. One that ends while an attempt runs keeps it, since the provider
// may bill the work. The allowance fits one call's reservation of about 4100 tokens, so a kept
// one refuses the next call.
func TestReservationGivenBackWhenCallEndsInQueue(t *testing.T) {
	allowance := func(d *server.Deps) {
		d.Limiter = limits.New(oneProfile(func(p *limits.Profile) { p.TokensPerDay = 5000 }), limits.NewMemoryStore(), time.Now)
	}
	t.Run("caller leaves while queued", func(t *testing.T) {
		up := countedUpstream(t, status(200, okChat))
		routes := route("m", oneSlot(oaTarget("a", "", up)))
		routes[0].QueueTimeout = time.Minute
		r := router.New(routes)
		release := hold(t, r)
		e := setupMetered(t, nil, func(d *server.Deps) { d.Router = r; allowance(d) })
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int)
		go func() {
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(ping))
			req.Header.Set("Authorization", "Bearer "+e.keys[auth.RoleMember])
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			done <- rec.Code
		}()
		waitQueued(t, e)
		cancel()
		if code := <-done; code != 499 || up.calls.Load() != 0 {
			t.Fatalf("status %d, calls %d", code, up.calls.Load())
		}
		release()
		if rec := e.chat(t, ping); rec.Code != http.StatusOK {
			t.Fatalf("the reservation of the call that left is still counted: %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("caller leaving during the attempt keeps it", func(t *testing.T) {
		arrived := make(chan struct{})
		var calls atomic.Int32
		up := countedUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) > 1 {
				status(200, okChat)(w, r)
				return
			}
			// A server sees its caller hang up only once it has read the body.
			_, _ = io.Copy(io.Discard, r.Body)
			close(arrived)
			<-r.Context().Done()
		})
		e := setupMetered(t, nil, func(d *server.Deps) { d.Router = router.New(route("m", oaTarget("a", "", up))); allowance(d) })
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int)
		go func() {
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(ping))
			req.Header.Set("Authorization", "Bearer "+e.keys[auth.RoleMember])
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			done <- rec.Code
		}()
		waitFor(t, arrived, "the attempt")
		cancel()
		if code := <-done; code != 499 {
			t.Fatalf("status %d", code)
		}
		if rec := e.chat(t, ping); rec.Code != http.StatusPaymentRequired {
			t.Fatalf("the reservation of a call the provider may bill was given back: %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("deadline passes in the queue after a failure", func(t *testing.T) {
		a := countedUpstream(t, status(500, "oops"))
		b := countedUpstream(t, status(200, okChat))
		routes := route("m", oaTarget("a", "", a), oneSlot(oaTarget("b", "", b)))
		routes[0].QueueTimeout = time.Minute
		r := router.New(routes)
		p, err := r.Plan("m")
		if err != nil {
			t.Fatal(err)
		}
		releaseB, ok, err := r.Take(t.Context(), p.Targets[1])
		if !ok || err != nil {
			t.Fatalf("Take = %v, %v", ok, err)
		}
		e := setupMetered(t, nil, func(d *server.Deps) { d.Router, d.RequestTimeout = r, 50*time.Millisecond; allowance(d) })
		if rec := e.chat(t, ping); rec.Code != http.StatusBadGateway {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		releaseB()
		if rec := e.chat(t, ping); rec.Code != http.StatusOK {
			t.Fatalf("the reservation of the call that timed out in the queue is still counted: %d %s", rec.Code, rec.Body)
		}
	})
}
