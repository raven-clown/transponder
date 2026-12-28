package greenpt

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/raven-clown/transponder/internal/provider"
)

func TestDefaults(t *testing.T) {
	a := New("eu", "", "", nil)
	if a.BaseURL() != "https://api.greenpt.ai/v1" || a.Name() != "eu" {
		t.Fatalf("adapter %q %q", a.Name(), a.BaseURL())
	}
}

func TestForwards(t *testing.T) {
	tests := []struct {
		name, key, auth, body, response string
	}{
		{"plain", "test", "Bearer test", `{"model":"deepseek-v4.1-flash-1214","reasoning_effort":"none"}`, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`},
		{"stream", "test", "Bearer test", `{"model":"glm-5.4","stream":true}`, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"},
		{"no key", "", "", `{"model":"glm-5.4"}`, `{}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != tt.auth || (tt.key == "" && r.Header.Values("Authorization") != nil) {
					t.Error("unexpected authorization header")
				}
				if b, err := io.ReadAll(r.Body); err != nil || string(b) != tt.body {
					t.Error("request body changed")
				}
				_, _ = io.WriteString(w, tt.response)
			}))
			defer srv.Close()
			a := New("eu", srv.URL+"/v1", tt.key, srv.Client())
			resp, err := a.Native(t.Context(), &provider.NativeCall{Path: "/chat/completions", Body: []byte(tt.body)})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if b, err := io.ReadAll(resp.Body); err != nil || string(b) != tt.response {
				t.Error("response body changed")
			}
		})
	}
}
