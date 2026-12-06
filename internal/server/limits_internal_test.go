package server

import (
	"encoding/json"
	"maps"
	"testing"
)

// TestCapsKeepLowerLimitInAnyCase checks that a caller's output limit spelled in another letter
// case is kept when under the cap, since servers written in Go read that spelling.
func TestCapsKeepLowerLimitInAnyCase(t *testing.T) {
	const limit = 2048
	tests := []struct {
		name string
		cap  func([]byte) []byte
		body string
		want map[string]string
	}{
		{"openai keeps a lower variant", func(b []byte) []byte { return capOpenAI(b, "openai", limit) },
			`{"Max_Tokens":100}`, map[string]string{"max_tokens": "100"}},
		{"other servers keep a lower variant", func(b []byte) []byte { return capOpenAI(b, "ollama", limit) },
			`{"Max_Tokens":100}`, map[string]string{"max_tokens": "100"}},
		{"anthropic keeps a lower variant", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"Max_Tokens":100}`, map[string]string{"max_tokens": "100"}},
		{"responses keeps a lower variant", func(b []byte) []byte { return capResponses(b, limit) },
			`{"MAX_OUTPUT_TOKENS":100}`, map[string]string{"max_output_tokens": "100"}},
		{"openai keeps a lower completion variant", func(b []byte) []byte { return capOpenAI(b, "openai", limit) },
			`{"Max_Completion_Tokens":100}`, map[string]string{"max_completion_tokens": "100"}},
		{"a variant above the cap is lowered to it", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"Max_Tokens":99999}`, map[string]string{"max_tokens": "2048"}},
		{"the lowest spelling wins", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":1000,"Max_Tokens":100,"MAX_TOKENS":99999}`, map[string]string{"max_tokens": "100"}},
		{"a null exact key yields to a variant", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":null,"Max_Tokens":100}`, map[string]string{"max_tokens": "100"}},
		{"a null exact key yields to a variant on openai", func(b []byte) []byte { return capOpenAI(b, "openai", limit) },
			`{"max_tokens":null,"Max_Tokens":100}`, map[string]string{"max_tokens": "100"}},
		// Ollama and llama.cpp read a limit below one as none at all.
		{"a limit below one gets the cap", func(b []byte) []byte { return capOpenAI(b, "ollama", limit) },
			`{"max_tokens":-1}`, map[string]string{"max_tokens": "2048"}},
		{"a zero limit gets the cap", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":0}`, map[string]string{"max_tokens": "2048"}},
		// A Go server reads the other spelling, so the 100 is the caller's real limit.
		{"a zero spelling does not raise a lower one", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":0,"Max_Tokens":100}`, map[string]string{"max_tokens": "100"}},
		{"a negative spelling does not raise a lower one", func(b []byte) []byte { return capOpenAI(b, "ollama", limit) },
			`{"MAX_TOKENS":-1,"max_tokens":100}`, map[string]string{"max_tokens": "100"}},
		{"a null field alone gets the cap", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":null}`, map[string]string{"max_tokens": "2048"}},
		{"an unreadable variant gets the cap", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"Max_Tokens":"lots"}`, map[string]string{"max_tokens": "2048"}},
		{"a lower variant of the second field is kept", func(b []byte) []byte { return capOpenAI(b, "openai", limit) },
			`{"max_completion_tokens":500,"Max_Tokens":100}`, map[string]string{"max_completion_tokens": "500", "max_tokens": "100"}},
		{"a null completion limit does not raise max_tokens", func(b []byte) []byte { return capOpenAI(b, "vllm", limit) },
			`{"max_completion_tokens":null,"max_tokens":100}`, map[string]string{"max_completion_tokens": "null", "max_tokens": "100"}},
		{"a null completion limit does not raise a variant", func(b []byte) []byte { return capOpenAI(b, "openai", limit) },
			`{"max_completion_tokens":null,"Max_Tokens":100}`, map[string]string{"max_completion_tokens": "null", "max_tokens": "100"}},
		// OpenAI's reasoning models refuse max_tokens, so a null one must not pick it.
		{"a null max_tokens to openai caps max_completion_tokens", func(b []byte) []byte { return capOpenAI(b, "openai", limit) },
			`{"max_tokens":null}`, map[string]string{"max_tokens": "null", "max_completion_tokens": "2048"}},
		{"a null max_tokens variant to openai caps max_completion_tokens", func(b []byte) []byte { return capOpenAI(b, "openai", limit) },
			`{"Max_Tokens":null}`, map[string]string{"max_completion_tokens": "2048"}},
		{"a null max_tokens to other servers caps max_tokens", func(b []byte) []byte { return capOpenAI(b, "vllm", limit) },
			`{"max_tokens":null}`, map[string]string{"max_tokens": "2048"}},
		{"a null completion limit alone gets the cap", func(b []byte) []byte { return capOpenAI(b, "openai", limit) },
			`{"max_completion_tokens":null}`, map[string]string{"max_completion_tokens": "2048"}},
		{"a null responses limit gets the cap", func(b []byte) []byte { return capResponses(b, limit) },
			`{"max_output_tokens":null}`, map[string]string{"max_output_tokens": "2048"}},
		{"thinking fits under a promoted variant", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"Max_Tokens":2000,"thinking":{"budget_tokens":5000}}`, map[string]string{"max_tokens": "2000", "thinking": `{"budget_tokens":1999}`}},
		{"the lowest thinking budget spelling wins", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":2000,"thinking":{"budget_tokens":1900,"Budget_Tokens":1500}}`, map[string]string{"max_tokens": "2000", "thinking": `{"budget_tokens":1500}`}},
		{"a thinking budget variant under the minimum drops thinking", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":2000,"thinking":{"budget_tokens":1500,"Budget_Tokens":100}}`, map[string]string{"max_tokens": "2000"}},
		{"a thinking budget variant alone is capped", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":2000,"thinking":{"Budget_Tokens":5000}}`, map[string]string{"max_tokens": "2000", "thinking": `{"budget_tokens":1999}`}},
		{"a null thinking budget drops thinking", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":2000,"thinking":{"budget_tokens":null}}`, map[string]string{"max_tokens": "2000"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got map[string]json.RawMessage
			if err := json.Unmarshal(tt.cap([]byte(tt.body)), &got); err != nil {
				t.Fatal(err)
			}
			flat := map[string]string{}
			for k, v := range got {
				flat[k] = string(v)
			}
			if !maps.Equal(flat, tt.want) {
				t.Fatalf("got %v, want %v", flat, tt.want)
			}
		})
	}
}
