package provider

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/raven-clown/transponder/internal/schema"
)

// called is a provider that records whether any call reached it.
type called struct{ n int }

func (c *called) Name() string    { return "cf" }
func (c *called) Dialect() string { return "openai" }
func (c *called) Chat(context.Context, *schema.ChatRequest) (*schema.ChatResponse, error) {
	c.n++
	return &schema.ChatResponse{}, nil
}
func (c *called) ChatStream(context.Context, *schema.ChatRequest) (schema.Stream, error) {
	c.n++
	return nil, nil
}
func (c *called) Embed(context.Context, *schema.EmbedRequest) (*schema.EmbedResponse, error) {
	c.n++
	return &schema.EmbedResponse{}, nil
}
func (c *called) Native(context.Context, *NativeCall) (*http.Response, error) {
	c.n++
	return &http.Response{}, nil
}

func TestUnusable(t *testing.T) {
	cause := errors.New(`header "X-Key" does not open`)
	inner := &called{}
	p := Unusable(inner, cause)
	if p.Name() != "cf" || p.Dialect() != "openai" {
		t.Fatalf("name %q dialect %q", p.Name(), p.Dialect())
	}
	n, ok := p.(Native)
	if !ok {
		t.Fatal("not Native, so a passthrough call would not fail over like the others")
	}
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		call func() error
	}{
		{"chat", func() error { _, err := p.Chat(ctx, &schema.ChatRequest{}); return err }},
		{"chat stream", func() error { _, err := p.ChatStream(ctx, &schema.ChatRequest{}); return err }},
		{"embed", func() error { _, err := p.Embed(ctx, &schema.EmbedRequest{}); return err }},
		{"native", func() error {
			resp, err := n.Native(ctx, &NativeCall{})
			if resp != nil {
				_ = resp.Body.Close()
			}
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()
			var pe *Error
			if !errors.As(err, &pe) || !pe.Retryable || pe.Provider != "cf" || !errors.Is(err, cause) {
				t.Fatalf("err = %#v; want a retryable *Error for cf wrapping the cause", err)
			}
		})
	}
	if inner.n != 0 {
		t.Fatalf("the backend was called %d times", inner.n)
	}
}

func TestUnusableKeepsTheMethodSet(t *testing.T) {
	// Embedding the interface hides Native, as for a provider without it such as echo.
	var p Provider = struct{ Provider }{&called{}}
	if _, ok := Unusable(p, errors.New("x")).(Native); ok {
		t.Fatal("a wrapped provider without Native claims Native, so a passthrough call would pick it")
	}
	if _, ok := Unusable(&called{}, errors.New("x")).(Native); !ok {
		t.Fatal("a wrapped provider with Native lost it")
	}
}
