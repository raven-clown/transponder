package openai

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"

	"github.com/raven-clown/transponder/internal/schema"
)

// EmbedCall is an embeddings request as the caller sent it, with the fields the canonical
// request does not carry.
type EmbedCall struct {
	schema.EmbedRequest
	// EncodingFormat is "float" or "base64"; it is "float" when the caller left it out.
	EncodingFormat string
}

// ParseEmbedRequest decodes an embeddings request whose input is a string or a list of strings.
func ParseEmbedRequest(body []byte) (*EmbedCall, error) {
	var w struct {
		Model          string          `json:"model"`
		Input          json.RawMessage `json:"input"`
		EncodingFormat *string         `json:"encoding_format"`
		Dimensions     json.RawMessage `json:"dimensions"`
	}
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, &RequestError{Code: "invalid_json", Message: "the request body is not valid JSON: " + err.Error()}
	}
	if w.Model == "" {
		return nil, &RequestError{Param: "model", Code: "missing_field", Message: "model is required"}
	}
	format := "float"
	if w.EncodingFormat != nil && *w.EncodingFormat != "float" {
		if *w.EncodingFormat != "base64" {
			return nil, &RequestError{Param: "encoding_format", Code: "invalid_value", Message: "encoding_format must be float or base64"}
		}
		format = "base64"
	}
	raw := bytes.TrimSpace(w.Input)
	missing := &RequestError{Param: "input", Code: "missing_field", Message: "input is required"}
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, missing
	}
	req := &EmbedCall{EncodingFormat: format}
	req.Model = w.Model
	if dims := bytes.TrimSpace(w.Dimensions); len(dims) > 0 && !bytes.Equal(dims, []byte("null")) {
		var n int
		if err := json.Unmarshal(dims, &n); err != nil || n <= 0 {
			return nil, &RequestError{Param: "dimensions", Code: "invalid_value", Message: "dimensions must be a positive integer"}
		}
		req.Dimensions = n
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		req.Input = []string{one}
		return req, nil
	}
	if err := json.Unmarshal(raw, &req.Input); err != nil {
		return nil, &RequestError{Param: "input", Code: "unsupported", Message: "input must be a string or a list of strings"}
	}
	if len(req.Input) == 0 {
		return nil, missing
	}
	return req, nil
}

type wireEmbedding struct {
	Object    string `json:"object"`
	Index     int    `json:"index"`
	Embedding any    `json:"embedding"`
}

type wireEmbedUsage struct {
	PromptTokens int64 `json:"prompt_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

// EncodeEmbedResponse renders vectors as an OpenAI embeddings response. format is "base64"
// for little-endian float32 strings, anything else for lists of floats.
func EncodeEmbedResponse(resp *schema.EmbedResponse, format string) ([]byte, error) {
	data := make([]wireEmbedding, len(resp.Vectors))
	for i, v := range resp.Vectors {
		var emb any = v
		if format == "base64" {
			emb = encodeBase64(v)
		}
		data[i] = wireEmbedding{Object: "embedding", Index: i, Embedding: emb}
	}
	tokens := resp.Usage.InputTokens + resp.Usage.CacheReadTokens
	return json.Marshal(struct {
		Object string          `json:"object"`
		Data   []wireEmbedding `json:"data"`
		Model  string          `json:"model"`
		Usage  wireEmbedUsage  `json:"usage"`
	}{"list", data, resp.Model, wireEmbedUsage{tokens, tokens}})
}

// encodeBase64 packs v as little-endian float32 values, the form the OpenAI API returns
// for encoding_format base64.
func encodeBase64(v []float32) string {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return base64.StdEncoding.EncodeToString(b)
}
