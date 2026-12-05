// Package echo is a provider that answers without calling anyone, for tests and demos.
package echo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/raven-clown/transponder/internal/provider"
	"github.com/raven-clown/transponder/internal/schema"
)

// Echo repeats the last user message back.
type Echo struct {
	name string
}

var _ provider.Provider = (*Echo)(nil)

// New returns an echo provider called name.
func New(name string) *Echo {
	return &Echo{name: name}
}

// Name returns the configured name.
func (e *Echo) Name() string { return e.name }

// Dialect returns "none": echo has no native wire format.
func (e *Echo) Dialect() string { return "none" }

// toolCommand starts a user message that asks echo for a tool call.
const toolCommand = "/tool"

// Chat replies with "echo: " and the text of the last user message, or of the last message
// when it is a tool result, so an agent's tool loop ends. Images are not echoed. When the
// request offers tools and the last message is "/tool <name> <json object>" naming one of
// them, or tool_choice forces a call, it answers with a tool call instead, so a tool loop
// can be tested without keys.
func (e *Echo) Chat(_ context.Context, req *schema.ChatRequest) (*schema.ChatResponse, error) {
	var input int64
	last := ""
	for _, m := range req.Messages {
		text := m.Text()
		input += tokens(text)
		if m.Role == schema.RoleUser {
			last = text
		}
	}
	if n := len(req.Messages); n > 0 {
		switch m := req.Messages[n-1]; m.Role {
		case schema.RoleTool:
			last = m.Text()
		case schema.RoleUser:
			if call, ok := toolCall(req, last); ok {
				return &schema.ChatResponse{
					ID:           newID("echo-"),
					Model:        req.Model,
					Message:      schema.Message{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{call}},
					FinishReason: schema.FinishToolCalls,
					Usage:        schema.Usage{InputTokens: input, OutputTokens: tokens(call.Name + call.Arguments)},
				}, nil
			}
		}
	}
	reply := "echo: " + last
	return &schema.ChatResponse{
		ID:           newID("echo-"),
		Model:        req.Model,
		Message:      schema.Message{Role: schema.RoleAssistant, Content: schema.Text(reply)},
		FinishReason: schema.FinishStop,
		Usage:        schema.Usage{InputTokens: input, OutputTokens: tokens(reply)},
	}, nil
}

// toolCall decides whether echo answers with a tool call. A tool_choice that forces a call is
// kept as a real provider keeps it: a forced tool, if offered, is always the one called, and "required"
// calls the first offered tool when the message names none. The arguments come from the
// message when it names that tool, else they are {}.
func toolCall(req *schema.ChatRequest, text string) (schema.ToolCall, bool) {
	if len(req.Tools) == 0 {
		return schema.ToolCall{}, false
	}
	call, asked := parseToolCommand(req.Tools, text)
	mode, forced := "", ""
	if req.ToolChoice != nil {
		mode, forced = req.ToolChoice.Mode, req.ToolChoice.Name
	}
	switch {
	case mode == schema.ToolChoiceNone:
		return schema.ToolCall{}, false
	case mode == schema.ToolChoiceTool && forced != "":
		// Never call a tool the request did not offer, however it was forced.
		if !slices.ContainsFunc(req.Tools, func(t schema.Tool) bool { return t.Name == forced }) {
			return schema.ToolCall{}, false
		}
		if !asked || call.Name != forced {
			call = schema.ToolCall{Name: forced, Arguments: "{}"}
		}
	case mode == schema.ToolChoiceRequired && !asked:
		call = schema.ToolCall{Name: req.Tools[0].Name, Arguments: "{}"}
	case !asked:
		return schema.ToolCall{}, false
	}
	call.ID = newID("call_")
	return call, true
}

// parseToolCommand reads text as "/tool <name> [<json object>]". It gives a call only when
// name is one of tools and the arguments are a JSON object, so anything else is echoed as
// text, as before.
func parseToolCommand(tools []schema.Tool, text string) (schema.ToolCall, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(text), toolCommand)
	// Any whitespace separates, so a command written over several lines still works.
	if !ok || rest == "" || !unicode.IsSpace(rune(rest[0])) {
		return schema.ToolCall{}, false
	}
	name, args := strings.TrimSpace(rest), ""
	if i := strings.IndexFunc(name, unicode.IsSpace); i >= 0 {
		name, args = name[:i], name[i:]
	}
	if !slices.ContainsFunc(tools, func(t schema.Tool) bool { return t.Name == name }) {
		return schema.ToolCall{}, false
	}
	args = strings.TrimSpace(args)
	if args == "" {
		args = "{}"
	}
	var obj map[string]any
	if json.Unmarshal([]byte(args), &obj) != nil || obj == nil {
		return schema.ToolCall{}, false
	}
	return schema.ToolCall{Name: name, Arguments: args}, true
}

func newID(prefix string) string {
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	return prefix + hex.EncodeToString(id)
}

// ChatStream sends the Chat reply one word at a time, or its tool call as one start and one
// arguments event.
func (e *Echo) ChatStream(ctx context.Context, req *schema.ChatRequest) (schema.Stream, error) {
	resp, err := e.Chat(ctx, req)
	if err != nil {
		return nil, err
	}
	events := []schema.Event{{Type: schema.EventStart}}
	if len(resp.Message.ToolCalls) == 0 {
		for _, w := range words(resp.Message.Text()) {
			events = append(events, schema.Event{Type: schema.EventText, Text: w})
		}
	}
	for i, c := range resp.Message.ToolCalls {
		events = append(events,
			schema.Event{Type: schema.EventToolStart, ToolIndex: i, ToolID: c.ID, ToolName: c.Name},
			schema.Event{Type: schema.EventToolDelta, ToolIndex: i, ToolArgs: c.Arguments})
	}
	u := resp.Usage
	events = append(events,
		schema.Event{Type: schema.EventFinish, FinishReason: resp.FinishReason},
		schema.Event{Type: schema.EventUsage, Usage: &u})
	return &stream{events: events}, nil
}

// words splits s after each run of spaces, so joining the parts gives s back.
func words(s string) []string {
	var out []string
	start := 0
	for i := 1; i < len(s); i++ {
		if s[i-1] == ' ' && s[i] != ' ' {
			out = append(out, s[start:i])
			start = i
		}
	}
	return append(out, s[start:])
}

type stream struct {
	events []schema.Event
}

func (s *stream) Recv() (schema.Event, error) {
	if len(s.events) == 0 {
		return schema.Event{}, io.EOF
	}
	ev := s.events[0]
	s.events = s.events[1:]
	return ev, nil
}

func (s *stream) Close() error { return nil }

// Embed returns an 8-dimension vector per input, taken from its SHA-256.
func (e *Echo) Embed(_ context.Context, req *schema.EmbedRequest) (*schema.EmbedResponse, error) {
	resp := &schema.EmbedResponse{Model: req.Model, Vectors: make([][]float32, len(req.Input))}
	for i, in := range req.Input {
		sum := sha256.Sum256([]byte(in))
		v := make([]float32, 8)
		for j := range v {
			v[j] = float32(sum[j]) / 255
		}
		resp.Vectors[i] = v
		resp.Usage.InputTokens += tokens(in)
	}
	return resp, nil
}

func tokens(s string) int64 {
	return int64((utf8.RuneCountInString(s) + 3) / 4)
}
