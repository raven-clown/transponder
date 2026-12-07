package params_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/raven-clown/transponder/internal/params"
)

func TestCompile(t *testing.T) {
	cases := []struct {
		name  string
		cfg   params.Config
		field string // empty when the config compiles
	}{
		{"empty", nil, ""},
		{"every field", params.Config{
			"max_tokens":       {Default: 1024, Max: 4096},
			"temperature":      {Default: 0.7, Min: 0, Max: 1.2},
			"top_p":            {Min: 0.1, Max: 1},
			"top_k":            {Default: float64(40), Max: 100},
			"reasoning_effort": {Default: "low", Max: "medium"},
		}, ""},
		{"unknown field", params.Config{"frequency_penalty": {Max: 1}}, "frequency_penalty"},
		{"min above max", params.Config{"temperature": {Min: 1.5, Max: 1.2}}, "temperature"},
		{"default above max", params.Config{"temperature": {Default: 1.5, Max: 1.2}}, "temperature"},
		{"default below min", params.Config{"top_p": {Default: 0.05, Min: 0.1}}, "top_p"},
		{"max_tokens not an integer", params.Config{"max_tokens": {Max: 4096.5}}, "max_tokens"},
		{"top_k not an integer", params.Config{"top_k": {Default: 2.5}}, "top_k"},
		{"max_tokens below one", params.Config{"max_tokens": {Default: 0}}, "max_tokens"},
		{"max_tokens with min", params.Config{"max_tokens": {Min: 10}}, "max_tokens"},
		{"number as text", params.Config{"temperature": {Max: "high"}}, "temperature"},
		{"effort outside the list", params.Config{"reasoning_effort": {Max: "extreme"}}, "reasoning_effort"},
		{"effort default above max", params.Config{"reasoning_effort": {Default: "high", Max: "low"}}, "reasoning_effort"},
		{"effort with min", params.Config{"reasoning_effort": {Min: "low"}}, "reasoning_effort"},
		{"temperature below zero", params.Config{"temperature": {Min: -1}}, "temperature"},
		{"top_p above one", params.Config{"top_p": {Max: 1.5}}, "top_p"},
		{"top_p below zero", params.Config{"top_p": {Default: -0.1}}, "top_p"},
		{"effort as a number", params.Config{"reasoning_effort": {Default: 2}}, "reasoning_effort"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := params.Compile(tc.cfg)
			switch {
			case tc.field == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.field != "" && err == nil:
				t.Fatal("compiled")
			case tc.field != "" && !strings.Contains(err.Error(), tc.field):
				t.Fatalf("error does not name %s: %v", tc.field, err)
			}
		})
	}
}

func TestCompileNothing(t *testing.T) {
	p, err := params.Compile(params.Config{})
	if err != nil || p != nil {
		t.Fatalf("an empty config gave %v, %v", p, err)
	}
}

func TestApply(t *testing.T) {
	route := params.Config{
		"max_tokens":       {Default: 1024, Max: 4096},
		"temperature":      {Min: 0, Max: 1.2},
		"top_p":            {Default: 0.9},
		"top_k":            {Default: 40, Max: 100},
		"reasoning_effort": {Default: "low", Max: "medium"},
	}
	tokensOnly := params.Config{"max_tokens": {Default: 1024, Max: 4096}}
	maxOnly := params.Config{"max_tokens": {Max: 4096}}
	cases := []struct {
		name     string
		cfg      params.Config
		endpoint string
		body     string
		want     map[string]any // fields of the result; nil means the body comes back as sent
		changed  []string
	}{
		{"chat default", tokensOnly, "chat.completions", `{"model":"m"}`,
			map[string]any{"max_tokens": 1024.0}, []string{"max_tokens"}},
		{"chat max_completion_tokens lowered in that field", tokensOnly, "chat.completions", `{"model":"m","max_completion_tokens":9000}`,
			map[string]any{"max_completion_tokens": 4096.0, "max_tokens": nil}, []string{"max_completion_tokens"}},
		{"chat case variant lowered", tokensOnly, "chat.completions", `{"model":"m","Max_Tokens":9000}`,
			map[string]any{"max_tokens": 4096.0, "Max_Tokens": nil}, []string{"max_tokens"}},
		{"chat duplicate spellings collapse", tokensOnly, "chat.completions", `{"model":"m","max_tokens":100,"MAX_TOKENS":9000}`,
			map[string]any{"max_tokens": 100.0, "MAX_TOKENS": nil}, []string{"max_tokens"}},
		{"chat both fields lowered", tokensOnly, "chat.completions", `{"model":"m","max_tokens":9000,"max_completion_tokens":5000}`,
			map[string]any{"max_tokens": 4096.0, "max_completion_tokens": 4096.0}, []string{"max_tokens", "max_completion_tokens"}},
		{"chat null gets the default", tokensOnly, "chat.completions", `{"model":"m","max_tokens":null}`,
			map[string]any{"max_tokens": 1024.0}, []string{"max_tokens"}},
		{"temperature above max", params.Config{"temperature": {Max: 1.2}}, "chat.completions", `{"model":"m","temperature":2}`,
			map[string]any{"temperature": 1.2}, []string{"temperature"}},
		{"temperature below min", params.Config{"temperature": {Min: 0}}, "chat.completions", `{"model":"m","temperature":-1}`,
			map[string]any{"temperature": 0.0}, []string{"temperature"}},
		{"chat every field", route, "chat.completions", `{"model":"m","reasoning_effort":"high","top_k":500}`,
			map[string]any{"max_tokens": 1024.0, "top_p": 0.9, "top_k": 100.0, "reasoning_effort": "medium"},
			[]string{"max_tokens", "top_p", "top_k", "reasoning_effort"}},
		{"chat effort default", params.Config{"reasoning_effort": {Default: "low"}}, "chat.completions", `{"model":"m"}`,
			map[string]any{"reasoning_effort": "low"}, []string{"reasoning_effort"}},
		{"chat effort xhigh lowered", params.Config{"reasoning_effort": {Max: "medium"}}, "chat.completions", `{"model":"m","reasoning_effort":"xhigh"}`,
			map[string]any{"reasoning_effort": "medium"}, []string{"reasoning_effort"}},
		{"chat effort under max kept", params.Config{"reasoning_effort": {Max: "medium"}}, "chat.completions", `{"model":"m","reasoning_effort":"minimal"}`,
			nil, nil},
		{"responses", route, "responses", `{"model":"m","reasoning":{"effort":"high","summary":"auto"},"max_output_tokens":9000}`,
			map[string]any{"max_output_tokens": 4096.0, "max_tokens": nil, "top_p": 0.9, "top_k": nil,
				"reasoning": map[string]any{"effort": "medium", "summary": "auto"}},
			[]string{"max_output_tokens", "top_p", "reasoning.effort"}},
		{"responses defaults", route, "responses", `{"model":"m"}`,
			map[string]any{"max_output_tokens": 1024.0, "reasoning": map[string]any{"effort": "low"}, "reasoning_effort": nil},
			[]string{"max_output_tokens", "top_p", "reasoning.effort"}},
		{"responses effort added to reasoning", params.Config{"reasoning_effort": {Default: "low"}}, "responses", `{"model":"m","Reasoning":{"summary":"auto"}}`,
			map[string]any{"reasoning": map[string]any{"effort": "low", "summary": "auto"}, "Reasoning": nil}, []string{"reasoning.effort"}},
		{"messages", route, "messages", `{"model":"m","max_tokens":9000,"top_k":500,"temperature":3}`,
			map[string]any{"max_tokens": 4096.0, "top_k": 100.0, "temperature": 1.2, "top_p": 0.9, "reasoning_effort": nil},
			[]string{"max_tokens", "temperature", "top_p", "top_k"}},
		{"embeddings untouched", route, "embeddings", `{"model":"m","input":"x"}`, nil, nil},
		{"count_tokens untouched", route, "messages.count_tokens", `{"model":"m","max_tokens":9000}`, nil, nil},
		{"nothing to change", route, "chat.completions", `{ "model":"m",  "max_tokens": 10, "temperature":0.5,"top_p":1,"top_k":3,"reasoning_effort":"low"}`, nil, nil},
		{"case variant within bounds kept", tokensOnly, "chat.completions", `{"model":"m","Max_Tokens":10}`, nil, nil},
		{"null next to another spelling", maxOnly, "chat.completions", `{"model":"m","max_tokens":null,"MAX_TOKENS":9000}`,
			map[string]any{"max_tokens": 4096.0, "MAX_TOKENS": nil}, []string{"max_tokens"}},
		{"null on the first sorted spelling", maxOnly, "chat.completions", `{"model":"m","MAX_TOKENS":null,"max_Tokens":9000}`,
			map[string]any{"max_tokens": 4096.0, "MAX_TOKENS": nil, "max_Tokens": nil}, []string{"max_tokens"}},
		{"numeric text above max", tokensOnly, "chat.completions", `{"model":"m","max_tokens":"100000"}`,
			map[string]any{"max_tokens": 4096.0}, []string{"max_tokens"}},
		{"numeric text temperature above max", params.Config{"temperature": {Max: 1.2}}, "messages", `{"model":"m","temperature":"1.8"}`,
			map[string]any{"temperature": 1.2}, []string{"temperature"}},
		{"numeric text within bounds kept", params.Config{"temperature": {Max: 1}}, "chat.completions", `{"model":"m","temperature":"0.5"}`, nil, nil},
		{"text value set to the bound", params.Config{"temperature": {Max: 1}}, "chat.completions", `{"model":"m","temperature":"hot"}`,
			map[string]any{"temperature": 1.0}, []string{"temperature"}},
		{"huge number set to the bound", tokensOnly, "chat.completions", `{"model":"m","max_tokens":1e400}`,
			map[string]any{"max_tokens": 4096.0}, []string{"max_tokens"}},
		{"true set to the bound", params.Config{"top_k": {Default: 40, Max: 100}}, "messages", `{"model":"m","top_k":true}`,
			map[string]any{"top_k": 100.0}, []string{"top_k"}},
		{"text value with only a default", params.Config{"top_p": {Default: 0.9}}, "chat.completions", `{"model":"m","top_p":"x"}`,
			map[string]any{"top_p": 0.9}, []string{"top_p"}},
		{"effort null next to another spelling", params.Config{"reasoning_effort": {Max: "medium"}}, "chat.completions", `{"model":"m","reasoning_effort":null,"Reasoning_Effort":"xhigh"}`,
			map[string]any{"reasoning_effort": "medium", "Reasoning_Effort": nil}, []string{"reasoning_effort"}},
		{"effort not text", params.Config{"reasoning_effort": {Max: "medium"}}, "chat.completions", `{"model":"m","reasoning_effort":5}`,
			map[string]any{"reasoning_effort": "medium"}, []string{"reasoning_effort"}},
		{"reasoning null next to another spelling", params.Config{"reasoning_effort": {Max: "medium"}}, "responses", `{"model":"m","reasoning":null,"Reasoning":{"effort":"xhigh"}}`,
			map[string]any{"reasoning": map[string]any{"effort": "medium"}, "Reasoning": nil}, []string{"reasoning.effort"}},
		// Ollama and llama.cpp read a limit below one as none at all, so it cannot pass a max.
		{"max_tokens below one gets the max", tokensOnly, "chat.completions", `{"model":"m","max_tokens":-1}`,
			map[string]any{"max_tokens": 4096.0}, []string{"max_tokens"}},
		{"max_tokens zero gets the max", maxOnly, "messages", `{"model":"m","max_tokens":0}`,
			map[string]any{"max_tokens": 4096.0}, []string{"max_tokens"}},
		{"top_k zero gets the max", params.Config{"top_k": {Max: 100}}, "messages", `{"model":"m","top_k":0}`,
			map[string]any{"top_k": 100.0}, []string{"top_k"}},
		{"top_k below zero gets the max", params.Config{"top_k": {Max: 100}}, "chat.completions", `{"model":"m","top_k":-1}`,
			map[string]any{"top_k": 100.0}, []string{"top_k"}},
		{"top_k below one kept with no max", params.Config{"top_k": {Default: 40}}, "messages", `{"model":"m","top_k":-1}`, nil, nil},
		{"effort text that needs escaping", params.Config{"reasoning_effort": {Default: "low"}}, "chat.completions", "{\"model\":\"m\",\"reasoning_effort\":\"\u007f\",\"Reasoning_Effort\":\"x\"}",
			map[string]any{"reasoning_effort": "\u007f", "Reasoning_Effort": nil}, []string{"reasoning_effort"}},
		// Anthropic refuses temperature, top_k and most top_p values next to extended thinking.
		{"thinking takes no sampling defaults", route, "messages", `{"model":"m","thinking":{"type":"enabled","budget_tokens":2000}}`,
			map[string]any{"max_tokens": 1024.0, "top_p": nil, "top_k": nil, "temperature": nil}, []string{"max_tokens"}},
		{"thinking still bounds what the caller sent", route, "messages", `{"model":"m","max_tokens":10,"top_k":500,"thinking":{"type":"enabled","budget_tokens":2000}}`,
			map[string]any{"top_k": 100.0, "top_p": nil}, []string{"top_k"}},
		// Anthropic takes top_p only from 0.95 to 1 next to thinking, so a bound that lowers it is raised back.
		{"thinking raises a top_p the bound lowered", params.Config{"top_p": {Max: 0.9}}, "messages", `{"model":"m","top_p":1,"thinking":{"type":"enabled","budget_tokens":2000}}`,
			map[string]any{"top_p": 0.95}, []string{"top_p"}},
		{"without thinking a bounded top_p stays at the bound", params.Config{"top_p": {Max: 0.9}}, "messages", `{"model":"m","top_p":1}`,
			map[string]any{"top_p": 0.9}, []string{"top_p"}},
		{"thinking keeps a caller top_p under the floor", params.Config{"top_p": {Max: 0.9}}, "messages", `{"model":"m","top_p":0.5,"thinking":{"type":"enabled","budget_tokens":2000}}`,
			map[string]any{"top_p": 0.5}, nil},
		{"thinking does not raise a caller top_p under the floor that the bound lowered", params.Config{"top_p": {Max: 0.9}}, "messages", `{"model":"m","top_p":0.92,"thinking":{"type":"enabled","budget_tokens":2000}}`,
			map[string]any{"top_p": 0.9}, []string{"top_p"}},
		{"thinking leaves a top_p a min raised as the min", params.Config{"top_p": {Min: 0.3}}, "messages", `{"model":"m","top_p":0.1,"thinking":{"type":"enabled","budget_tokens":2000}}`,
			map[string]any{"top_p": 0.3}, []string{"top_p"}},
		{"disabled thinking takes the defaults", route, "messages", `{"model":"m","max_tokens":10,"Thinking":{"type":"disabled"}}`,
			map[string]any{"top_p": 0.9, "top_k": 40.0}, []string{"top_p", "top_k"}},
		{"not an object", route, "chat.completions", `[1,2]`, nil, nil},
		{"not JSON", route, "chat.completions", `{"model":`, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := params.Compile(tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			out, changed := p.Apply([]byte(tc.body), tc.endpoint)
			if !slices.Equal(changed, tc.changed) {
				t.Errorf("changed %q, want %q", changed, tc.changed)
			}
			if tc.want == nil {
				if string(out) != tc.body {
					t.Fatalf("body rewritten: %s", out)
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if got["model"] != "m" {
				t.Errorf("model lost: %s", out)
			}
			for k, v := range tc.want {
				if !reflect.DeepEqual(got[k], v) {
					t.Errorf("%s = %v, want %v in %s", k, got[k], v, out)
				}
			}
		})
	}
}

func TestApplyNilPolicy(t *testing.T) {
	var p *params.Policy
	body := []byte(`{"model":"m"}`)
	out, changed := p.Apply(body, "chat.completions")
	if &out[0] != &body[0] || changed != nil {
		t.Fatalf("a nil policy changed the body: %s %v", out, changed)
	}
}
