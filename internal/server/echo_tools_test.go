package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/raven-clown/transponder/internal/provider/echo"
)

// The echo provider answers "/tool <name> <args>" with a tool call on both endpoints, plain and
// streamed, so an agent's tool loop runs through the gateway without keys.
func TestEchoToolCallThroughTheGateway(t *testing.T) {
	const openaiTools = `"tools":[{"type":"function","function":{"name":"logbook__remember","parameters":{"type":"object","properties":{"content":{"type":"string"}}}}}]`
	const anthropicTools = `"tools":[{"name":"logbook__remember","input_schema":{"type":"object","properties":{"content":{"type":"string"}}}}]`
	const ask = `/tool logbook__remember {\"content\":\"buy milk\"}`

	t.Run("chat completions", func(t *testing.T) {
		e := setup(t, echo.New("echo"))
		res := e.post(t, `{"model":"m","messages":[{"role":"user","content":"`+ask+`"}],`+openaiTools+`}`)
		var body struct {
			Choices []struct {
				Message struct {
					Content   *string `json:"content"`
					ToolCalls []struct {
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(res.body, &body); err != nil || res.status != http.StatusOK || len(body.Choices) != 1 {
			t.Fatalf("status %d: %s", res.status, res.body)
		}
		c := body.Choices[0]
		if c.FinishReason != "tool_calls" || len(c.Message.ToolCalls) != 1 || c.Message.ToolCalls[0].Type != "function" ||
			c.Message.ToolCalls[0].Function.Name != "logbook__remember" || c.Message.ToolCalls[0].Function.Arguments != `{"content":"buy milk"}` {
			t.Fatalf("body %s", res.body)
		}
	})

	t.Run("chat completions streamed", func(t *testing.T) {
		e := setup(t, echo.New("echo"))
		res := e.post(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"`+ask+`"}],`+openaiTools+`}`)
		b := string(res.body)
		for _, want := range []string{`"tool_calls":[{"index":0,"id":"call_`, `"name":"logbook__remember"`, `"arguments":"{\"content\":\"buy milk\"}"`, `"finish_reason":"tool_calls"`, "data: [DONE]"} {
			if !strings.Contains(b, want) {
				t.Fatalf("missing %q in\n%s", want, b)
			}
		}
	})

	t.Run("messages", func(t *testing.T) {
		e := setup(t, echo.New("echo"))
		res := e.messages(t, nil, `{"model":"m","max_tokens":100,"messages":[{"role":"user","content":"`+ask+`"}],`+anthropicTools+`}`)
		var body struct {
			StopReason string `json:"stop_reason"`
			Content    []struct {
				Type  string          `json:"type"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		}
		if err := json.Unmarshal(res.body, &body); err != nil || res.status != http.StatusOK {
			t.Fatalf("status %d: %s", res.status, res.body)
		}
		if body.StopReason != "tool_use" || len(body.Content) != 1 || body.Content[0].Type != "tool_use" ||
			body.Content[0].Name != "logbook__remember" || string(body.Content[0].Input) != `{"content":"buy milk"}` || body.Content[0].ID == "" {
			t.Fatalf("body %s", res.body)
		}
	})

	t.Run("messages streamed", func(t *testing.T) {
		e := setup(t, echo.New("echo"))
		res := e.messages(t, nil, `{"model":"m","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"`+ask+`"}],`+anthropicTools+`}`)
		b := string(res.body)
		for _, want := range []string{`"type":"tool_use"`, `"name":"logbook__remember"`, `"input_json_delta"`, `"stop_reason":"tool_use"`, "event: message_stop\n"} {
			if !strings.Contains(b, want) {
				t.Fatalf("missing %q in\n%s", want, b)
			}
		}
	})

	t.Run("the tool result ends the loop", func(t *testing.T) {
		e := setup(t, echo.New("echo"))
		res := e.messages(t, nil, `{"model":"m","max_tokens":100,"messages":[
			{"role":"user","content":"`+ask+`"},
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"logbook__remember","input":{"content":"buy milk"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"saved note 42"}]}],`+anthropicTools+`}`)
		var body struct {
			StopReason string `json:"stop_reason"`
			Content    []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(res.body, &body); err != nil || res.status != http.StatusOK {
			t.Fatalf("status %d: %s", res.status, res.body)
		}
		if body.StopReason != "end_turn" || len(body.Content) != 1 || body.Content[0].Text != "echo: saved note 42" {
			t.Fatalf("body %s", res.body)
		}
	})
}
