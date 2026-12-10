package server_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	oaprovider "github.com/raven-clown/transponder/internal/provider/openai"
	"github.com/raven-clown/transponder/internal/router"
)

func TestRequestTimeout(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	e := setupWith(t, []router.Route{openaiRoute("*", "", up)}, 200*time.Millisecond, 0)
	res := e.post(t, streamPing)
	p := payloads(t, res.body)
	if len(p) != 2 || !strings.Contains(p[1], "upstream_error") {
		t.Fatalf("payloads %q", p)
	}
}

func TestAttemptTimeoutBeforeFirstEvent(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	up := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	e := setupWith(t, []router.Route{openaiRoute("*", "", up)}, time.Minute, 100*time.Millisecond)
	start := time.Now()
	res := e.post(t, streamPing)
	if res.status != http.StatusBadGateway || errorCode(t, res) != "upstream_error" {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("gave up after %s, want about the attempt timeout", took)
	}
}

// TestAttemptTimeoutPerTarget puts a cold local target and a cloud one on one route: each
// attempt runs on its own target's clock, and on the global one when the target sets none.
func TestAttemptTimeoutPerTarget(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	stalls := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}
	// coldStart sends its first event after 300ms, as a local model still loading would.
	coldStart := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-time.After(300 * time.Millisecond)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cold\"}}]}\n\ndata: [DONE]\n\n")
	}
	answers := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cloud\"}}]}\n\ndata: [DONE]\n\n")
	}
	tests := []struct {
		name            string
		first           http.HandlerFunc
		firstTimeout    time.Duration
		globalTimeout   time.Duration
		wantProvider    string
		wantContent     string
		wantWithinLimit time.Duration
	}{
		{"a short timeout on a stalled target falls back quickly", stalls, 100 * time.Millisecond, time.Minute, "cloud", "cloud", 10 * time.Second},
		{"a long timeout waits for a cold target", coldStart, time.Minute, 100 * time.Millisecond, "local", "cold", time.Minute},
		{"a target with no timeout of its own uses the global one", stalls, 0, 100 * time.Millisecond, "cloud", "cloud", 10 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local, cloud := upstream(t, tt.first), upstream(t, answers)
			route := router.Route{Match: "*", Targets: []router.Target{
				{Provider: oaprovider.New(oaprovider.Options{Name: "local", BaseURL: local.URL, APIKey: "k", Client: local.Client()}), Type: "openai", AttemptTimeout: tt.firstTimeout},
				{Provider: oaprovider.New(oaprovider.Options{Name: "cloud", BaseURL: cloud.URL, APIKey: "k", Client: cloud.Client()}), Type: "openai"},
			}}
			e := setupWith(t, []router.Route{route}, 2*time.Minute, tt.globalTimeout)
			start := time.Now()
			res := e.post(t, streamPing)
			if res.status != http.StatusOK || res.header.Get("X-Transponder-Provider") != tt.wantProvider {
				t.Fatalf("status %d from %q: %s", res.status, res.header.Get("X-Transponder-Provider"), res.body)
			}
			if !strings.Contains(string(res.body), tt.wantContent) {
				t.Fatalf("body %s, want %q", res.body, tt.wantContent)
			}
			if took := time.Since(start); took > tt.wantWithinLimit {
				t.Fatalf("answered after %s, want under %s", took, tt.wantWithinLimit)
			}
		})
	}
}

func TestAttemptTimeoutSparesSlowAnswers(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		// The headers come at once, so only the body takes the 300ms.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-time.After(300 * time.Millisecond)
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"late"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	})
	e := setupWith(t, []router.Route{openaiRoute("*", "", up)}, time.Minute, 100*time.Millisecond)
	if res := e.post(t, ping); res.status != http.StatusOK {
		t.Fatalf("non-streaming status %d: %s", res.status, res.body)
	}
	res, err := e.doPath(http.MethodPost, "/v1/embeddings", e.auth(), `{"model":"m","input":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.status != http.StatusOK {
		t.Fatalf("embeddings status %d: %s", res.status, res.body)
	}
}

func TestRequestTimeoutNonStreaming(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	up := upstream(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	e := setupWith(t, []router.Route{openaiRoute("*", "", up)}, 150*time.Millisecond, 0)
	res := e.post(t, ping)
	if res.status != http.StatusBadGateway {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
	if r := e.usage(t)[0]; r.Status != http.StatusBadGateway {
		t.Fatalf("record %+v", r)
	}
}
