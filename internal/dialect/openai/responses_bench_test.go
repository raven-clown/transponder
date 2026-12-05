package openai_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/raven-clown/transponder/internal/dialect/openai"
)

// The Responses API is new in v0.3.0, so these live apart from openai_bench_test.go, which
// also has to build on v0.2.4.

const benchResponseUsage = `"usage":{"input_tokens":420,"input_tokens_details":{"cached_tokens":0},` +
	`"output_tokens":256,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":676}`

var benchResponseItem = `{"id":"msg_bench","type":"message","status":"completed","role":"assistant",` +
	`"content":[{"type":"output_text","text":` + jsonString(benchAnswer) + `,"annotations":[]}]}`

// jsonString quotes s as JSON, so the fixture stays valid whatever text benchAnswer holds.
func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func benchResponsesBody() []byte {
	return []byte(`{"id":"resp_bench","object":"response","created_at":1700000000,"status":"completed","model":"gpt-4o-mini",` +
		`"output":[` + benchResponseItem + `],` + benchResponseUsage + `}`)
}

// benchResponseEvents is the data of each event of benchAnswer streamed in 32 deltas, with the
// events OpenAI sends around them, as testdata/responses/stream.sse has them.
func benchResponseEvents() [][]byte {
	var out [][]byte
	add := func(format string, args ...any) {
		out = append(out, fmt.Appendf(nil, format, args...))
	}
	const at = `"item_id":"msg_bench","output_index":0,"content_index":0`
	opening := `{"id":"resp_bench","object":"response","created_at":1700000000,"status":"in_progress","model":"gpt-4o-mini","output":[],"usage":null}`
	add(`{"type":"response.created","sequence_number":%d,"response":%s}`, len(out), opening)
	add(`{"type":"response.in_progress","sequence_number":%d,"response":%s}`, len(out), opening)
	add(`{"type":"response.output_item.added","sequence_number":%d,"output_index":0,"item":{"id":"msg_bench","type":"message","status":"in_progress","role":"assistant","content":[]}}`, len(out))
	add(`{"type":"response.content_part.added","sequence_number":%d,%s,"part":{"type":"output_text","text":"","annotations":[]}}`, len(out), at)
	// Rounded up, as bench/upstream.go does, so there are never more than 32 deltas.
	step := max((len(benchAnswer)+31)/32, 1)
	for i := 0; i < len(benchAnswer); i += step {
		add(`{"type":"response.output_text.delta","sequence_number":%d,%s,"delta":%s}`, len(out), at, jsonString(benchAnswer[i:min(i+step, len(benchAnswer))]))
	}
	text := jsonString(benchAnswer)
	add(`{"type":"response.output_text.done","sequence_number":%d,%s,"text":%s}`, len(out), at, text)
	add(`{"type":"response.content_part.done","sequence_number":%d,%s,"part":{"type":"output_text","text":%s,"annotations":[]}}`, len(out), at, text)
	add(`{"type":"response.output_item.done","sequence_number":%d,"output_index":0,"item":%s}`, len(out), benchResponseItem)
	add(`{"type":"response.completed","sequence_number":%d,"response":%s}`, len(out), benchResponsesBody())
	return out
}

// The docs give this stream as 40 events with 32 deltas.
func TestBenchResponseEvents(t *testing.T) {
	events := benchResponseEvents()
	if len(events) != 40 {
		t.Fatalf("%d events, want 40", len(events))
	}
	var text string
	for _, e := range events {
		var v struct{ Type, Delta string }
		if err := json.Unmarshal(e, &v); err != nil {
			t.Fatalf("%s: %v", e, err)
		}
		if v.Type == "response.output_text.delta" {
			text += v.Delta
		}
	}
	if text != benchAnswer || !json.Valid(benchResponsesBody()) {
		t.Fatalf("deltas add up to %q, body valid %v", text, json.Valid(benchResponsesBody()))
	}
}

func BenchmarkParseResponseUsage(b *testing.B) {
	body := benchResponsesBody()
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := openai.ParseResponseUsage(body); !ok {
			b.Fatal("no usage")
		}
	}
}

// BenchmarkResponseStream is what a Responses API stream relay does with every event: read
// its type, keep the text deltas and take the usage from response.completed.
func BenchmarkResponseStream(b *testing.B) {
	events := benchResponseEvents()
	b.ReportAllocs()
	for b.Loop() {
		var s openai.ResponseStream
		for _, e := range events {
			s.Add(e)
		}
		if u, ok := s.Usage(); !s.Done() || !ok || u.OutputTokens != 256 {
			b.Fatalf("done %v, usage %+v", s.Done(), u)
		}
	}
}
