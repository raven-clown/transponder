// Package params sets defaults and bounds for the sampling and length fields of a call, per
// route. The caller's body is edited in its own dialect, so a native passthrough keeps every
// other field, and a translated target reads the edited values through the canonical request.
package params

import (
	"bytes"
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
			p.maxTokens, err = compileNumber(b, true, 1)
		case Temperature:
			p.temperature, err = compileNumber(b, false, math.Inf(-1))
		case TopP:
			p.topP, err = compileNumber(b, false, math.Inf(-1))
		case TopK:
			p.topK, err = compileNumber(b, true, math.Inf(-1))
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

func compileNumber(b Bound, integer bool, least float64) (*number, error) {
	var n number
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
	var changed []string
	changed = p.maxTokens.apply(m, tokenFields, changed)
	changed = p.temperature.apply(m, []string{Temperature}, changed)
	changed = p.topP.apply(m, []string{TopP}, changed)
	changed = topK.apply(m, []string{TopK}, changed)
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
// returns the value to go by, the spelling of the exact field if sent, else the first, and
// every key that spells it. A null counts as not sent.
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
	raw, ok := m[field]
	if !ok {
		raw = m[keys[0]]
	}
	if string(raw) == "null" {
		raw = nil
	}
	return raw, keys
}

// put writes field as value, dropping every other spelling, so none of them outranks it.
func put(m map[string]json.RawMessage, field string, keys []string, value json.RawMessage) {
	for _, k := range keys {
		delete(m, k)
	}
	m[field] = value
}

// apply bounds each of fields the caller sent, and sets the default on the first when none of
// them was sent. Chat has two names for the output limit and providers disagree on which wins,
// so both are bounded.
func (n *number) apply(m map[string]json.RawMessage, fields []string, changed []string) []string {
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
		var f float64
		if json.Unmarshal(raw, &f) == nil {
			if b := n.bound(f); b != f {
				value = json.RawMessage(strconv.FormatFloat(b, 'f', -1, 64))
			}
		}
		if len(keys) > 1 || !bytes.Equal(value, raw) {
			put(m, field, keys, value)
			changed = append(changed, field)
		}
	}
	if !sent && n.def != nil {
		put(m, fields[0], firstKeys, json.RawMessage(strconv.FormatFloat(*n.def, 'f', -1, 64)))
		changed = append(changed, fields[0])
	}
	return changed
}

func (n *number) bound(f float64) float64 {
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
			return false
		}
		value = s
		if r, known := efforts[s]; e.hi != "" && (!known || r > efforts[e.hi]) {
			value = e.hi
		}
		if value == s && len(keys) == 1 {
			return false
		}
	}
	put(m, field, keys, json.RawMessage(strconv.Quote(value)))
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
