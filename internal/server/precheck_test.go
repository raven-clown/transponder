package server_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/provider/gemini"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/schema"
	"github.com/raven-clown/transponder/internal/server"
)

// A call is not queued for a full target whose adapter would refuse its request, such as an
// image at a URL for Gemini or embeddings for Anthropic: it gets the refusal at once, with no
// other target tried first, and nothing reaches the upstream.
func TestFullTargetThatWouldRefuseIsNotWaitedFor(t *testing.T) {
	streamed := strings.Replace(openaiImage, `{"model":"m",`, `{"model":"m","stream":true,`, 1)
	for _, tt := range []struct {
		name, path, body string
		target           func(up *counted) router.Target
	}{
		{name: "chat image at a URL for Gemini", path: "/v1/chat/completions", body: openaiImage, target: gmTarget},
		{name: "streamed chat image at a URL for Gemini", path: "/v1/chat/completions", body: streamed, target: gmTarget},
		{name: "messages image at a URL for Gemini", path: "/v1/messages", body: anthropicImage, target: gmTarget},
		{
			name: "embeddings for Anthropic", path: "/v1/embeddings", body: `{"model":"m","input":"hi"}`,
			target: func(up *counted) router.Target { return anTarget("", up) },
		},
		{
			name: "messages document the gateway cannot translate for OpenAI", path: "/v1/messages",
			body:   `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"QUJD"}}]}]}`,
			target: func(up *counted) router.Target { return oaTarget("b", "", up) },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			up := countedUpstream(t, status(200, okGenerate))
			routes := route("m", oneSlot(tt.target(up)))
			routes[0].QueueTimeout = time.Hour
			r := router.New(routes)
			defer hold(t, r)()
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

// A call that left a full target for a full one whose adapter would refuse it moved nowhere,
// so the busy answer counts no fallback.
func TestPrecheckRefusalCountsNoFallback(t *testing.T) {
	a := countedUpstream(t, status(200, okChat))
	gm := countedUpstream(t, status(200, okGenerate))
	r := router.New(route("m", oneSlot(oaTarget("a", "", a)), oneSlot(gmTarget(gm))))
	p, err := r.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range p.Targets {
		release, ok, _ := r.Take(t.Context(), target)
		if !ok {
			t.Fatal("Take refused")
		}
		defer release()
	}
	e := setupMetered(t, nil, withRouter(r))
	rec := e.call(http.MethodPost, "/v1/chat/completions", e.keys["member"], openaiImage)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("X-Transponder-Fallbacks") != "0" {
		t.Fatalf("status %d, headers %v: %s", rec.Code, rec.Header(), rec.Body)
	}
}

// countingGemini is the Gemini adapter with a count of the checks run on it.
type countingGemini struct {
	*gemini.Adapter
	checks atomic.Int64
}

func (g *countingGemini) CheckChat(req *schema.ChatRequest) error {
	g.checks.Add(1)
	return g.Adapter.CheckChat(req)
}

// A full target is checked only when the call is about to wait for it, so a call that a later
// free target answers reads no request for it.
func TestFullTargetIsCheckedOnlyBeforeAWait(t *testing.T) {
	gm := countedUpstream(t, status(200, okGenerate))
	oa := countedUpstream(t, status(200, okChat))
	ck := &countingGemini{Adapter: gemini.New("gem", gm.srv.URL, "k", gm.srv.Client())}
	routes := route("m", oneSlot(router.Target{Provider: ck, Type: "gemini", Model: "gemini-2.5-flash"}), oaTarget("b", "", oa))
	routes[0].QueueTimeout = time.Hour
	r := router.New(routes)
	defer hold(t, r)()
	e := setupMetered(t, nil, withRouter(r))
	if code := e.chat(t, ping).Code; code != http.StatusOK || oa.calls.Load() != 1 || ck.checks.Load() != 0 {
		t.Fatalf("status %d, calls b %d, checks on the full target %d", code, oa.calls.Load(), ck.checks.Load())
	}
}

// Gemini's refusal of a model name belongs to that model, so a full Gemini target with another
// model is still waited for.
func TestModelRefusalKeepsOtherModelsInQueue(t *testing.T) {
	bad := countedUpstream(t, status(200, okGenerate))
	good := countedUpstream(t, status(200, okGenerate))
	badTarget := gmTarget(bad)
	badTarget.Model = "../files"
	routes := route("m", badTarget, oneSlot(gmTarget(good)))
	routes[0].QueueTimeout = time.Hour
	r := router.New(routes)
	p, err := r.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	release, ok, _ := r.Take(t.Context(), p.Targets[1])
	if !ok {
		t.Fatal("Take refused")
	}
	e := setupMetered(t, nil, withRouter(r))
	done := make(chan int)
	go func() { done <- e.chat(t, ping).Code }()
	waitQueued(t, e)
	release()
	if code := <-done; code != http.StatusOK || good.calls.Load() != 1 || bad.calls.Load() != 0 {
		t.Fatalf("status %d, calls bad %d, good %d", code, bad.calls.Load(), good.calls.Load())
	}
}

// A full target that can take the request is still waited for, and one of a type that would
// refuse it is passed over on the way.
func TestFullTargetThatCanTakeIsWaitedFor(t *testing.T) {
	gm := countedUpstream(t, status(200, okGenerate))
	oa := countedUpstream(t, status(200, okChat))
	routes := route("m", oneSlot(gmTarget(gm)), oneSlot(oaTarget("b", "", oa)))
	routes[0].QueueTimeout = time.Hour
	r := router.New(routes)
	p, err := r.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	releaseGem, ok, err := r.Take(t.Context(), p.Targets[0])
	if !ok || err != nil {
		t.Fatalf("Take gemini: ok %v, err %v", ok, err)
	}
	defer releaseGem()
	releaseB, ok, err := r.Take(t.Context(), p.Targets[1])
	if !ok || err != nil {
		t.Fatalf("Take b: ok %v, err %v", ok, err)
	}
	e := setupMetered(t, nil, withRouter(r))
	done := make(chan int)
	go func() { done <- e.call(http.MethodPost, "/v1/chat/completions", e.keys["member"], openaiImage).Code }()
	waitQueued(t, e)
	releaseB()
	if code := <-done; code != http.StatusOK || oa.calls.Load() != 1 || gm.calls.Load() != 0 {
		t.Fatalf("status %d, calls gemini %d, b %d", code, gm.calls.Load(), oa.calls.Load())
	}
	wantMetrics(t, e.scrape(t), `transponder_fallbacks_total{route="m",from="gem",to="b",reason="unsupported"} 1`)
}
