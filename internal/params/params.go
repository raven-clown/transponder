// Package params sets defaults and bounds for the sampling and length fields of a call, per
// route. The caller's body is edited in its own dialect, so a native passthrough keeps every
// other field, and a translated target reads the edited values through the canonical request.
package params

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Bound is what a route sets for one field. Unset parts are nil.
type Bound struct {
	Default any `yaml:"default" json:"default,omitempty"`
	Min     any `yaml:"min" json:"min,omitempty"`
	Max     any `yaml:"max" json:"max,omitempty"`
}

// Config is a route's params, by field name.
type Config map[string]Bound

// Fields a route may set.
const (
	MaxTokens       = "max_tokens"
	Temperature     = "temperature"
	TopP            = "top_p"
	TopK            = "top_k"
	ReasoningEffort = "reasoning_effort"
)

// anthropicThinkingTopP is the least top_p Anthropic takes next to extended thinking.
const anthropicThinkingTopP = 0.95

// Fields lists the names Config takes.
var Fields = []string{MaxTokens, ReasoningEffort, Temperature, TopK, TopP}

// efforts ranks reasoning efforts. A route may name the four OpenAI has long taken; callers may
// also send none and xhigh, which some models take.
var efforts = map[string]int{"none": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5}

// Policy is a compiled Config. A nil Policy changes nothing.
type Policy struct {
	maxTokens, temperature, topP, topK *number
	effort                             *effort
}

type number struct {
	def, lo, hi *float64
	// count is set for max_tokens and top_k, which Ollama, llama.cpp and vLLM read as no
	// limit at all when below one.
	count bool
	// floor, when set, is the least a bound may leave a value it lowered.
	floor *float64
}

type effort struct {
	def string
	hi  string // empty when unbounded
}

// Compile checks c and returns its Policy, or nil when c sets nothing.
func Compile(c Config) (*Policy, error) {
	if len(c) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(c))
	for name := range c {
		names = append(names, name)
	}
	slices.Sort(names)
	p := &Policy{}
	for _, name := range names {
		b := c[name]
		var err error
		switch name {
		case MaxTokens:
			if b.Min != nil {
				return nil, fmt.Errorf("params.%s takes only default and max", name)
			}
			p.maxTokens, err = compileNumber(b, true, 1, math.Inf(1))
		case Temperature:
			p.temperature, err = compileNumber(b, false, 0, math.Inf(1))
		case TopP:
			p.topP, err = compileNumber(b, false, 0, 1)
		case TopK:
			p.topK, err = compileNumber(b, true, math.Inf(-1), math.Inf(1))
		case ReasoningEffort:
			p.effort, err = compileEffort(b)
		default:
			return nil, fmt.Errorf("params has unknown field %q; the fields are %s", name, strings.Join(Fields, ", "))
		}
		if err != nil {
			return nil, fmt.Errorf("params.%s: %w", name, err)
		}
	}
	return p, nil
}

func compileNumber(b Bound, integer bool, least, most float64) (*number, error) {
	n := number{count: integer}
	for _, part := range []struct {
		name string
		v    any
		dst  **float64
	}{{"default", b.Default, &n.def}, {"min", b.Min, &n.lo}, {"max", b.Max, &n.hi}} {
		if part.v == nil {
			continue
		}
		f, ok := toFloat(part.v)
		switch {
		case !ok:
			return nil, fmt.Errorf("%s must be a number", part.name)
		case integer && f != math.Trunc(f):
			return nil, fmt.Errorf("%s must be a whole number", part.name)
		case f < least:
			return nil, fmt.Errorf("%s must be at least %v", part.name, least)
		case f > most:
			return nil, fmt.Errorf("%s must be at most %v", part.name, most)
		}
		*part.dst = &f
	}
	if n.lo != nil && n.hi != nil && *n.lo > *n.hi {
		return nil, fmt.Errorf("min %v is above max %v", *n.lo, *n.hi)
	}
	if n.def != nil && ((n.lo != nil && *n.def < *n.lo) || (n.hi != nil && *n.def > *n.hi)) {
		return nil, fmt.Errorf("default %v is outside min and max", *n.def)
	}
	return &n, nil
}

func toFloat(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case uint64:
		f = float64(n)
	case float64:
		f = n
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0)
}

func compileEffort(b Bound) (*effort, error) {
	if b.Min != nil {
		return nil, fmt.Errorf("takes only default and max")
	}
	var e effort
	for _, part := range []struct {
		name string
		v    any
		dst  *string
	}{{"default", b.Default, &e.def}, {"max", b.Max, &e.hi}} {
		if part.v == nil {
			continue
		}
		s, ok := part.v.(string)
		if r, known := efforts[s]; !ok || !known || r < efforts["minimal"] || r > efforts["high"] {
			return nil, fmt.Errorf("%s must be minimal, low, medium or high", part.name)
		}
		*part.dst = s
	}
	if e.def != "" && e.hi != "" && efforts[e.def] > efforts[e.hi] {
		return nil, fmt.Errorf("default %s is above max %s", e.def, e.hi)
	}
	return &e, nil
}

// Apply sets the route's defaults and bounds on body, the caller's request to endpoint, which
// is the usage record's endpoint name. It returns the body and the names of the fields it
// changed. A body with nothing to change comes back as it was sent.
func (p *Policy) Apply(body []byte, endpoint string) ([]byte, []string) {
	if p == nil {
		return body, nil
	}
	var tokenFields []string
	topK, effortField := p.topK, ""
	switch endpoint {
	case "chat.completions":
		tokenFields, effortField = []string{"max_tokens", "max_completion_tokens"}, "reasoning_effort"
	case "responses":
		tokenFields, topK, effortField = []string{"max_output_tokens"}, nil, "reasoning.effort"
	case "messages":
		tokenFields = []string{"max_tokens"}
	default:
		return body, nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		return body, nil
	}
	// Anthropic refuses temperature, top_k and most top_p values next to extended thinking, so
	// those defaults are not added there. What the caller sent is still bounded.
	samplingDefaults := endpoint != "messages" || !thinking(m)
	topP := p.topP
	if endpoint == "messages" && thinking(m) {
		topP = topP.withFloor(anthropicThinkingTopP)
	}
	var changed []string
	changed = p.maxTokens.apply(m, tokenFields, true, changed)
	changed = p.temperature.apply(m, []string{Temperature}, samplingDefaults, changed)
	changed = topP.apply(m, []string{TopP}, samplingDefaults, changed)
	changed = topK.apply(m, []string{TopK}, samplingDefaults, changed)
	if effortField == "reasoning.effort" {
		changed = p.effort.applyNested(m, changed)
	} else if effortField != "" {
		if p.effort.apply(m, effortField) {
			changed = append(changed, effortField)
		}
	}
	if len(changed) == 0 {
		return body, nil
	}
	out, err := json.Marshal(m)
	if err != nil {
		return body, nil
	}
	return out, changed
}

// take finds field in m in any case, since servers written in Go read JSON keys that way. It
// returns the value to go by and every key that spells it. The value is the exact spelling's
// unless that is null, else the first other spelling that is not null, so a null cannot hide
// a value a server would still read. It is nil when every spelling is null.
func take(m map[string]json.RawMessage, field string) (json.RawMessage, []string) {
	var keys []string
	for k := range m {
		if strings.EqualFold(k, field) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	slices.Sort(keys)
	if raw, ok := m[field]; ok && !isNull(raw) {
		return raw, keys
	}
	for _, k := range keys {
		if raw := m[k]; !isNull(raw) {
			return raw, keys
		}
	}
	return nil, keys
}

func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

// thinking reports whether a Messages request turns on extended thinking: a thinking object
// whose type is not disabled. One whose type cannot be read counts as on, on purpose: leaving
// a default off is safer than adding one Anthropic refuses.
func thinking(m map[string]json.RawMessage) bool {
	raw, _ := take(m, "thinking")
	var t map[string]json.RawMessage
	if raw == nil || json.Unmarshal(raw, &t) != nil || t == nil {
		return false
	}
	typ, _ := take(t, "type")
	var s string
	return json.Unmarshal(typ, &s) != nil || s != "disabled"
}

// readNumber reads a JSON number, or text holding one, since servers that validate with
// pydantic in lax mode, such as vLLM, take "1.8" as 1.8.
func readNumber(raw json.RawMessage) (float64, bool) {
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return f, true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

// put writes field as value, dropping every other spelling, so none of them outranks it.
func put(m map[string]json.RawMessage, field string, keys []string, value json.RawMessage) {
	for _, k := range keys {
		delete(m, k)
	}
	m[field] = value
}

// apply bounds each of fields the caller sent, and sets the default on the first when none of
// them was sent and setDefault. Chat has two names for the output limit and providers disagree
// on which wins, so both are bounded.
func (n *number) apply(m map[string]json.RawMessage, fields []string, setDefault bool, changed []string) []string {
	if n == nil {
		return changed
	}
	sent := false
	var firstKeys []string
	for i, field := range fields {
		raw, keys := take(m, field)
		if i == 0 {
			firstKeys = keys
		}
		if raw == nil {
			continue
		}
		sent = true
		value := raw
		if f, ok := readNumber(raw); ok {
			if b := n.bound(f); b != f {
				value = json.RawMessage(strconv.FormatFloat(b, 'f', -1, 64))
			}
		} else if f, ok := n.fallback(); ok {
			// A value that is not a number cannot be checked against the bounds, and a server
			// may still read one out of it.
			value = json.RawMessage(strconv.FormatFloat(f, 'f', -1, 64))
		}
		if len(keys) > 1 || !bytes.Equal(value, raw) {
			put(m, field, keys, value)
			changed = append(changed, field)
		}
	}
	if !sent && setDefault && n.def != nil {
		put(m, fields[0], firstKeys, json.RawMessage(strconv.FormatFloat(*n.def, 'f', -1, 64)))
		changed = append(changed, fields[0])
	}
	return changed
}

// fallback is what replaces a value that is not a number: the max, else the default, else the min.
func (n *number) fallback() (float64, bool) {
	for _, v := range []*float64{n.hi, n.def, n.lo} {
		if v != nil {
			return *v, true
		}
	}
	return 0, false
}

func (n *number) bound(f float64) float64 {
	b := n.clamp(f)
	// Only a value that started at the floor or above is held there, so a caller who sent less
	// is never given more than they asked for.
	if n.floor != nil && f >= *n.floor && b < *n.floor {
		return *n.floor
	}
	return b
}

// withFloor returns a copy of n that never lowers a value from floor or above to under it, or
// n when nil.
func (n *number) withFloor(floor float64) *number {
	if n == nil {
		return nil
	}
	c := *n
	c.floor = &floor
	return &c
}

func (n *number) clamp(f float64) float64 {
	if n.count && f < 1 && n.hi != nil {
		return *n.hi
	}
	if n.lo != nil && f < *n.lo {
		return *n.lo
	}
	if n.hi != nil && f > *n.hi {
		return *n.hi
	}
	return f
}

// apply sets field, a reasoning effort, to the default when missing and lowers it to the max.
// An effort the gateway does not know is set to the max, so a new name cannot pass the bound.
func (e *effort) apply(m map[string]json.RawMessage, field string) bool {
	if e == nil {
		return false
	}
	raw, keys := take(m, field)
	var value string
	switch {
	case raw == nil && e.def != "":
		value = e.def
	case raw == nil:
		return false
	default:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			// Not text, so the bound cannot be checked: the max replaces it, else the default.
			value = cmp.Or(e.hi, e.def)
			if value == "" {
				if len(keys) == 1 {
					return false
				}
				put(m, field, keys, raw)
				return true
			}
			break
		}
		value = s
		if r, known := efforts[s]; e.hi != "" && (!known || r > efforts[e.hi]) {
			value = e.hi
		}
		if value == s && len(keys) == 1 {
			return false
		}
	}
	// json.Marshal, since strconv.Quote writes Go escapes such as \x7f that JSON lacks.
	b, err := json.Marshal(value)
	if err != nil {
		return false
	}
	put(m, field, keys, b)
	return true
}

// applyNested is apply on the effort inside the Responses API's reasoning object.
func (e *effort) applyNested(m map[string]json.RawMessage, changed []string) []string {
	if e == nil {
		return changed
	}
	raw, keys := take(m, "reasoning")
	var r map[string]json.RawMessage
	if raw != nil && (json.Unmarshal(raw, &r) != nil || r == nil) {
		return changed
	}
	if r == nil {
		r = map[string]json.RawMessage{}
	}
	if !e.apply(r, "effort") {
		return changed
	}
	b, err := json.Marshal(r)
	if err != nil {
		return changed
	}
	put(m, "reasoning", keys, b)
	return append(changed, "reasoning.effort")
}
