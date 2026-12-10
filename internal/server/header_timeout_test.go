package server_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/provider/gemini"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/server"
)

// noHeaders reads the request and then sends nothing until the gateway gives up.
func noHeaders(_ http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body)
	<-r.Context().Done()
}

// TestAttemptTimeoutCoversResponseHeaders checks that a non-streamed attempt is cut when the
// provider sends no headers within the attempt timeout, and that a body which follows its
// headers in time is not.
func TestAttemptTimeoutCoversResponseHeaders(t *testing.T) {
	hung := noHeaders
	slowBody := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-time.After(100 * time.Millisecond)
		_, _ = io.WriteString(w, okChat)
	}
	tests := []struct {
		name         string
		first        http.HandlerFunc
		wantProvider string
		wantMetric   string
	}{
		{
			name:         "a target that sends no headers hands the call to the next",
			first:        hung,
			wantProvider: "b",
			wantMetric:   `transponder_fallbacks_total{route="fast",from="a",to="b",reason="timeout"} 1`,
		},
		{
			name:         "a body that follows its headers in time is not cut",
			first:        slowBody,
			wantProvider: "a",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := countedUpstream(t, tt.first)
			b := countedUpstream(t, status(http.StatusOK, okChat))
			e := setupMetered(t, route("fast", oaTarget("a", "gpt-5", a), oaTarget("b", "gpt-4o-mini", b)), func(d *server.Deps) {
				d.AttemptTimeout = 500 * time.Millisecond
				d.RequestTimeout = 2 * time.Second
			})
			rec := e.chat(t, `{"model":"fast","messages":[{"role":"user","content":"ping"}]}`)
			if rec.Code != http.StatusOK || rec.Header().Get("X-Transponder-Provider") != tt.wantProvider {
				t.Fatalf("status %d served by %q, want %q: %s", rec.Code, rec.Header().Get("X-Transponder-Provider"), tt.wantProvider, rec.Body)
			}
			got := e.scrape(t)
			if tt.wantMetric != "" {
				wantMetrics(t, got, tt.wantMetric)
			} else if strings.Contains(got, `transponder_fallbacks_total{`) {
				t.Fatalf("a fallback was counted for a body that arrived in time:\n%s", got)
			}
		})
	}
}

func TestLastNonStreamedTargetUsesRequestTimeout(t *testing.T) {
	up := countedUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		<-time.After(600 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, okChat)
	})
	e := setupMetered(t, route("fast", oaTarget("a", "gpt-5", up)), func(d *server.Deps) {
		d.AttemptTimeout = 100 * time.Millisecond
		d.RequestTimeout = 2 * time.Second
	})
	rec := e.chat(t, `{"model":"fast","messages":[{"role":"user","content":"ping"}]}`)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Transponder-Provider") != "a" {
		t.Fatalf("status %d served by %q: %s", rec.Code, rec.Header().Get("X-Transponder-Provider"), rec.Body)
	}
}

// TestNoClockWhenNoOtherTargetCanTakeTheCall checks that a slow target is not cut for targets
// that would refuse the request: the call would only end in their refusal.
func TestNoClockWhenNoOtherTargetCanTakeTheCall(t *testing.T) {
	slow := countedUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		<-time.After(600 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, okChat)
	})
	gm := countedUpstream(t, status(http.StatusOK, okGenerate))
	full := countedUpstream(t, status(http.StatusOK, okGenerate))
	tests := []struct {
		name   string
		routes []router.Route
		hold   bool
	}{
		{name: "a later target would refuse it", routes: route("m", oaTarget("a", "gpt-5", slow), gmTarget(gm))},
		{name: "a full target ahead would refuse it", routes: route("m", oneSlot(gmTarget(full)), oaTarget("a", "gpt-5", slow)), hold: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := router.New(tt.routes)
			if tt.hold {
				defer hold(t, r)()
			}
			e := setupMetered(t, nil, func(d *server.Deps) {
				d.Router = r
				d.AttemptTimeout = 100 * time.Millisecond
				d.RequestTimeout = 2 * time.Second
			})
			rec := e.call(http.MethodPost, "/v1/chat/completions", e.keys["member"], openaiImage)
			if rec.Code != http.StatusOK || rec.Header().Get("X-Transponder-Provider") != "a" || gm.calls.Load()+full.calls.Load() != 0 {
				t.Fatalf("status %d served by %q: %s", rec.Code, rec.Header().Get("X-Transponder-Provider"), rec.Body)
			}
		})
	}
}

// TestAttemptTimeoutCoversEveryEndpoint checks the header clock on each handler that sends a
// non-streamed call: a first target that stays silent hands the call to the second.
func TestAttemptTimeoutCoversEveryEndpoint(t *testing.T) {
	const (
		anthropicOK = `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"model":"claude-sonnet-5-5","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
		embedOK     = `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":1,"total_tokens":1}}`
		geminiEmbed = `{"embeddings":[{"values":[0.5]}]}`
		messagesReq = `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"ping"}]}`
		embedReq    = `{"model":"m","input":"hello"}`
	)
	plain := fixture(t, "plain.json")
	geminiTarget := func(up *counted) router.Target {
		return router.Target{Provider: gemini.New("gem", up.srv.URL, "k", up.srv.Client()), Type: "gemini", Model: "gemini-embedding-001"}
	}
	tests := []struct {
		name    string
		target  func(*counted) router.Target
		healthy http.HandlerFunc
		send    func(*testing.T, *env) result
	}{
		{
			name:    "messages, native",
			target:  func(up *counted) router.Target { return anTarget("claude-sonnet-5-5", up) },
			healthy: status(http.StatusOK, anthropicOK),
			send:    func(t *testing.T, e *env) result { return e.messages(t, nil, messagesReq) },
		},
		{
			name:    "messages, translated",
			target:  func(up *counted) router.Target { return oaTarget("x", "gpt-5", up) },
			healthy: status(http.StatusOK, okChat),
			send:    func(t *testing.T, e *env) result { return e.messages(t, nil, messagesReq) },
		},
		{
			name:    "responses, plain",
			target:  func(up *counted) router.Target { return oaTarget("x", "gpt-5", up) },
			healthy: replay(http.StatusOK, "application/json", plain),
			send:    func(t *testing.T, e *env) result { return e.responses(t, responsesPing) },
		},
		{
			name:    "embeddings, native",
			target:  func(up *counted) router.Target { return oaTarget("x", "text-embedding-3-small", up) },
			healthy: status(http.StatusOK, embedOK),
			send:    func(t *testing.T, e *env) result { return e.embed(t, e.auth(), embedReq) },
		},
		{
			name:    "embeddings, canonical",
			target:  geminiTarget,
			healthy: status(http.StatusOK, geminiEmbed),
			send:    func(t *testing.T, e *env) result { return e.embed(t, e.auth(), embedReq) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := countedUpstream(t, noHeaders)
			b := countedUpstream(t, tt.healthy)
			e := setupWith(t, route("*", tt.target(a), tt.target(b)), 2*time.Second, 500*time.Millisecond)
			res := tt.send(t, e)
			if res.status != http.StatusOK || res.header.Get("X-Transponder-Fallbacks") != "1" || a.calls.Load() != 1 || b.calls.Load() != 1 {
				t.Fatalf("status %d, headers %v, a called %d times, b %d: %s", res.status, res.header, a.calls.Load(), b.calls.Load(), res.body)
			}
		})
	}
}
