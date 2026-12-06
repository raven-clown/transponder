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
		{"a null field alone gets the cap", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"max_tokens":null}`, map[string]string{"max_tokens": "2048"}},
		{"an unreadable variant gets the cap", func(b []byte) []byte { return capAnthropic(b, limit, 0) },
			`{"Max_Tokens":"lots"}`, map[string]string{"max_tokens": "2048"}},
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
