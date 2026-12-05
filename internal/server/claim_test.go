package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/limits"
	"github.com/raven-clown/transponder/internal/provider"
	"github.com/raven-clown/transponder/internal/provider/echo"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/schema"
	"github.com/raven-clown/transponder/internal/server"
)

// panicking is a provider whose chat call panics, as a handler does with http.ErrAbortHandler
// to cut a response.
type panicking struct{ provider.Provider }

func (panicking) Chat(context.Context, *schema.ChatRequest) (*schema.ChatResponse, error) {
	panic(http.ErrAbortHandler)
}

// A call counts as running on its first target from the moment it is planned. However it ends,
// before any attempt or in one that panics, the count is given back.
func TestRunningCountGivenBack(t *testing.T) {
	pool := func(first provider.Provider) *router.Router {
		return router.New([]router.Route{{Match: "m", Targets: []router.Target{
			{Provider: first, Type: "echo", Tier: 1, Weight: 2},
			{Provider: echo.New("gpu2"), Type: "echo", Tier: 1},
		}}})
	}
	tests := []struct {
		name   string
		router *router.Router
		limits *limits.Limiter
		body   string
		want   int
	}{
		{name: "answered", router: pool(echo.New("gpu1")), body: ping, want: http.StatusOK},
		{name: "refused by a limit", router: pool(echo.New("gpu1")), body: ping, want: http.StatusBadRequest,
			limits: limits.New(oneProfile(func(p *limits.Profile) { p.MaxInputTokens = 1 }), limits.NewMemoryStore(), time.Now)},
		{name: "attempt panics", router: pool(panicking{echo.New("gpu1")}), body: ping},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupMetered(t, nil, func(d *server.Deps) { d.Router, d.Limiter = tt.router, tt.limits })
			func() {
				// net/http recovers this panic and drops the connection; the recorder does not.
				defer func() {
					if p := recover(); p != nil && p != http.ErrAbortHandler { //nolint:errorlint // the sentinel itself is the panic value
						panic(p)
					}
				}()
				rec := e.call(http.MethodPost, "/v1/chat/completions", e.keys["member"], tt.body)
				if tt.want != 0 && rec.Code != tt.want {
					t.Fatalf("status %d, want %d: %s", rec.Code, tt.want, rec.Body)
				}
			}()
			if got := tt.router.Upstreams(); len(got) != 0 {
				t.Fatalf("calls still counted as running: %+v", got)
			}
		})
	}
}
