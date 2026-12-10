package openai

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/raven-clown/transponder/internal/schema"
)

func TestParseEmbedRequest(t *testing.T) {
	tests := []struct {
		body     string
		want     []string
		wantCode string
	}{
		{body: `{"model":"e","input":"one"}`, want: []string{"one"}},
		{body: `{"model":"e","input":["a","b"]}`, want: []string{"a", "b"}},
		{body: `{"model":"e"}`, wantCode: "missing_field"},
		{body: `{"model":"e","input":[]}`, wantCode: "missing_field"},
		{body: `{"input":"x"}`, wantCode: "missing_field"},
		{body: `{"model":"e","input":[1,2]}`, wantCode: "unsupported"},
		{body: `nope`, wantCode: "invalid_json"},
		{body: `{"model":"e","input":"x","dimensions":0}`, wantCode: "invalid_value"},
		{body: `{"model":"e","input":"x","dimensions":-4}`, wantCode: "invalid_value"},
		{body: `{"model":"e","input":"x","dimensions":"256"}`, wantCode: "invalid_value"},
		{body: `{"model":"e","input":"x","dimensions":1.5}`, wantCode: "invalid_value"},
		{body: `{"model":"e","input":"x","dimensions":null}`, want: []string{"x"}},
		{body: `{"model":"e","input":"x","encoding_format":"hex"}`, wantCode: "invalid_value"},
		{body: `{"model":"e","input":"x","encoding_format":"base64"}`, want: []string{"x"}},
	}
	for _, tt := range tests {
		t.Run(tt.body, func(t *testing.T) {
			got, err := ParseEmbedRequest([]byte(tt.body))
			if tt.wantCode != "" {
				var re *RequestError
				if !errors.As(err, &re) || re.Code != tt.wantCode {
					t.Fatalf("err = %v, want %s", err, tt.wantCode)
				}
				return
			}
			if err != nil || got.Model != "e" || !reflect.DeepEqual(got.Input, tt.want) {
				t.Fatalf("ParseEmbedRequest = %+v, %v", got, err)
			}
		})
	}
}

func TestParseEmbedDimensions(t *testing.T) {
	got, err := ParseEmbedRequest([]byte(`{"model":"e","input":"x","dimensions":256}`))
	if err != nil || got.Dimensions != 256 {
		t.Fatalf("ParseEmbedRequest = %+v, %v", got, err)
	}
	var re *RequestError
	if _, err := ParseEmbedRequest([]byte(`{"model":"e","input":"x","dimensions":0}`)); !errors.As(err, &re) || re.Param != "dimensions" {
		t.Fatalf("err = %v, want param dimensions", err)
	}
}

func TestEncodeEmbedResponse(t *testing.T) {
	got, err := EncodeEmbedResponse(&schema.EmbedResponse{Model: "e", Vectors: [][]float32{{0.5, 1}, {0}}, Usage: schema.Usage{InputTokens: 4}}, "float")
	if err != nil {
		t.Fatal(err)
	}
	want := `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.5,1]},{"object":"embedding","index":1,"embedding":[0]}],"model":"e","usage":{"prompt_tokens":4,"total_tokens":4}}`
	if string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestEncodeEmbedResponseBase64(t *testing.T) {
	vec := []float32{0.5, -1.25, 3, 1e-7}
	got, err := EncodeEmbedResponse(&schema.EmbedResponse{Model: "e", Vectors: [][]float32{vec}}, "base64")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Data []struct {
			Embedding string `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(got, &body); err != nil || len(body.Data) != 1 {
		t.Fatalf("body %s: %v", got, err)
	}
	raw, err := base64.StdEncoding.DecodeString(body.Data[0].Embedding)
	if err != nil || len(raw) != 4*len(vec) {
		t.Fatalf("decoded %d bytes, %v", len(raw), err)
	}
	for i, want := range vec {
		if f := math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:])); f != want {
			t.Fatalf("value %d = %v, want %v", i, f, want)
		}
	}
}
