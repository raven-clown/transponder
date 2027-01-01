package infron

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/raven-clown/transponder/internal/schema"
)

func TestDefaults(t *testing.T) {
	a := New("team", "", "", nil)
	if a.Name() != "team" || a.BaseURL() != "https://llm.onerouter.pro/v1" {
		t.Fatalf("adapter %q %q", a.Name(), a.BaseURL())
	}
}

func TestChat(t *testing.T) {
	const model = "openai/gpt-5-mini"
	for _, tt := range []struct {
		name   string
		key    string
		auth   []string
		stream bool
	}{
		{"no key", "", nil, false},
		{"bearer token", "test-key", []string{"Bearer test-key"}, false},
		{"stream", "test-key", []string{"Bearer test-key"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
					t.Errorf("request %s %s", r.Method, r.URL.Path)
				}
				if !slices.Equal(r.Header.Values("Authorization"), tt.auth) {
					t.Error("unexpected authorization header")
				}
				var body struct {
					Model  string `json:"model"`
					Stream bool   `json:"stream"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if body.Model != model || body.Stream != tt.stream {
					t.Errorf("model %q, stream %v", body.Model, body.Stream)
				}
				if tt.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"+
						"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
						"data: [DONE]\n\n")
					return
				}
				_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
			}))
			defer srv.Close()

			a := New("team", srv.URL+"/v1", tt.key, srv.Client())
			req := &schema.ChatRequest{Model: model, Messages: []schema.Message{{Role: "user", Content: schema.Text("hello")}}}
			if !tt.stream {
				resp, err := a.Chat(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				if resp.Message.Text() != "ok" {
					t.Error("unexpected reply")
				}
				return
			}
			stream, err := a.ChatStream(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stream.Close() }()
			var reply string
			for {
				ev, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				reply += ev.Text
			}
			if reply != "ok" {
				t.Error("unexpected streamed reply")
			}
		})
	}
}
