package openai

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"unicode/utf8"

	"github.com/raven-clown/transponder/internal/schema"
)

// EncodeOptions adjust the request for one kind of server.
type EncodeOptions struct {
	// MaxCompletionTokens sends the limit as max_completion_tokens, which OpenAI's reasoning
	// models require, instead of max_tokens, which other compatible servers know.
	MaxCompletionTokens bool
	// OmitTopK leaves out top_k, which OpenAI's own API refuses and other compatible servers
	// know.
	OmitTopK bool
}

// EncodeChatRequest renders a canonical request in the OpenAI wire format. A streamed request
// asks for usage at the end.
func EncodeChatRequest(req *schema.ChatRequest) ([]byte, error) {
	return EncodeChatRequestWith(req, EncodeOptions{})
}

// EncodeChatRequestWith is EncodeChatRequest with options.
func EncodeChatRequestWith(req *schema.ChatRequest, o EncodeOptions) ([]byte, error) {
	w := wireRequest{Model: req.Model, MaxTokens: req.MaxTokens, Temperature: req.Temperature, TopP: req.TopP, TopK: req.TopK, Stream: req.Stream}
	if o.MaxCompletionTokens {
		w.MaxTokens, w.MaxCompletionTokens = nil, req.MaxTokens
	}
	if o.OmitTopK {
		w.TopK = nil
	}
	if req.Stream {
		w.StreamOptions = &wireStreamOptions{IncludeUsage: true}
	}
	for _, m := range req.Messages {
		wm := wireMessage{Role: m.Role, ToolCallID: upstreamID(m.ToolCallID)}
		if len(m.ToolCalls) > 0 {
			wm.ToolCalls = encodeToolCalls(m.ToolCalls)
			for i := range wm.ToolCalls {
				wm.ToolCalls[i].ID = upstreamID(wm.ToolCalls[i].ID)
			}
		}
		content, err := encodeContent(m)
		if err != nil {
			return nil, err
		}
		wm.Content = content
		w.Messages = append(w.Messages, wm)
	}
	for _, t := range req.Tools {
		w.Tools = append(w.Tools, wireTool{Type: "function", Function: wireFunction{Name: t.Name, Description: t.Description, Parameters: t.Parameters}})
	}
	if len(req.Stop) > 0 {
		stop, err := json.Marshal(req.Stop)
		if err != nil {
			return nil, err
		}
		w.Stop = stop
	}
	if tc := req.ToolChoice; tc != nil {
		var v any = tc.Mode
		if tc.Mode == schema.ToolChoiceTool {
			v = struct {
				Type     string `json:"type"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			}{Type: "function", Function: struct {
				Name string `json:"name"`
			}{tc.Name}}
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		w.ToolChoice = b
	}
	return json.Marshal(w)
}

type wireResponseIn struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			ToolCalls []wireToolCall  `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *wireUsageIn `json:"usage"`
}

// DecodeChatResponse reads an OpenAI chat completion into canonical form, from its first choice.
func DecodeChatResponse(body []byte) (*schema.ChatResponse, error) {
	var w wireResponseIn
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, fmt.Errorf("openai: decoding the response: %w", err)
	}
	if len(w.Choices) == 0 {
		return nil, errors.New("openai: the response has no choices")
	}
	ch := w.Choices[0]
	content, err := messageText(ch.Message.Content)
	if err != nil {
		return nil, err
	}
	resp := &schema.ChatResponse{ID: w.ID, Model: w.Model, FinishReason: ch.FinishReason,
		Message: schema.Message{Role: ch.Message.Role, Content: schema.Text(content)}}
	if resp.Message.Role == "" {
		resp.Message.Role = schema.RoleAssistant
	}
	for _, tc := range ch.Message.ToolCalls {
		resp.Message.ToolCalls = append(resp.Message.ToolCalls, schema.ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
	}
	if w.Usage != nil {
		resp.Usage = w.Usage.canonical()
	}
	return resp, nil
}

// ChunkDecoder turns the chunks of one OpenAI stream into canonical events.
type ChunkDecoder struct {
	started bool
	seen    map[int]bool
	byID    map[string]int
	last    int // the call a delta with neither index nor id continues
	next    int // the index a new call without one gets
}

// toolIndex places a streamed tool call. Most servers number calls with index; some leave it
// out, so a new id starts the next call and a delta with neither continues the last one.
func (d *ChunkDecoder) toolIndex(tc wireToolCall) int {
	if d.byID == nil {
		d.byID = map[string]int{}
	}
	i := d.last
	switch {
	case tc.Index != nil:
		i = *tc.Index
	case tc.ID != "":
		if j, ok := d.byID[tc.ID]; ok {
			i = j
		} else {
			i = d.next
		}
	}
	if _, ok := d.byID[tc.ID]; tc.ID != "" && !ok {
		d.byID[tc.ID] = i
	}
	d.last, d.next = i, max(d.next, i+1)
	return i
}

// chunkContent is a streamed delta.content. A plain string, the common case on the stream
// path, is read without a second decode; a list of parts goes through messageText.
type chunkContent string

func (c *chunkContent) UnmarshalJSON(raw []byte) error {
	if len(raw) >= 2 && raw[0] == '"' {
		body := raw[1 : len(raw)-1]
		if bytes.IndexByte(body, '\\') < 0 && utf8.Valid(body) {
			*c = chunkContent(body)
			return nil
		}
	}
	s, err := messageText(raw)
	*c = chunkContent(s)
	return err
}

type wireChunkIn struct {
	Choices []struct {
		Delta struct {
			Content   chunkContent   `json:"content"`
			ToolCalls []wireToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *wireUsageIn `json:"usage"`
}

// Events returns the canonical events in one chunk.
func (d *ChunkDecoder) Events(data []byte) ([]schema.Event, error) {
	var c wireChunkIn
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("openai: decoding a stream chunk: %w", err)
	}
	var out []schema.Event
	if !d.started {
		d.started = true
		out = append(out, schema.Event{Type: schema.EventStart})
	}
	for _, ch := range c.Choices {
		if ch.Delta.Content != "" {
			out = append(out, schema.Event{Type: schema.EventText, Text: string(ch.Delta.Content)})
		}
		for _, tc := range ch.Delta.ToolCalls {
			i := d.toolIndex(tc)
			if (tc.ID != "" || tc.Function.Name != "") && !d.seen[i] {
				if d.seen == nil {
					d.seen = map[int]bool{}
				}
				d.seen[i] = true
				out = append(out, schema.Event{Type: schema.EventToolStart, ToolIndex: i, ToolID: tc.ID, ToolName: tc.Function.Name})
			}
			if tc.Function.Arguments != "" {
				out = append(out, schema.Event{Type: schema.EventToolDelta, ToolIndex: i, ToolArgs: tc.Function.Arguments})
			}
		}
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			out = append(out, schema.Event{Type: schema.EventFinish, FinishReason: *ch.FinishReason})
		}
	}
	if c.Usage != nil {
		u := c.Usage.canonical()
		out = append(out, schema.Event{Type: schema.EventUsage, Usage: &u})
	}
	return out, nil
}

// EncodeEmbedRequest renders an embeddings request.
func EncodeEmbedRequest(req *schema.EmbedRequest) ([]byte, error) {
	return json.Marshal(struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}{req.Model, req.Input})
}

// DecodeEmbedResponse reads an embeddings response, putting the vectors in input order.
func DecodeEmbedResponse(body []byte) (*schema.EmbedResponse, error) {
	var w struct {
		Model string `json:"model"`
		Data  []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage *wireUsageIn `json:"usage"`
	}
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, fmt.Errorf("openai: decoding the embeddings: %w", err)
	}
	sort.SliceStable(w.Data, func(i, j int) bool { return w.Data[i].Index < w.Data[j].Index })
	resp := &schema.EmbedResponse{Model: w.Model}
	for _, d := range w.Data {
		resp.Vectors = append(resp.Vectors, d.Embedding)
	}
	if w.Usage != nil {
		resp.Usage = w.Usage.canonical()
	}
	return resp, nil
}

// maxToolCallID is the longest tool call id OpenAI accepts.
const maxToolCallID = 40

// upstreamID shortens a tool call id made by another provider, such as Gemini's, which carries a
// signature, to one OpenAI accepts. The same id always gets the same short form, so a call and
// its result still match.
func upstreamID(id string) string {
	if len(id) <= maxToolCallID {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "call_" + hex.EncodeToString(sum[:16])
}

// ShortenToolCallIDs rewrites the tool call ids of a raw chat request that are too long for
// OpenAI, the same way EncodeChatRequest does. A body with none comes back untouched.
func ShortenToolCallIDs(body []byte) []byte {
	// Most calls carry no tool call at all. A key can only hide from this check written with
	// \u escapes, so a body with any of those is still read in full.
	if !bytes.Contains(body, []byte("tool_call")) && !bytes.Contains(body, []byte(`\u`)) {
		return body
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return body
	}
	var msgs []map[string]json.RawMessage
	if json.Unmarshal(top["messages"], &msgs) != nil {
		return body
	}
	changed := false
	short := func(raw json.RawMessage) (json.RawMessage, bool) {
		var id string
		if json.Unmarshal(raw, &id) != nil || len(id) <= maxToolCallID {
			return raw, false
		}
		b, _ := json.Marshal(upstreamID(id))
		return b, true
	}
	for _, m := range msgs {
		if raw, ok := m["tool_call_id"]; ok {
			if id, did := short(raw); did {
				m["tool_call_id"], changed = id, true
			}
		}
		var calls []map[string]json.RawMessage
		if json.Unmarshal(m["tool_calls"], &calls) != nil {
			continue
		}
		edited := false
		for _, call := range calls {
			if id, did := short(call["id"]); did {
				call["id"], edited = id, true
			}
		}
		if edited {
			if b, err := json.Marshal(calls); err == nil {
				m["tool_calls"], changed = b, true
			}
		}
	}
	if !changed {
		return body
	}
	b, err := json.Marshal(msgs)
	if err != nil {
		return body
	}
	top["messages"] = b
	out, err := json.Marshal(top)
	if err != nil {
		return body
	}
	return out
}
