package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestCheckHeaders(t *testing.T) {
	for _, tt := range []struct {
		name    string
		headers map[string]string
		want    string // a part of the error, or empty for none
	}{
		{"none", nil, ""},
		{"cloudflare gateway token", map[string]string{"cf-aig-authorization": "Bearer abc"}, ""},
		{"openrouter attribution", map[string]string{"HTTP-Referer": "https://example.com", "X-Title": "my app"}, ""},
		{"empty value", map[string]string{"X-Empty": ""}, ""},
		{"authorization", map[string]string{"authorization": "Bearer x"}, `"authorization" is set by transponder`},
		{"anthropic key", map[string]string{"X-Api-Key": "k"}, `"X-Api-Key" is set by transponder`},
		{"anthropic version", map[string]string{"anthropic-version": "2023-06-01"}, "is set by transponder"},
		{"gemini key", map[string]string{"x-goog-api-key": "k"}, "is set by transponder"},
		{"content type", map[string]string{"Content-Type": "text/plain"}, "is set by transponder"},
		{"trace header", map[string]string{"traceparent": "00-x"}, "is set by transponder"},
		{"request id", map[string]string{"X-Request-Id": "r"}, "is set by transponder"},
		{"host", map[string]string{"Host": "evil.example"}, "is set by transponder"},
		{"content length", map[string]string{"Content-Length": "1"}, "is set by transponder"},
		{"space in name", map[string]string{"X Title": "v"}, `"X Title" is not a valid header name`},
		{"colon in name", map[string]string{"X-A:": "v"}, "is not a valid header name"},
		{"empty name", map[string]string{"": "v"}, "is not a valid header name"},
		{"newline in value", map[string]string{"X-A": "a\nInjected: b"}, `header "X-A": the value may not hold a line break or a control character`},
		{"carriage return in value", map[string]string{"X-A": "a\rb"}, "may not hold a line break"},
		{"nul in value", map[string]string{"X-A": "a\x00b"}, "may not hold a line break"},
		{"same name twice", map[string]string{"X-A": "1", "x-a": "2"}, "is given twice"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckHeaders(tt.headers)
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("err = %v, want none", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("err = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestWithHeadersSendsThem(t *testing.T) {
	got := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
	}))
	defer srv.Close()

	base := &http.Client{CheckRedirect: CheckRedirect}
	client := WithHeaders(base, map[string]string{"cf-aig-authorization": "Bearer gw", "X-Title": "app"})
	if client.CheckRedirect == nil {
		t.Fatal("WithHeaders dropped CheckRedirect")
	}
	own := http.Header{"Authorization": {"Bearer key"}}
	resp, err := Send(context.Background(), client, "p", srv.URL, []byte("{}"), own, http.Header{"X-Request-Id": {"req-1"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	h := <-got
	for k, want := range map[string]string{
		"Cf-Aig-Authorization": "Bearer gw",
		"X-Title":              "app",
		"Authorization":        "Bearer key",
		"X-Request-Id":         "req-1",
		"Content-Type":         "application/json",
	} {
		if h.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, h.Get(k), want)
		}
	}
	if len(own) != 1 {
		t.Errorf("the adapter's headers were changed: %v", own)
	}
}

func TestWithHeadersNone(t *testing.T) {
	base := &http.Client{}
	if got := WithHeaders(base, nil); got != base {
		t.Error("WithHeaders without headers should return the client it was given")
	}
	if got := WithHeaders(nil, map[string]string{"X-A": "1"}); got == nil || got.Transport == nil {
		t.Error("WithHeaders on a nil client should give a working client")
	}
}

func TestCheckRedirect(t *testing.T) {
	req := func(raw string) *http.Request {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{URL: u}
	}
	many := make([]*http.Request, 10)
	for i := range many {
		many[i] = req("https://api.example.com/v1")
	}
	for _, tt := range []struct {
		name string
		to   string
		via  []*http.Request
		ok   bool
	}{
		{"same host and scheme", "https://api.example.com/v2", []*http.Request{req("https://api.example.com/v1")}, true},
		{"http to https on the same host", "https://api.example.com/v1", []*http.Request{req("http://api.example.com/v1")}, true},
		{"https to http", "http://api.example.com/v1", []*http.Request{req("https://api.example.com/v1")}, false},
		{"another host", "https://other.example.com/v1", []*http.Request{req("https://api.example.com/v1")}, false},
		{"another port", "https://api.example.com:8443/v1", []*http.Request{req("https://api.example.com/v1")}, false},
		{"host case differs", "https://API.example.com/v2", []*http.Request{req("https://api.example.com/v1")}, true},
		{"too many", "https://api.example.com/v2", many, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckRedirect(req(tt.to), tt.via)
			if (err == nil) != tt.ok {
				t.Fatalf("err = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

// TestRedirectRefused checks a redirect that would carry the key elsewhere fails the attempt,
// and the other server never sees the call.
func TestRedirectRefused(t *testing.T) {
	reached := make(chan string, 2)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- r.Header.Get("Cf-Aig-Authorization")
	}))
	defer other.Close()
	plain := httptest.NewServer(http.RedirectHandler(other.URL+"/v1/chat/completions", http.StatusTemporaryRedirect))
	defer plain.Close()
	secure := httptest.NewTLSServer(http.RedirectHandler(other.URL+"/v1/chat/completions", http.StatusTemporaryRedirect))
	defer secure.Close()

	for _, tt := range []struct {
		name string
		srv  *httptest.Server
	}{
		{"to another host", plain},
		{"from https to http", secure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := tt.srv.Client()
			base.CheckRedirect = CheckRedirect
			client := WithHeaders(base, map[string]string{"cf-aig-authorization": "Bearer gw"})
			resp, err := Send(context.Background(), client, "p", tt.srv.URL, []byte("{}"), http.Header{"Authorization": {"Bearer key"}}, http.Header{})
			if err == nil {
				_ = resp.Body.Close()
				t.Fatal("the redirect was followed")
			}
			var perr *Error
			if !errors.As(err, &perr) || !perr.Retryable {
				t.Fatalf("err = %v, want a retryable *Error so the next target is tried", err)
			}
			select {
			case got := <-reached:
				t.Fatalf("the other server was called, with gateway header %q", got)
			default:
			}
		})
	}
}
