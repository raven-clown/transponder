package router

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/provider/echo"
	"github.com/raven-clown/transponder/internal/telemetry"
)

var probeNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

// quietProber returns a prober whose tickers never fire, so probes run only when a test
// calls probe.
func quietProber(t *testing.T, client *http.Client) *Prober {
	t.Helper()
	p := NewProber(client, func() time.Time { return probeNow }, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	p.newTicker = func(time.Duration, time.Duration) (<-chan time.Time, func()) { return nil, func() {} }
	t.Cleanup(p.Close)
	return p
}

// answers returns a handler that answers with codes in turn, the last one from then on. A
// code of 0 blocks until the request is cancelled.
func answers(codes ...int) http.HandlerFunc {
	var n atomic.Int64
	return func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1)) - 1
		code := codes[min(i, len(codes)-1)]
		if code == 0 {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(code)
	}
}

func TestProbeStates(t *testing.T) {
	tests := []struct {
		name    string
		codes   []int
		probes  int
		up      bool
		failure string
	}{
		{name: "200 is up", codes: []int{200}, probes: 1, up: true},
		{name: "401 is up", codes: []int{401}, probes: 1, up: true},
		{name: "404 is up", codes: []int{404}, probes: 2, up: true},
		{name: "one 503 is still up", codes: []int{503}, probes: 1, up: true, failure: "status_5xx"},
		{name: "two 503 in a row is down", codes: []int{503}, probes: 2, up: false, failure: "status_5xx"},
		{name: "a good probe between two 503 keeps it up", codes: []int{503, 200, 503}, probes: 3, up: true, failure: "status_5xx"},
		{name: "down then 200 is up", codes: []int{503, 503, 200}, probes: 3, up: true},
		{name: "a hung probe is a timeout", codes: []int{0}, probes: 1, up: true, failure: "timeout"},
		{name: "two hung probes are down", codes: []int{0}, probes: 2, up: false, failure: "timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(answers(tt.codes...))
			t.Cleanup(srv.Close)
			p := quietProber(t, srv.Client())
			interval := time.Second
			p.Sync([]ProbeTarget{{Provider: "gpu1", URL: srv.URL + "/v1/models", Interval: interval}})
			for range tt.probes {
				start := time.Now()
				p.probe(t.Context(), "gpu1")
				if d := time.Since(start); d > interval+time.Second {
					t.Fatalf("a probe took %v with an interval of %v", d, interval)
				}
			}
			st, ok := p.State("gpu1")
			if !ok || st.Up != tt.up || st.LastFailure != tt.failure || !st.CheckedAt.Equal(probeNow) {
				t.Fatalf("state %+v, %v; want up %v, failure %q", st, ok, tt.up, tt.failure)
			}
			if p.Up("gpu1") != tt.up {
				t.Fatalf("Up = %v", p.Up("gpu1"))
			}
		})
	}
}

func TestProbeThresholds(t *testing.T) {
	tests := []struct {
		name      string
		codes     []int
		downAfter int
		upAfter   int
		probes    int
		up        bool
	}{
		{name: "down_after 3 stays up after two failures", codes: []int{503}, downAfter: 3, probes: 2, up: true},
		{name: "down_after 3 is down after three", codes: []int{503}, downAfter: 3, probes: 3, up: false},
		{name: "up_after 2 stays down after one pass", codes: []int{503, 503, 200}, downAfter: 2, upAfter: 2, probes: 3, up: false},
		{name: "up_after 2 is up after two passes", codes: []int{503, 503, 200, 200}, downAfter: 2, upAfter: 2, probes: 4, up: true},
		{name: "a failure resets the passes toward up_after", codes: []int{503, 503, 200, 503, 200}, downAfter: 2, upAfter: 2, probes: 5, up: false},
		{name: "zero thresholds take the defaults", codes: []int{503, 503}, probes: 2, up: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(answers(tt.codes...))
			t.Cleanup(srv.Close)
			p := quietProber(t, srv.Client())
			p.Sync([]ProbeTarget{{Provider: "gpu1", URL: srv.URL + "/models", Interval: time.Second, DownAfter: tt.downAfter, UpAfter: tt.upAfter}})
			for range tt.probes {
				p.probe(t.Context(), "gpu1")
			}
			st, ok := p.State("gpu1")
			if !ok || st.Up != tt.up {
				t.Fatalf("state %+v, %v; want up %v", st, ok, tt.up)
			}
		})
	}
}

func TestProbeConnectFailure(t *testing.T) {
	srv := httptest.NewServer(answers(200))
	url := srv.URL + "/models"
	srv.Close()
	p := quietProber(t, &http.Client{})
	p.Sync([]ProbeTarget{{Provider: "gpu2", URL: url, Interval: time.Second}})
	p.probe(t.Context(), "gpu2")
	p.probe(t.Context(), "gpu2")
	if st, _ := p.State("gpu2"); st.Up || st.LastFailure != "connect" {
		t.Fatalf("state %+v", st)
	}
}

func TestProbeSendsNoCredentials(t *testing.T) {
	seen := make(chan *http.Request, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen <- r.Clone(context.Background())
	}))
	t.Cleanup(srv.Close)
	p := quietProber(t, srv.Client())
	p.Sync([]ProbeTarget{{Provider: "gpu1", URL: ProbeURL(srv.URL+"/v1/", ""), Interval: time.Second}})
	p.probe(t.Context(), "gpu1")
	got := <-seen
	if got.Method != http.MethodGet || got.URL.Path != "/v1/models" {
		t.Fatalf("probe %s %s", got.Method, got.URL.Path)
	}
	for _, h := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Cookie"} {
		if v := got.Header.Get(h); v != "" {
			t.Fatalf("probe sent %s: %q", h, v)
		}
	}
}

func TestProbeURL(t *testing.T) {
	for _, tt := range []struct{ base, path, want string }{
		{"http://gpu1:8000/v1", "", "http://gpu1:8000/v1/models"},
		{"http://gpu1:8000/v1/", "", "http://gpu1:8000/v1/models"},
		{"http://gpu1:11434", "/api/tags", "http://gpu1:11434/api/tags"},
		{"http://gpu1:8080/", "/health", "http://gpu1:8080/health"},
	} {
		if got := ProbeURL(tt.base, tt.path); got != tt.want {
			t.Errorf("ProbeURL(%q, %q) = %q, want %q", tt.base, tt.path, got, tt.want)
		}
	}
}

func TestProberSync(t *testing.T) {
	down := httptest.NewServer(answers(503))
	t.Cleanup(down.Close)
	p := quietProber(t, down.Client())
	p.Sync([]ProbeTarget{{Provider: "gpu1", URL: down.URL + "/models", Interval: time.Second}})
	if st, ok := p.State("gpu1"); !ok || !st.Up || !st.CheckedAt.IsZero() {
		t.Fatalf("a provider added starts %+v, %v", st, ok)
	}
	p.probe(t.Context(), "gpu1")
	p.probe(t.Context(), "gpu1")
	if p.Up("gpu1") {
		t.Fatal("not down after two failed probes")
	}

	// The same target again keeps its state.
	p.Sync([]ProbeTarget{{Provider: "gpu1", URL: down.URL + "/models", Interval: time.Second}})
	if p.Up("gpu1") {
		t.Fatal("a sync with the same target reset it")
	}
	// A changed URL or interval starts again from up.
	p.Sync([]ProbeTarget{{Provider: "gpu1", URL: down.URL + "/v1/models", Interval: time.Second}})
	if !p.Up("gpu1") {
		t.Fatal("a changed base_url did not reset to up")
	}
	p.probe(t.Context(), "gpu1")
	p.probe(t.Context(), "gpu1")
	p.Sync([]ProbeTarget{{Provider: "gpu1", URL: down.URL + "/v1/models", Interval: 2 * time.Second}})
	if !p.Up("gpu1") {
		t.Fatal("a changed interval did not reset to up")
	}

	// A provider removed is no longer probed, and counts as up.
	p.probe(t.Context(), "gpu1")
	p.probe(t.Context(), "gpu1")
	p.Sync(nil)
	if _, ok := p.State("gpu1"); ok || !p.Up("gpu1") {
		t.Fatal("a removed provider is still tracked")
	}
	p.probe(t.Context(), "gpu1")
	if _, ok := p.State("gpu1"); ok {
		t.Fatal("a removed provider was probed")
	}
}

func TestPlanDownLast(t *testing.T) {
	srv := httptest.NewServer(answers(503))
	t.Cleanup(srv.Close)
	p := quietProber(t, srv.Client())
	p.Sync([]ProbeTarget{{Provider: "gpu1", URL: srv.URL + "/models", Interval: time.Second}})
	gpu1, gpu2, cloud := echo.New("gpu1"), echo.New("gpu2"), echo.New("cloud")
	r := New([]Route{
		{Match: "pool", Targets: []Target{{Provider: gpu1, Tier: 1}, {Provider: gpu2, Tier: 1}, {Provider: cloud, Tier: 2}}},
		{Match: "ordered", Targets: []Target{{Provider: gpu1}, {Provider: cloud}}},
		{Match: "alone", Targets: []Target{{Provider: gpu1}}},
	})
	r.SetRand(func(int) int { return 0 })
	r.SetProber(p)
	plan := func(model string) string {
		t.Helper()
		pl, err := r.Plan(model)
		if err != nil {
			t.Fatal(err)
		}
		return planNames(pl)
	}
	if got := plan("ordered"); got != "gpu1/ordered cloud/ordered" {
		t.Fatalf("plan before any probe: %s", got)
	}
	p.probe(t.Context(), "gpu1")
	p.probe(t.Context(), "gpu1")
	for model, want := range map[string]string{
		"pool":    "gpu2/pool cloud/pool gpu1/pool",
		"ordered": "cloud/ordered gpu1/ordered",
		"alone":   "gpu1/alone",
	} {
		if got := plan(model); got != want {
			t.Errorf("plan %s = %s, want %s", model, got, want)
		}
	}
}

func TestProbeNoOverlap(t *testing.T) {
	var calls atomic.Int64
	entered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		entered <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	m := telemetry.NewMetrics("test")
	p := NewProber(srv.Client(), time.Now, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	ticks := make(chan time.Time)
	var offset time.Duration
	p.newTicker = func(_, off time.Duration) (<-chan time.Time, func()) {
		offset = off
		return ticks, func() {}
	}
	p.SetMetrics(m)
	// A long interval, so the hung probe does not time out while the test runs.
	p.Sync([]ProbeTarget{{Provider: "gpu1", URL: srv.URL + "/models", Interval: time.Hour}})
	if offset < 0 || offset >= time.Hour {
		t.Fatalf("first tick after %v, want within the interval", offset)
	}
	ticks <- time.Now()
	<-entered
	for range 3 {
		ticks <- time.Now()
	}
	// Close stops the loop after it has handled every tick sent, then ends the hung probe.
	p.Close()
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d probes started", n)
	}

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	got := rec.Body.String()
	if !strings.Contains(got, `transponder_upstream_up{provider="gpu1"} 1`+"\n") {
		t.Fatalf("no up series for the probed provider:\n%s", got)
	}
	if strings.Count(got, "transponder_upstream_up{") != 1 {
		t.Fatalf("up series for providers that are not probed:\n%s", got)
	}
}

// Down and back up shows on the gauge, and a provider no longer probed loses its series.
func TestProbeMetrics(t *testing.T) {
	srv := httptest.NewServer(answers(503, 503, 200))
	t.Cleanup(srv.Close)
	m := telemetry.NewMetrics("test")
	p := quietProber(t, srv.Client())
	p.SetMetrics(m)
	scrape := func() string {
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
		return rec.Body.String()
	}
	p.Sync([]ProbeTarget{{Provider: "gpu1", URL: srv.URL + "/models", Interval: time.Second}})
	p.probe(t.Context(), "gpu1")
	p.probe(t.Context(), "gpu1")
	if got := scrape(); !strings.Contains(got, `transponder_upstream_up{provider="gpu1"} 0`+"\n") {
		t.Fatalf("down not shown:\n%s", got)
	}
	p.probe(t.Context(), "gpu1")
	if got := scrape(); !strings.Contains(got, `transponder_upstream_up{provider="gpu1"} 1`+"\n") {
		t.Fatalf("up again not shown:\n%s", got)
	}
	p.Sync(nil)
	if got := scrape(); strings.Contains(got, `transponder_upstream_up{`) {
		t.Fatalf("a provider no longer probed keeps its series:\n%s", got)
	}
}

func TestUpstreamsShowHealth(t *testing.T) {
	srv := httptest.NewServer(answers(503))
	t.Cleanup(srv.Close)
	p := quietProber(t, srv.Client())
	p.Sync([]ProbeTarget{{Provider: "gpu1", URL: srv.URL + "/models", Interval: time.Second}})
	gpu1, cloud := echo.New("gpu1"), echo.New("cloud")
	r := New([]Route{{Match: "m", Targets: []Target{{Provider: gpu1}, {Provider: cloud}}}})
	r.SetProber(p)
	p.probe(t.Context(), "gpu1")
	p.probe(t.Context(), "gpu1")
	pl, err := r.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	end := r.Begin(pl.Targets[0])
	defer end()
	got := r.Upstreams()
	want := []Upstream{
		{Provider: "cloud", Model: "m", InFlight: 1},
		{Provider: "gpu1", Health: &ProbeState{Up: false, CheckedAt: probeNow, LastFailure: "status_5xx"}},
	}
	if len(got) != 2 || got[0] != want[0] || got[1].Provider != "gpu1" || got[1].Model != "" || got[1].Health == nil || *got[1].Health != *want[1].Health {
		t.Fatalf("upstreams %+v", got)
	}
}
