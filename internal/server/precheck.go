package server

import (
	"errors"

	"github.com/raven-clown/transponder/internal/dialect/anthropic"
	"github.com/raven-clown/transponder/internal/dialect/openai"
	"github.com/raven-clown/transponder/internal/provider"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/schema"
)

// precheck converts the call's request for the full target t as its attempt would, without
// sending it, and returns the refusal t's adapter would give. It runs only for a full target:
// a free one finds the refusal in its attempt, with no second conversion, so a call that gets
// a slot pays nothing for it. Any error other than a refusal is left for the attempt to find,
// and the call still waits for the slot.
func precheck(c *call, t router.Resolved) *attemptError {
	var err error
	switch c.rec.Endpoint {
	case "chat.completions":
		err = check(c, t, "openai", openai.ParseChatRequest, checkChat)
	case "messages":
		err = check(c, t, "anthropic", anthropic.DecodeRequest, checkChat)
	case "embeddings":
		err = check(c, t, "openai", openai.ParseEmbedRequest, checkEmbed)
	}
	var ae *attemptError
	if errors.As(err, &ae) && ae.input {
		return ae
	}
	return nil
}

// parsed is the canonical request read from a call's body, or the error reading it gave.
type parsed struct {
	req any
	err error
}

// check reads the request from the body with parse, as the attempt on t would when t does
// not speak dialect, and has run convert it with t's adapter. The body is read once per call,
// however many targets are full. A body the gateway cannot read into the canonical request is
// refused by every such target, whatever its adapter.
func check[R any](c *call, t router.Resolved, dialect string, parse func([]byte) (R, error), run func(provider.Checker, R, string) error) error {
	if _, native := nativeOf(t.Provider, dialect); native {
		return nil
	}
	if c.checked == nil {
		req, err := parse(c.body)
		c.checked = &parsed{req: req, err: err}
	}
	if c.checked.err != nil {
		return badInput(c.checked.err)
	}
	ck, ok := t.Provider.(provider.Checker)
	if !ok {
		return nil
	}
	if err := run(ck, c.checked.req.(R), t.Model); err != nil {
		return failed(err, false)
	}
	return nil
}

// checkChat checks req as it goes to model, leaving the shared request as it was.
func checkChat(ck provider.Checker, req *schema.ChatRequest, model string) error {
	r := *req
	r.Model = model
	return ck.CheckChat(&r)
}

// checkEmbed checks req as it goes to model, leaving the shared request as it was.
func checkEmbed(ck provider.Checker, req *openai.EmbedCall, model string) error {
	r := req.EmbedRequest
	r.Model = model
	return ck.CheckEmbed(&r)
}
