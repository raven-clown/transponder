package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/raven-clown/transponder/internal/provider"
	"github.com/raven-clown/transponder/internal/schema"
)

func TestDefaults(t *testing.T) {
	a := New("claude", "", "k", nil)
	if a.BaseURL() != "https://api.anthropic.com/v1" || a.Name() != "claude" || a.Dialect() != "anthropic" {
		t.Fatalf("adapter %q %q %q", a.Name(), a.BaseURL(), a.Dialect())
	}
}

func TestNativeHeaders(t *testing.T) {
	tests := []struct {
		name        string
		in          http.Header
		wantVersion string
		wantBeta    string
	}{
		{"default version", http.Header{}, "2023-06-01", ""},
		{"caller version and beta", http.Header{"Anthropic-Version": {"2026-10-21"}, "Anthropic-Beta": {"a,b"}, "X-Api-Key": {"tp_caller"}, "X-Request-Id": {"r1"}}, "2026-10-21", "a,b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got *http.Request
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r }))
			defer srv.Close()
			resp, err := New("claude", srv.URL, "sk-ant", srv.Client()).Native(context.Background(),
				&provider.NativeCall{Path: "/messages/count_tokens", Body: []byte(`{}`), Header: tt.in})
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if got.URL.Path != "/messages/count_tokens" || got.Header.Get("X-Api-Key") != "sk-ant" ||
				got.Header.Get("Anthropic-Version") != tt.wantVersion || got.Header.Get("Anthropic-Beta") != tt.wantBeta ||
				got.Header.Get("Authorization") != "" {
				t.Fatalf("upstream request %s %v", got.URL.Path, got.Header)
			}
			if tt.in.Get("X-Request-ID") != "" && got.Header.Get("X-Request-ID") != "r1" {
				t.Fatalf("request id not forwarded: %v", got.Header)
			}
		})
	}
}

func TestNativeOverloaded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(529) }))
	defer srv.Close()
	resp, err := New("claude", srv.URL, "k", nil).Native(context.Background(), &provider.NativeCall{Path: "/messages", Header: http.Header{}})
	if resp != nil {
		_ = resp.Body.Close()
	}
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Status != 529 || !pe.Retryable {
		t.Fatalf("err = %v", err)
	}
}

func TestChat(t *testing.T) {
	var got map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"thinking","thinking":""},{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":1,"cache_read_input_tokens":2}}`)
	}))
	defer srv.Close()
	temp, topP, topK := 0.7, 0.9, 40
	resp, err := New("claude", srv.URL, "k", nil).Chat(context.Background(), &schema.ChatRequest{
		Model: "claude-x", Temperature: &temp, TopP: &topP, TopK: &topK, Messages: []schema.Message{{Role: "system", Content: schema.Text("terse")}, {Role: "user", Content: schema.Text("x")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Text() != "hi" || resp.FinishReason != "stop" || resp.Usage != (schema.Usage{InputTokens: 4, OutputTokens: 1, CacheReadTokens: 2}) {
		t.Fatalf("resp %+v", resp)
	}
	_, hasTemp := got["temperature"]
	_, hasTopP := got["top_p"]
	_, hasTopK := got["top_k"]
	if hasTemp || hasTopP || hasTopK || string(got["max_tokens"]) != "8192" || string(got["system"]) != `"terse"` {
		t.Fatalf("upstream body %v", got)
	}
}

const streamBody = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":4}}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n"

func collect(t *testing.T, st schema.Stream) ([]schema.EventType, error) {
	t.Helper()
	defer func() { _ = st.Close() }()
	var types []schema.EventType
	for {
		ev, err := st.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return types, nil
			}
			return types, err
		}
		types = append(types, ev.Type)
	}
}

func TestChatStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, streamBody+"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()
	st, err := New("claude", srv.URL, "k", nil).ChatStream(context.Background(), &schema.ChatRequest{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	types, err := collect(t, st)
	want := []schema.EventType{schema.EventStart, schema.EventText, schema.EventFinish, schema.EventUsage}
	if err != nil || !reflect.DeepEqual(types, want) {
		t.Fatalf("events %v, %v", types, err)
	}
}

func TestChatStreamCutAndError(t *testing.T) {
	for name, body := range map[string]string{
		"no message_stop": streamBody,
		"error event":     streamBody + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
			defer srv.Close()
			st, err := New("claude", srv.URL, "k", nil).ChatStream(context.Background(), &schema.ChatRequest{Model: "m"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := collect(t, st); err == nil {
				t.Fatal("stream ended cleanly")
			}
		})
	}
}

func TestEmbedUnsupported(t *testing.T) {
	if _, err := New("claude", "", "k", nil).Embed(context.Background(), &schema.EmbedRequest{}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

// The checks refuse exactly what Chat, ChatStream and Embed refuse before sending, so the
// gateway can trust them to skip a full target.
func TestChecksMatchCalls(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	a := New("claude", srv.URL, "k", nil)
	ctx := context.Background()
	image := func(role string, img schema.Image) []schema.Message {
		return []schema.Message{{Role: role, Content: []schema.Part{{Type: schema.PartImage, Image: &img}}}}
	}
	for _, tt := range []struct {
		name    string
		req     *schema.ChatRequest
		refused bool
	}{
		{name: "text", req: &schema.ChatRequest{Model: "claude-x", Messages: []schema.Message{{Role: "user", Content: schema.Text("hi")}}}},
		{name: "image at a URL", req: &schema.ChatRequest{Model: "claude-x", Messages: image("user", schema.Image{URL: "https://example.com/a.png"})}},
		{name: "image type", refused: true, req: &schema.ChatRequest{Model: "claude-x", Messages: image("user", schema.Image{MediaType: "image/heic", Data: "aGk="})}},
		{name: "image outside a user message", refused: true, req: &schema.ChatRequest{Model: "claude-x", Messages: image("assistant", schema.Image{MediaType: "image/png", Data: "aGk="})}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := calls.Load()
			checkErr := a.CheckChat(tt.req)
			if errors.Is(checkErr, provider.ErrUnsupported) != tt.refused || checkErr != nil && !tt.refused {
				t.Fatalf("check err = %v, want refused %v", checkErr, tt.refused)
			}
			_, callErr := a.Chat(ctx, tt.req)
			st, streamErr := a.ChatStream(ctx, tt.req)
			if st != nil {
				_ = st.Close()
			}
			for _, err := range []error{callErr, streamErr} {
				if errors.Is(err, provider.ErrUnsupported) != tt.refused {
					t.Fatalf("call err = %v, want refused %v", err, tt.refused)
				}
			}
			if sent := calls.Load() != before; sent == tt.refused {
				t.Fatalf("sent %v, refused %v", sent, tt.refused)
			}
		})
	}
	if err := a.CheckEmbed(&schema.EmbedRequest{Model: "claude-x"}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("CheckEmbed err = %v", err)
	}
}

func TestSkipsImagesItCannotCarry(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	a := New("claude", srv.URL, "k", nil)
	ctx := context.Background()
	req := &schema.ChatRequest{Model: "claude-x", Messages: []schema.Message{{Role: "user", Content: []schema.Part{
		{Type: schema.PartImage, Image: &schema.Image{MediaType: "image/heic", Data: "aGk="}},
	}}}}
	var ce *schema.ContentError
	if _, err := a.Chat(ctx, req); !errors.Is(err, provider.ErrUnsupported) || !errors.As(err, &ce) {
		t.Fatalf("Chat err = %v", err)
	}
	if _, err := a.ChatStream(ctx, req); !errors.Is(err, provider.ErrUnsupported) || !errors.As(err, &ce) {
		t.Fatalf("ChatStream err = %v", err)
	}
	if called {
		t.Fatal("a request Anthropic cannot carry reached the upstream")
	}
}
