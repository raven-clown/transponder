package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/config"
	"github.com/raven-clown/transponder/internal/server"
	"github.com/raven-clown/transponder/internal/telemetry"
)

func TestServeOps(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	stop, err := serveOps(context.Background(), "127.0.0.1:0", server.Ops(nil, nil, telemetry.NewMetrics("v1")), logger)
	if err != nil {
		t.Fatal(err)
	}
	var line struct {
		Msg  string `json:"msg"`
		Addr string `json:"addr"`
	}
	if err := json.Unmarshal(logs.Bytes(), &line); err != nil || line.Msg != "ops listening" || line.Addr == "" {
		t.Fatalf("log %q: %v", logs.String(), err)
	}
	for path, want := range map[string]string{
		"/metrics": `transponder_build_info{version="v1"} 1`,
		"/healthz": `"status":"ok"`,
		"/readyz":  `"status":"ok"`,
	} {
		if code, body := get(t, "http://"+line.Addr+path, ""); code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("%s: status %d, body %s", path, code, body)
		}
	}
	stop()
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", line.Addr)
	if err == nil {
		_ = conn.Close()
		t.Fatal("the ops listener still accepts connections after stop")
	}
}

func TestServeOpsOffAndBadAddr(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	stop, err := serveOps(context.Background(), "", http.NotFoundHandler(), logger)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if _, err := serveOps(context.Background(), "not-an-address", http.NotFoundHandler(), logger); err == nil || !strings.Contains(err.Error(), "ops_listen_addr") {
		t.Fatalf("err = %v, want it to name ops_listen_addr", err)
	}
}

// freeAddr returns a local address nothing listens on right now.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

// On the gateway's port the metrics need a key; on the ops port they do not.
func TestServeMetricsOnBothPorts(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ops := freeAddr(t)
	cfg := &config.Bootstrap{
		ListenAddr: ln.Addr().String(), OpsListenAddr: ops,
		Store: config.Store{SQLite: filepath.Join(t.TempDir(), "t.db")}, LogLevel: "info",
	}
	key, stop := startServe(t, cfg, ln)
	defer stop()
	gateway := "http://" + ln.Addr().String() + "/metrics"

	if code, body := get(t, gateway, ""); code != http.StatusUnauthorized || strings.Contains(body, "transponder_") {
		t.Fatalf("gateway port without a key: status %d, body %s", code, body)
	}
	if code, body := get(t, gateway, key); code != http.StatusOK || !strings.Contains(body, "transponder_build_info{version=\""+version+"\"} 1\n") {
		t.Fatalf("gateway port with the admin key: status %d, body %s", code, body)
	}
	if code, body := get(t, "http://"+ops+"/metrics", ""); code != http.StatusOK || !strings.Contains(body, "transponder_inflight_requests") {
		t.Fatalf("ops port: status %d, body %s", code, body)
	}
	if code, _ := get(t, "http://"+ops+"/v1/models", key); code != http.StatusNotFound {
		t.Fatalf("the gateway API answers on the ops port: status %d", code)
	}
}

// probeOnce is get for polling: it reports a refused connection instead of failing the test.
func probeOnce(url, token string) (int, string, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return 0, "", err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func waitUntil(t *testing.T, what string, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		<-tick.C
	}
}

func TestServeDrainsBeforeClosing(t *testing.T) {
	const delay = time.Second
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ops := freeAddr(t)
	cfg := &config.Bootstrap{
		ListenAddr: ln.Addr().String(), OpsListenAddr: ops,
		Store: config.Store{SQLite: filepath.Join(t.TempDir(), "t.db")}, LogLevel: "info",
		Settings: config.Settings{ShutdownDelay: delay},
	}
	key, stop := startServe(t, cfg, ln)
	gateway := "http://" + ln.Addr().String()
	if code, body := get(t, gateway+"/readyz", ""); code != http.StatusOK {
		t.Fatalf("readyz before the stop: status %d, body %s", code, body)
	}

	signalled := time.Now()
	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()

	for _, base := range []string{gateway, "http://" + ops} {
		waitUntil(t, base+"/readyz answers draining", delay, func() bool {
			code, body, err := probeOnce(base+"/readyz", "")
			return err == nil && code == http.StatusServiceUnavailable && strings.Contains(body, `"status":"draining"`)
		})
		if code, body, err := probeOnce(base+"/healthz", ""); err != nil || code != http.StatusOK {
			t.Errorf("%s/healthz while draining: status %d, body %s, err %v", base, code, body, err)
		}
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, gateway+"/v1/chat/completions",
		strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"ping"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("a call while draining failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a call while draining answered %d", resp.StatusCode)
	}

	var closed time.Time
	waitUntil(t, "the gateway port is closed", 5*time.Second, func() bool {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(context.Background(), "tcp", ln.Addr().String())
		if err != nil {
			closed = time.Now()
			return true
		}
		_ = conn.Close()
		return false
	})
	if got := closed.Sub(signalled); got < delay {
		t.Errorf("the port closed %s after the stop, before the %s delay", got, delay)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after the drain")
	}
}

func TestWaitForDrain(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	broken := errors.New("accept failed")
	tests := []struct {
		name         string
		delay        time.Duration
		listenerErr  error
		wantErr      error
		wantDraining bool
	}{
		{name: "no delay leaves readiness alone", delay: 0},
		{name: "a listener that stops ends the wait", delay: time.Hour, listenerErr: broken, wantErr: broken, wantDraining: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errc := make(chan error, 1)
			if tt.listenerErr != nil {
				errc <- tt.listenerErr
			}
			drain := &server.Drain{}
			if err := waitForDrain(tt.delay, drain, errc, logger); !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if drain.Draining() != tt.wantDraining {
				t.Fatalf("draining = %v, want %v", drain.Draining(), tt.wantDraining)
			}
		})
	}
}

func TestServeFailsOnBadOpsAddr(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	cfg := &config.Bootstrap{
		ListenAddr: ln.Addr().String(), OpsListenAddr: "not-an-address",
		Store: config.Store{SQLite: filepath.Join(t.TempDir(), "t.db")}, LogLevel: "info",
	}
	err = serve(context.Background(), cfg, ln, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "ops_listen_addr") {
		t.Fatalf("err = %v, want it to name ops_listen_addr", err)
	}
}
