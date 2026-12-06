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
		err = check(c.body, t, "openai", openai.ParseChatRequest, checkChat)
	case "messages":
		err = check(c.body, t, "anthropic", anthropic.DecodeRequest, checkChat)
	case "embeddings":
		err = check(c.body, t, "openai", openai.ParseEmbedRequest, checkEmbed)
	}
	var ae *attemptError
	if errors.As(err, &ae) && ae.input {
		return ae
	}
	return nil
}

// check reads the request from body with parse, as the attempt on t would when t does not
// speak dialect, and has run convert it with t's adapter. A body the gateway cannot read into
// the canonical request is refused by every such target, whatever its adapter.
func check[R any](body []byte, t router.Resolved, dialect string, parse func([]byte) (R, error), run func(provider.Checker, R, string) error) error {
	if _, native := nativeOf(t.Provider, dialect); native {
		return nil
	}
	req, err := parse(body)
	if err != nil {
		return badInput(err)
	}
	ck, ok := t.Provider.(provider.Checker)
	if !ok {
		return nil
	}
	if err := run(ck, req, t.Model); err != nil {
		return failed(err, false)
	}
	return nil
}

func checkChat(ck provider.Checker, req *schema.ChatRequest, model string) error {
	req.Model = model
	return ck.CheckChat(req)
}

func checkEmbed(ck provider.Checker, req *schema.EmbedRequest, model string) error {
	req.Model = model
	return ck.CheckEmbed(req)
}
