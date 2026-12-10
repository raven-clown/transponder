package router

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/raven-clown/transponder/internal/telemetry"
)

// DefaultProbePath is what a health check asks for when it names no path.
const DefaultProbePath = "/models"

// maxProbeTimeout caps how long one probe waits, whatever the interval.
const maxProbeTimeout = 10 * time.Second

// Defaults for how many probes in a row change a provider's state.
const (
	downAfter = 2
	upAfter   = 1
)

// Probe failure kinds. They name what went wrong, never the error text.
const (
	probeConnect   = "connect"
	probeTimeout   = "timeout"
	probeStatus5xx = "status_5xx"
)

// ProbeTarget is one provider to probe: GET URL every Interval. DownAfter and UpAfter are
// the probes in a row that mark it down and up, 0 for the defaults.
type ProbeTarget struct {
	Provider  string
	URL       string
	Interval  time.Duration
	DownAfter int
	UpAfter   int
}

// ProbeURL joins a provider's base URL and a health check path, DefaultProbePath when empty.
func ProbeURL(base, path string) string {
	if path == "" {
		path = DefaultProbePath
	}
	return strings.TrimRight(base, "/") + path
}

// ProbeState is what the probes of one provider found.
type ProbeState struct {
	Up bool
	// CheckedAt is when the latest probe ended, zero before the first.
	CheckedAt time.Time
	// LastFailure is the kind of the latest failed probe, connect, timeout or status_5xx, and
	// empty once a probe has passed since.
	LastFailure string
}

// Prober probes providers in the background and says which are down. It is shared by the
// routers a reload builds, and Sync starts and stops probes as providers come and go.
type Prober struct {
	client  *http.Client
	now     func() time.Time
	logger  *slog.Logger
	metrics atomic.Pointer[telemetry.Metrics]
	// newTicker returns the ticks of one provider's probes, the first after offset, and a
	// function that stops them. Tests replace it.
	newTicker func(interval, offset time.Duration) (<-chan time.Time, func())

	mu    sync.Mutex
	loops map[string]*probeLoop
	// down holds the providers marked down, swapped whole so a plan reads it without a lock.
	down atomic.Pointer[map[string]bool]
}

type probeLoop struct {
	target ProbeTarget
	state  ProbeState
	fails  int
	passes int
	stop   chan struct{}
	done   chan struct{}
}

// NewProber returns a prober that probes nothing until Sync names targets. client sends the
// probes and must add no credentials.
func NewProber(client *http.Client, now func() time.Time, logger *slog.Logger) *Prober {
	p := &Prober{client: client, now: now, logger: logger, newTicker: tickEvery, loops: map[string]*probeLoop{}}
	p.down.Store(&map[string]bool{})
	return p
}

// SetMetrics reports each probed provider's state to m. Call it before Sync.
func (p *Prober) SetMetrics(m *telemetry.Metrics) { p.metrics.Store(m) }

// tickEvery ticks first after offset and then every interval. A tick the reader is not ready
// for is dropped.
func tickEvery(interval, offset time.Duration) (<-chan time.Time, func()) {
	ch := make(chan time.Time, 1)
	stop := make(chan struct{})
	send := func(t time.Time) {
		select {
		case ch <- t:
		default:
		}
	}
	go func() {
		first := time.NewTimer(offset)
		defer first.Stop()
		select {
		case <-stop:
			return
		case t := <-first.C:
			send(t)
		}
		tk := time.NewTicker(interval)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case t := <-tk.C:
				send(t)
			}
		}
	}()
	return ch, sync.OnceFunc(func() { close(stop) })
}

// Sync makes the probed providers those of targets. A provider new to the list, or whose URL
// or interval changed, starts up and is probed within one interval; one left out is no
// longer probed.
func (p *Prober) Sync(targets []ProbeTarget) {
	want := make(map[string]ProbeTarget, len(targets))
	for _, t := range targets {
		if t.Interval <= 0 {
			continue
		}
		if t.DownAfter < 1 {
			t.DownAfter = downAfter
		}
		if t.UpAfter < 1 {
			t.UpAfter = upAfter
		}
		want[t.Provider] = t
	}
	var stopped []*probeLoop
	p.mu.Lock()
	for name, l := range p.loops {
		if t, ok := want[name]; !ok || t != l.target {
			close(l.stop)
			stopped = append(stopped, l)
			delete(p.loops, name)
			if !ok {
				p.metrics.Load().UpstreamUnprobed(name)
			}
		}
	}
	for name, t := range want {
		if _, ok := p.loops[name]; ok {
			continue
		}
		l := &probeLoop{target: t, state: ProbeState{Up: true}, stop: make(chan struct{}), done: make(chan struct{})}
		p.loops[name] = l
		p.metrics.Load().UpstreamUp(name, true)
		offset := time.Duration(rand.Int64N(int64(t.Interval))) //nolint:gosec // spreads probes out in time; nothing needs it unpredictable
		ticks, stopTicks := p.newTicker(t.Interval, offset)
		go p.run(l, ticks, stopTicks)
	}
	p.publishLocked()
	p.mu.Unlock()
	for _, l := range stopped {
		<-l.done
	}
}

// run probes l's provider on every tick, starting no probe while the last one runs, until
// l is stopped. It ends the probe still running before it returns.
func (p *Prober) run(l *probeLoop, ticks <-chan time.Time, stopTicks func()) {
	ctx, cancel := context.WithCancel(context.Background())
	var running atomic.Bool
	var probes sync.WaitGroup
	defer func() {
		stopTicks()
		cancel()
		probes.Wait()
		close(l.done)
	}()
	for {
		select {
		case <-l.stop:
			return
		case <-ticks:
			if !running.CompareAndSwap(false, true) {
				continue
			}
			probes.Go(func() {
				defer running.Store(false)
				p.probeLoop(ctx, l)
			})
		}
	}
}

// probe probes provider once, if it is probed.
func (p *Prober) probe(ctx context.Context, provider string) {
	p.mu.Lock()
	l := p.loops[provider]
	p.mu.Unlock()
	if l != nil {
		p.probeLoop(ctx, l)
	}
}

func (p *Prober) probeLoop(ctx context.Context, l *probeLoop) {
	ctx, cancel := context.WithTimeout(ctx, min(l.target.Interval, maxProbeTimeout))
	defer cancel()
	p.record(l, p.check(ctx, l.target.URL))
}

// check sends one probe and returns the kind of its failure, or "" when it passed. Any answer
// below 500 passes, so an API that refuses a probe without a key is still up.
func (p *Prober) check(ctx context.Context, url string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return probeConnect
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return probeTimeout
		}
		return probeConnect
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode >= 500 {
		return probeStatus5xx
	}
	return ""
}

// record applies one probe's result to l, unless l was replaced while it ran.
func (p *Prober) record(l *probeLoop, failure string) {
	name := l.target.Provider
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loops[name] != l {
		return
	}
	was := l.state.Up
	l.state.CheckedAt = p.now()
	l.state.LastFailure = failure
	if failure == "" {
		l.fails = 0
		l.passes++
		if l.passes >= l.target.UpAfter {
			l.state.Up = true
		}
	} else {
		l.passes = 0
		l.fails++
		if l.fails >= l.target.DownAfter {
			l.state.Up = false
		}
	}
	if l.state.Up == was {
		return
	}
	if l.state.Up {
		p.logger.Info("provider is up again", "provider", name)
	} else {
		p.logger.Warn("provider is down", "provider", name, "failure", failure)
	}
	p.metrics.Load().UpstreamUp(name, l.state.Up)
	p.publishLocked()
}

// publishLocked swaps in the set of providers that are down. The caller holds p.mu.
func (p *Prober) publishLocked() {
	down := map[string]bool{}
	for name, l := range p.loops {
		if !l.state.Up {
			down[name] = true
		}
	}
	p.down.Store(&down)
}

// Up reports whether provider is up. A provider that is not probed is up.
func (p *Prober) Up(provider string) bool {
	return !(*p.down.Load())[provider]
}

// anyDown reports whether some provider is down, so a plan can skip the lookups otherwise.
func (p *Prober) anyDown() bool { return len(*p.down.Load()) > 0 }

// State returns what the probes of provider found, and false when it is not probed.
func (p *Prober) State(provider string) (ProbeState, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	l, ok := p.loops[provider]
	if !ok {
		return ProbeState{}, false
	}
	return l.state, true
}

// states returns the state of every probed provider.
func (p *Prober) states() map[string]ProbeState {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]ProbeState, len(p.loops))
	for name, l := range p.loops {
		out[name] = l.state
	}
	return out
}

// Close stops every probe and waits for them to end.
func (p *Prober) Close() {
	p.mu.Lock()
	loops := slices.Collect(maps.Values(p.loops))
	clear(p.loops)
	for _, l := range loops {
		close(l.stop)
	}
	p.mu.Unlock()
	for _, l := range loops {
		<-l.done
	}
}
