package gemini

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/raven-clown/transponder/internal/provider"
	"github.com/raven-clown/transponder/internal/schema"
)

func fake(t *testing.T, wantPath, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != wantPath || r.Header.Get("X-Goog-Api-Key") != "gk" {
			t.Errorf("request %s, key %q", r.URL.RequestURI(), r.Header.Get("X-Goog-Api-Key"))
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDefaults(t *testing.T) {
	a := New("g", "", "gk", nil)
	if a.BaseURL() != "https://generativelanguage.googleapis.com/v1beta" || a.Dialect() != "gemini" || a.Name() != "g" {
		t.Fatalf("adapter %q %q", a.BaseURL(), a.Dialect())
	}
}

func TestChat(t *testing.T) {
	srv := fake(t, "/models/gemini-2.5-flash:generateContent", `{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`)
	resp, err := New("g", srv.URL, "gk", nil).Chat(context.Background(), &schema.ChatRequest{Model: "gemini-2.5-flash", Messages: []schema.Message{{Role: "user", Content: schema.Text("x")}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Text() != "hi" || resp.Model != "gemini-2.5-flash" || resp.Usage.InputTokens != 3 {
		t.Fatalf("resp %+v", resp)
	}
}

func TestChatStream(t *testing.T) {
	// A finished stream may end with a line that holds no event, such as a comment.
	for _, tail := range []string{"", ": done"} {
		srv := fake(t, "/models/m:streamGenerateContent?alt=sse",
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}]}\r\n\r\n"+
				"data: {\"candidates\":[{\"content\":{\"parts\":[]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":3}}\r\n\r\n"+tail)
		st, err := New("g", srv.URL, "gk", nil).ChatStream(context.Background(), &schema.ChatRequest{Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for {
			_, err := st.Recv()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("tail %q: %v", tail, err)
			}
			n++
		}
		_ = st.Close()
		if n != 4 {
			t.Fatalf("tail %q: %d events", tail, n)
		}
	}
}

func TestChatStreamCut(t *testing.T) {
	srv := fake(t, "/models/m:streamGenerateContent?alt=sse", "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}]}\n\n")
	st, err := New("g", srv.URL, "gk", nil).ChatStream(context.Background(), &schema.ChatRequest{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	for {
		_, err := st.Recv()
		if err == nil {
			continue
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("err = %v", err)
		}
		return
	}
}

func TestEmbedDimensions(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = w.Write([]byte(`{"embeddings":[{"values":[0.5]}]}`))
	}))
	defer srv.Close()
	if _, err := New("g", srv.URL, "gk", nil).Embed(context.Background(), &schema.EmbedRequest{Model: "gemini-embedding-001", Input: []string{"a"}, Dimensions: 128}); err != nil {
		t.Fatal(err)
	}
	if want := `"outputDimensionality":128`; !strings.Contains(body, want) {
		t.Fatalf("body %s lacks %s", body, want)
	}
}

func TestEmbed(t *testing.T) {
	srv := fake(t, "/models/gemini-embedding-001:batchEmbedContents", `{"embeddings":[{"values":[0.5]}]}`)
	resp, err := New("g", srv.URL, "gk", nil).Embed(context.Background(), &schema.EmbedRequest{Model: "gemini-embedding-001", Input: []string{"abcd"}})
	if err != nil || len(resp.Vectors) != 1 || resp.Usage.InputTokens != 1 {
		t.Fatalf("resp %+v %v", resp, err)
	}
}

func TestErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }))
	defer srv.Close()
	a := New("g", srv.URL, "gk", nil)
	ctx := context.Background()
	var pe *provider.Error
	if _, err := a.Chat(ctx, &schema.ChatRequest{Model: "m"}); !errors.As(err, &pe) || pe.Status != 429 {
		t.Fatalf("Chat err = %v", err)
	}
	if _, err := a.ChatStream(ctx, &schema.ChatRequest{Model: "m"}); !errors.As(err, &pe) {
		t.Fatalf("ChatStream err = %v", err)
	}
	if _, err := a.Embed(ctx, &schema.EmbedRequest{Model: "m"}); !errors.As(err, &pe) {
		t.Fatalf("Embed err = %v", err)
	}
}

func TestRejectsUnsafeModelNames(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	a := New("g", srv.URL, "gk", nil)
	ctx := context.Background()
	bad := "x:batchEmbedContents?"
	if _, err := a.Chat(ctx, &schema.ChatRequest{Model: bad}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("Chat err = %v", err)
	}
	if _, err := a.ChatStream(ctx, &schema.ChatRequest{Model: "../files"}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("ChatStream err = %v", err)
	}
	if _, err := a.Embed(ctx, &schema.EmbedRequest{Model: "a/b"}); !errors.Is(err, provider.ErrUnsupported) {
		t.Fatalf("Embed err = %v", err)
	}
	if called {
		t.Fatal("an unsafe model name reached the upstream")
	}
}

// The checks refuse exactly what Chat, ChatStream and Embed refuse before sending, so the
// gateway can trust them to skip a full target.
func TestChecksMatchCalls(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],"embeddings":[{"values":[1]}]}`)
	}))
	defer srv.Close()
	a := New("g", srv.URL, "gk", nil)
	ctx := context.Background()
	user := func(parts ...schema.Part) []schema.Message { return []schema.Message{{Role: "user", Content: parts}} }
	for _, tt := range []struct {
		name    string
		chat    *schema.ChatRequest
		embed   *schema.EmbedRequest
		refused bool
	}{
		{name: "text", chat: &schema.ChatRequest{Model: "gemini-2.5-flash", Messages: user(schema.Part{Type: schema.PartText, Text: "hi"})}},
		{name: "inline image", chat: &schema.ChatRequest{Model: "gemini-2.5-flash", Messages: user(schema.Part{Type: schema.PartImage, Image: &schema.Image{MediaType: "image/png", Data: "aGk="}})}},
		{name: "image at a URL", refused: true, chat: &schema.ChatRequest{Model: "gemini-2.5-flash", Messages: user(schema.Part{Type: schema.PartImage, Image: &schema.Image{URL: "https://example.com/a.png"}})}},
		{name: "image type", refused: true, chat: &schema.ChatRequest{Model: "gemini-2.5-flash", Messages: user(schema.Part{Type: schema.PartImage, Image: &schema.Image{MediaType: "image/gif", Data: "aGk="}})}},
		{name: "unsafe chat model", refused: true, chat: &schema.ChatRequest{Model: "../files"}},
		{name: "embeddings", embed: &schema.EmbedRequest{Model: "text-embedding-004", Input: []string{"hi"}}},
		{name: "unsafe embeddings model", refused: true, embed: &schema.EmbedRequest{Model: "a/b", Input: []string{"hi"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := calls.Load()
			var checkErr, callErr, streamErr error
			if tt.chat != nil {
				checkErr = a.CheckChat(tt.chat)
				_, callErr = a.Chat(ctx, tt.chat)
				if st, err := a.ChatStream(ctx, tt.chat); err != nil {
					streamErr = err
				} else {
					_ = st.Close()
				}
			} else {
				checkErr = a.CheckEmbed(tt.embed)
				_, callErr = a.Embed(ctx, tt.embed)
				streamErr = callErr
			}
			if errors.Is(checkErr, provider.ErrUnsupported) != tt.refused || checkErr != nil && !tt.refused {
				t.Fatalf("check err = %v, want refused %v", checkErr, tt.refused)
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
}

func TestSkipsImagesItCannotCarry(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	a := New("g", srv.URL, "gk", nil)
	ctx := context.Background()
	req := &schema.ChatRequest{Model: "gemini-2.5-flash", Messages: []schema.Message{{Role: "user", Content: []schema.Part{
		{Type: schema.PartText, Text: "what is this?"},
		{Type: schema.PartImage, Image: &schema.Image{URL: "https://example.com/a.png"}},
	}}}}
	var ce *schema.ContentError
	if _, err := a.Chat(ctx, req); !errors.Is(err, provider.ErrUnsupported) || !errors.As(err, &ce) {
		t.Fatalf("Chat err = %v", err)
	}
	if _, err := a.ChatStream(ctx, req); !errors.Is(err, provider.ErrUnsupported) || !errors.As(err, &ce) {
		t.Fatalf("ChatStream err = %v", err)
	}
	if called {
		t.Fatal("a request Gemini cannot carry reached the upstream")
	}
}
