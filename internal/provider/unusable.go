package provider

import (
	"context"
	"net/http"

	"github.com/raven-clown/transponder/internal/schema"
)

// Unusable wraps p so that every call fails with err before reaching the backend, for a
// provider whose config could only be loaded in part. The error is retryable, so a route
// moves on to its next target instead of the whole config failing to load. The result is
// Native only when p is, so it is picked for the same calls as p was.
func Unusable(p Provider, err error) Provider {
	u := unusable{Provider: p, err: &Error{Provider: p.Name(), Retryable: true, Err: err}}
	if _, ok := p.(Native); ok {
		return unusableNative{u}
	}
	return u
}

type unusable struct {
	Provider
	err *Error
}

func (u unusable) Chat(context.Context, *schema.ChatRequest) (*schema.ChatResponse, error) {
	return nil, u.err
}

func (u unusable) ChatStream(context.Context, *schema.ChatRequest) (schema.Stream, error) {
	return nil, u.err
}

func (u unusable) Embed(context.Context, *schema.EmbedRequest) (*schema.EmbedResponse, error) {
	return nil, u.err
}

type unusableNative struct{ unusable }

func (u unusableNative) Native(context.Context, *NativeCall) (*http.Response, error) {
	return nil, u.err
}
