package echo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/raven-clown/transponder/internal/schema"
)

func chat(t *testing.T, msgs ...schema.Message) *schema.ChatResponse {
	t.Helper()
	resp, err := New("echo").Chat(context.Background(), &schema.ChatRequest{Model: "m", Messages: msgs})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestEchoReply(t *testing.T) {
	resp := chat(t,
		schema.Message{Role: "system", Content: schema.Text("be brief")},
		schema.Message{Role: "user", Content: schema.Text("hi")},
		schema.Message{Role: "assistant", Content: schema.Text("yo")},
		schema.Message{Role: "user", Content: schema.Text("ping")},
	)
	if resp.Message.Text() != "echo: ping" || resp.Message.Role != "assistant" || resp.FinishReason != "stop" || resp.Model != "m" {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.ID == "" {
		t.Fatal("empty ID")
	}
}

func TestEchoUsage(t *testing.T) {
	u := chat(t, schema.Message{Role: "user", Content: schema.Text("abcdefgh")}).Usage
	if u.InputTokens != 2 || u.OutputTokens != 4 {
		t.Fatalf("usage = %+v, want input 2 output 4", u)
	}
}

func TestEchoUsageCountsRunes(t *testing.T) {
	if u := chat(t, schema.Message{Role: "user", Content: schema.Text("สวัสดี")}).Usage; u.InputTokens != 2 {
		t.Fatalf("input tokens = %d, want 2", u.InputTokens)
	}
}

func TestEchoNoUserMessage(t *testing.T) {
	if got := chat(t, schema.Message{Role: "system", Content: schema.Text("x")}).Message.Text(); got != "echo: " {
		t.Fatalf("content = %q", got)
	}
}

func TestEchoAnswersWithTheTextParts(t *testing.T) {
	resp := chat(t, schema.Message{Role: "user", Content: []schema.Part{
		{Type: schema.PartText, Text: "what is "},
		{Type: schema.PartImage, Image: &schema.Image{MediaType: "image/png", Data: "aGk="}},
		{Type: schema.PartText, Text: "this?"},
	}})
	if got := resp.Message.Text(); got != "echo: what is this?" {
		t.Fatalf("content = %q", got)
	}
	// 13 runes of text; the image adds nothing.
	if resp.Usage.InputTokens != 4 {
		t.Fatalf("input tokens = %d, want 4", resp.Usage.InputTokens)
	}
}

func TestEchoNameAndDialect(t *testing.T) {
	e := New("echo")
	if e.Name() != "echo" || e.Dialect() != "none" {
		t.Fatalf("name %q dialect %q", e.Name(), e.Dialect())
	}
}

func TestEchoStream(t *testing.T) {
	req := &schema.ChatRequest{Model: "m", Messages: []schema.Message{{Role: "user", Content: schema.Text("hello there  friend")}}}
	want, _ := New("echo").Chat(context.Background(), req)
	st, err := New("echo").ChatStream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var types []schema.EventType
	var text strings.Builder
	var usage *schema.Usage
	for {
		ev, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
		text.WriteString(ev.Text)
		if ev.Usage != nil {
			usage = ev.Usage
		}
		if ev.Type == schema.EventFinish && ev.FinishReason != "stop" {
			t.Fatalf("finish reason %q", ev.FinishReason)
		}
	}
	if text.String() != want.Message.Text() {
		t.Fatalf("streamed %q, want %q", text.String(), want.Message.Text())
	}
	if usage == nil || *usage != want.Usage {
		t.Fatalf("usage %+v, want %+v", usage, want.Usage)
	}
	if types[0] != schema.EventStart || types[len(types)-2] != schema.EventFinish || types[len(types)-1] != schema.EventUsage {
		t.Fatalf("event order %v", types)
	}
	for _, ty := range types[1 : len(types)-2] {
		if ty != schema.EventText {
			t.Fatalf("event order %v", types)
		}
	}
	if len(types) < 5 {
		t.Fatalf("reply was not split into words: %v", types)
	}
}

var noteTool = schema.Tool{Name: "logbook__remember", Parameters: json.RawMessage(`{"type":"object","properties":{"content":{"type":"string"}}}`)}

func TestEchoToolCall(t *testing.T) {
	user := func(s string) schema.Message { return schema.Message{Role: schema.RoleUser, Content: schema.Text(s)} }
	for _, tt := range []struct {
		name   string
		msgs   []schema.Message
		tools  []schema.Tool
		choice *schema.ToolChoice
		call   *schema.ToolCall // nil when the answer is text
		text   string
	}{
		{name: "a tool call", msgs: []schema.Message{user(`/tool logbook__remember {"content":"buy milk"}`)}, tools: []schema.Tool{noteTool},
			call: &schema.ToolCall{Name: "logbook__remember", Arguments: `{"content":"buy milk"}`}},
		{name: "no arguments", msgs: []schema.Message{user("/tool logbook__remember")}, tools: []schema.Tool{noteTool},
			call: &schema.ToolCall{Name: "logbook__remember", Arguments: `{}`}},
		{name: "spaces around", msgs: []schema.Message{user("  /tool   logbook__remember   {\"content\": \"x y\"}  ")}, tools: []schema.Tool{noteTool},
			call: &schema.ToolCall{Name: "logbook__remember", Arguments: `{"content": "x y"}`}},
		{name: "one of several tools", msgs: []schema.Message{user(`/tool b {"n":1}`)}, tools: []schema.Tool{{Name: "a"}, {Name: "b"}},
			call: &schema.ToolCall{Name: "b", Arguments: `{"n":1}`}},
		{name: "arguments on the next line", msgs: []schema.Message{user("/tool logbook__remember\n{\"content\":\"x\"}")}, tools: []schema.Tool{noteTool},
			call: &schema.ToolCall{Name: "logbook__remember", Arguments: `{"content":"x"}`}},
		{name: "name on the next line", msgs: []schema.Message{user("/tool\nlogbook__remember\r\n{}")}, tools: []schema.Tool{noteTool},
			call: &schema.ToolCall{Name: "logbook__remember", Arguments: `{}`}},
		{name: "tool choice auto", msgs: []schema.Message{user("/tool logbook__remember {}")}, tools: []schema.Tool{noteTool},
			choice: &schema.ToolChoice{Mode: schema.ToolChoiceAuto}, call: &schema.ToolCall{Name: "logbook__remember", Arguments: `{}`}},
		{name: "forced tool named by the command", msgs: []schema.Message{user(`/tool b {"n":1}`)}, tools: []schema.Tool{{Name: "a"}, {Name: "b"}},
			choice: &schema.ToolChoice{Mode: schema.ToolChoiceTool, Name: "b"}, call: &schema.ToolCall{Name: "b", Arguments: `{"n":1}`}},
		{name: "forced tool, the command names another", msgs: []schema.Message{user(`/tool a {"n":1}`)}, tools: []schema.Tool{{Name: "a"}, {Name: "b"}},
			choice: &schema.ToolChoice{Mode: schema.ToolChoiceTool, Name: "b"}, call: &schema.ToolCall{Name: "b", Arguments: `{}`}},
		{name: "forced tool, a plain message", msgs: []schema.Message{user("save a note")}, tools: []schema.Tool{{Name: "a"}, {Name: "b"}},
			choice: &schema.ToolChoice{Mode: schema.ToolChoiceTool, Name: "b"}, call: &schema.ToolCall{Name: "b", Arguments: `{}`}},
		{name: "required, the command names a tool", msgs: []schema.Message{user(`/tool b {"n":1}`)}, tools: []schema.Tool{{Name: "a"}, {Name: "b"}},
			choice: &schema.ToolChoice{Mode: schema.ToolChoiceRequired}, call: &schema.ToolCall{Name: "b", Arguments: `{"n":1}`}},
		{name: "required, a plain message", msgs: []schema.Message{user("save a note")}, tools: []schema.Tool{{Name: "a"}, {Name: "b"}},
			choice: &schema.ToolChoice{Mode: schema.ToolChoiceRequired}, call: &schema.ToolCall{Name: "a", Arguments: `{}`}},
		{name: "required, the tool result still ends the loop", tools: []schema.Tool{noteTool}, choice: &schema.ToolChoice{Mode: schema.ToolChoiceRequired},
			msgs: []schema.Message{
				user("/tool logbook__remember {}"),
				{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "call_1", Name: "logbook__remember", Arguments: `{}`}}},
				{Role: schema.RoleTool, ToolCallID: "call_1", Content: schema.Text("ok")},
			}, text: "echo: ok"},
		{name: "a tool that is not offered", msgs: []schema.Message{user(`/tool rm_rf {}`)}, tools: []schema.Tool{noteTool},
			text: "echo: /tool rm_rf {}"},
		{name: "forced tool that is not offered", msgs: []schema.Message{user("save a note")}, tools: []schema.Tool{noteTool},
			choice: &schema.ToolChoice{Mode: schema.ToolChoiceTool, Name: "rm_rf"}, text: "echo: save a note"},
		{name: "forced tool that is not offered, the command names an offered one", msgs: []schema.Message{user("/tool logbook__remember {}")},
			tools: []schema.Tool{noteTool}, choice: &schema.ToolChoice{Mode: schema.ToolChoiceTool, Name: "rm_rf"},
			text: "echo: /tool logbook__remember {}"},
		{name: "no tools offered", msgs: []schema.Message{user(`/tool logbook__remember {}`)},
			text: "echo: /tool logbook__remember {}"},
		{name: "tool choice none", msgs: []schema.Message{user(`/tool logbook__remember {}`)}, tools: []schema.Tool{noteTool},
			choice: &schema.ToolChoice{Mode: schema.ToolChoiceNone}, text: "echo: /tool logbook__remember {}"},
		{name: "arguments that are not JSON", msgs: []schema.Message{user(`/tool logbook__remember {content:`)}, tools: []schema.Tool{noteTool},
			text: "echo: /tool logbook__remember {content:"},
		{name: "arguments that are not an object", msgs: []schema.Message{user(`/tool logbook__remember [1]`)}, tools: []schema.Tool{noteTool},
			text: "echo: /tool logbook__remember [1]"},
		{name: "a plain message with tools", msgs: []schema.Message{user("save a note")}, tools: []schema.Tool{noteTool},
			text: "echo: save a note"},
		{name: "a command not at the start", msgs: []schema.Message{user("please /tool logbook__remember {}")}, tools: []schema.Tool{noteTool},
			text: "echo: please /tool logbook__remember {}"},
		{name: "a word that only starts like the command", msgs: []schema.Message{user("/toolbox logbook__remember {}")}, tools: []schema.Tool{noteTool},
			text: "echo: /toolbox logbook__remember {}"},
		{name: "the tool result ends the loop", tools: []schema.Tool{noteTool}, msgs: []schema.Message{
			user(`/tool logbook__remember {"content":"buy milk"}`),
			{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "call_1", Name: "logbook__remember", Arguments: `{"content":"buy milk"}`}}},
			{Role: schema.RoleTool, ToolCallID: "call_1", Content: schema.Text("saved note 42")},
		}, text: "echo: saved note 42"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := &schema.ChatRequest{Model: "m", Messages: tt.msgs, Tools: tt.tools, ToolChoice: tt.choice}
			resp, err := New("echo").Chat(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if tt.call == nil {
				if resp.FinishReason != schema.FinishStop || len(resp.Message.ToolCalls) != 0 || resp.Message.Text() != tt.text {
					t.Fatalf("resp = %+v, want the text %q", resp, tt.text)
				}
				return
			}
			calls := resp.Message.ToolCalls
			if resp.FinishReason != schema.FinishToolCalls || len(calls) != 1 || resp.Message.Text() != "" {
				t.Fatalf("resp = %+v, want one tool call", resp)
			}
			if calls[0].Name != tt.call.Name || calls[0].Arguments != tt.call.Arguments || !strings.HasPrefix(calls[0].ID, "call_") {
				t.Fatalf("call = %+v, want %+v", calls[0], *tt.call)
			}
			if resp.Usage.OutputTokens == 0 {
				t.Fatal("a tool call counts no output tokens")
			}
		})
	}
}

func TestEchoToolCallStream(t *testing.T) {
	req := &schema.ChatRequest{Model: "m", Stream: true, Tools: []schema.Tool{noteTool},
		Messages: []schema.Message{{Role: schema.RoleUser, Content: schema.Text(`/tool logbook__remember {"content":"buy milk"}`)}}}
	want, _ := New("echo").Chat(context.Background(), req)
	st, err := New("echo").ChatStream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var events []schema.Event
	for {
		ev, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	var types []schema.EventType
	var args strings.Builder
	for _, ev := range events {
		types = append(types, ev.Type)
		args.WriteString(ev.ToolArgs)
	}
	wantTypes := []schema.EventType{schema.EventStart, schema.EventToolStart, schema.EventToolDelta, schema.EventFinish, schema.EventUsage}
	if !reflect.DeepEqual(types, wantTypes) {
		t.Fatalf("events %v, want %v", types, wantTypes)
	}
	start := events[1]
	if start.ToolIndex != 0 || start.ToolName != "logbook__remember" || !strings.HasPrefix(start.ToolID, "call_") {
		t.Fatalf("tool start %+v", start)
	}
	if args.String() != `{"content":"buy milk"}` || events[3].FinishReason != schema.FinishToolCalls || *events[4].Usage != want.Usage {
		t.Fatalf("events %+v", events)
	}
}

func TestEchoEmbed(t *testing.T) {
	e := New("echo")
	resp, err := e.Embed(context.Background(), &schema.EmbedRequest{Model: "e", Input: []string{"a", "b", "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Model != "e" || len(resp.Vectors) != 3 || len(resp.Vectors[0]) != 8 {
		t.Fatalf("response %+v", resp)
	}
	if !reflect.DeepEqual(resp.Vectors[0], resp.Vectors[2]) || reflect.DeepEqual(resp.Vectors[0], resp.Vectors[1]) {
		t.Fatalf("vectors %v", resp.Vectors)
	}
	for _, v := range resp.Vectors[0] {
		if v < 0 || v > 1 {
			t.Fatalf("value %v out of range", v)
		}
	}
	if resp.Usage.InputTokens != 3 {
		t.Fatalf("usage %+v", resp.Usage)
	}
}
