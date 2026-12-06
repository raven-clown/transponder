package provider

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// reservedHeaders are set by an adapter, by Send or by Go's transport, or change how the
// connection or body is handled. A configured header of one of these names would break auth
// or the request, such as Accept-Encoding turning off Go's gzip handling, so it is refused.
var reservedHeaders = map[string]bool{
	"Authorization":       true,
	"X-Api-Key":           true,
	"X-Goog-Api-Key":      true,
	"Anthropic-Version":   true,
	"Content-Type":        true,
	"Content-Length":      true,
	"Transfer-Encoding":   true,
	"Accept-Encoding":     true,
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Connection":    true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Upgrade":             true,
	"Host":                true,
}

func init() {
	for _, h := range TraceHeaders {
		reservedHeaders[h] = true
	}
}

// CheckHeaders checks the extra headers of a provider: each name a valid HTTP token, given
// once whatever its case, and not one transponder sets itself, and no value with a line break
// or another control character. The error names the header but never holds its value.
func CheckHeaders(headers map[string]string) error {
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	slices.Sort(names)
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		canon := http.CanonicalHeaderKey(name)
		switch {
		case !validHeaderName(name):
			return fmt.Errorf("header %q is not a valid header name", name)
		case reservedHeaders[canon]:
			return fmt.Errorf("header %q is set by transponder and cannot be given", name)
		case seen[canon]:
			return fmt.Errorf("header %q is given twice", canon)
		case !validHeaderValue(headers[name]):
			return fmt.Errorf("header %q: the value may not hold a line break or a control character", name)
		}
		seen[canon] = true
	}
	return nil
}

// validHeaderName reports whether s is an RFC 9110 token.
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
		if !ok {
			return false
		}
	}
	return true
}

func validHeaderValue(s string) bool {
	for i := range len(s) {
		if c := s[i]; (c < ' ' && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

// WithHeaders returns a client that sends headers on every request that does not already
// carry one of the same name, and otherwise works as c, so a header the adapter forwards
// from the caller, such as anthropic-beta, wins over the configured one. Without headers it
// returns c itself, so a provider without them pays nothing.
func WithHeaders(c *http.Client, headers map[string]string) *http.Client {
	if len(headers) == 0 {
		return c
	}
	out := &http.Client{}
	if c != nil {
		*out = *c
	}
	base := out.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	h := make(http.Header, len(headers))
	for k, v := range headers {
		h.Set(k, v)
	}
	out.Transport = &headerTransport{base: base, headers: h}
	return out
}

type headerTransport struct {
	base    http.RoundTripper
	headers http.Header
}

// RoundTrip sends a copy, since a RoundTripper must not change the request it is given.
func (t *headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range t.headers {
		if _, ok := r.Header[k]; !ok {
			r.Header[k] = v
		}
	}
	return t.base.RoundTrip(r)
}

// maxRedirects is Go's own default limit.
const maxRedirects = 10

// CheckRedirect is the redirect policy of the provider client. Go's default sends custom
// headers, such as a provider's extra headers, to any host and follows https to http, so a
// redirect could carry them, and the api_key, somewhere else or in the clear. A redirect to
// another host or port, or from https to http, is refused, and the call fails like an
// unreachable upstream. Ports are compared with each scheme's default filled in, and the one
// move between ports allowed is the upgrade from http on 80 to https on 443.
func CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	prev := via[len(via)-1].URL
	if prev.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("refused a redirect from https to %s", req.URL.Scheme)
	}
	from, to := effectivePort(prev), effectivePort(req.URL)
	upgrade := prev.Scheme == "http" && req.URL.Scheme == "https" && from == "80" && to == "443"
	if !strings.EqualFold(req.URL.Hostname(), prev.Hostname()) || (from != to && !upgrade) {
		return errors.New("refused a redirect to another host")
	}
	return nil
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch u.Scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}
