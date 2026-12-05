package server_test

import (
	"io"
	"net/http"
	"testing"
)

// The in-flight gauge counts an attempt from its start to the end of its stream, and gives a
// failed attempt's count back before the call falls back.
func TestInflightDuringStream(t *testing.T) {
	bad := countedUpstream(t, status(500, "oops"))
	opened, release := make(chan struct{}), make(chan struct{})
	good := countedUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n")
		w.(http.Flusher).Flush()
		close(opened)
		<-release
		_, _ = io.WriteString(w, upstreamChunks)
	})
	e := setupMetered(t, route("m", oaTarget("bad", "m0", bad), oaTarget("a", "", good)), nil)
	done := make(chan int)
	go func() { done <- e.chat(t, streamPing).Code }()
	<-opened
	wantMetrics(t, e.scrape(t),
		`transponder_upstream_inflight{provider="a",model="m"} 1`,
		`transponder_upstream_inflight{provider="bad",model="m0"} 0`,
	)
	close(release)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	wantMetrics(t, e.scrape(t),
		`transponder_upstream_inflight{provider="a",model="m"} 0`,
		`transponder_upstream_inflight{provider="bad",model="m0"} 0`,
	)
}
