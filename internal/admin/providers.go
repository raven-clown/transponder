package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/raven-clown/transponder/internal/provider"
	"github.com/raven-clown/transponder/internal/provider/registry"
	"github.com/raven-clown/transponder/internal/secrets"
	"github.com/raven-clown/transponder/internal/store"
)

type secretJSON struct {
	Set   bool   `json:"set"`
	Last4 string `json:"last4,omitempty"`
}

type providerJSON struct {
	Name        string                `json:"name"`
	Type        string                `json:"type"`
	BaseURL     string                `json:"base_url"`
	APIKey      secretJSON            `json:"api_key"`
	Headers     map[string]secretJSON `json:"headers"`
	HealthCheck *healthCheckBody      `json:"health_check,omitempty"`
	// AttemptTimeout is left out when the provider uses settings.attempt_timeout.
	AttemptTimeout string `json:"attempt_timeout,omitempty"`
	metaJSON
}

// providerItem is what the store keeps for a provider: the key set flag is kept apart from
// last4, since a short key has no last four characters to show.
type providerItem struct {
	providerBody
	KeySet bool `json:"api_key_set,omitempty"`
}

func viewProvider(it store.ConfigItem) (any, error) {
	var b providerItem
	if err := json.Unmarshal(it.Body, &b); err != nil {
		return nil, err
	}
	headers := make(map[string]secretJSON, len(b.Headers))
	for name, l4 := range b.Headers {
		headers[name] = secretJSON{Set: true, Last4: l4}
	}
	return providerJSON{
		Name:           it.ID,
		Type:           b.Type,
		BaseURL:        b.BaseURL,
		APIKey:         secretJSON{Set: b.KeySet || b.KeyLast4 != "", Last4: b.KeyLast4},
		Headers:        headers,
		HealthCheck:    b.HealthCheck,
		AttemptTimeout: b.AttemptTimeout,
		metaJSON:       metaOf(it),
	}, nil
}

type providerCreate struct {
	Name           string           `json:"name"`
	Type           string           `json:"type"`
	BaseURL        string           `json:"base_url"`
	APIKey         string           `json:"api_key"`
	Headers        json.RawMessage  `json:"headers"`
	HealthCheck    *healthCheckBody `json:"health_check"`
	AttemptTimeout json.RawMessage  `json:"attempt_timeout"`
}

type providerPatch struct {
	Type    *string         `json:"type"`
	BaseURL *string         `json:"base_url"`
	APIKey  json.RawMessage `json:"api_key"`
	Headers json.RawMessage `json:"headers"`
	// HealthCheck is null to stop probing, and left out to keep the current one.
	HealthCheck json.RawMessage `json:"health_check"`
	// AttemptTimeout is null to use settings.attempt_timeout, and left out to keep the current one.
	AttemptTimeout json.RawMessage `json:"attempt_timeout"`
}

// parseAttemptTimeout reads a provider's attempt_timeout: a duration above zero, kept in Go's
// own spelling so the body reads the same however it was written, or "" for null.
func parseAttemptTimeout(raw json.RawMessage) (string, error) {
	if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d.String(), nil
		}
	}
	return "", invalid("attempt_timeout", "attempt_timeout must be a duration above 0s, such as 90s, or null to use settings.attempt_timeout")
}

func (h *handler) providerSpec() *itemSpec {
	return &itemSpec{
		kind: kindProviders, what: "provider", param: "name",
		view: viewProvider,
		prepare: func(raw []byte) (store.ConfigItem, error) {
			var body providerCreate
			if err := decodeBytes(raw, &body); err != nil {
				return store.ConfigItem{}, err
			}
			if !namePattern.MatchString(body.Name) {
				return store.ConfigItem{}, invalid("name", "name must be 1 to 64 letters, digits, dots, dashes or underscores")
			}
			headers, err := parseHeaders(body.Headers, false)
			if err != nil {
				return store.ConfigItem{}, err
			}
			timeout, err := parseAttemptTimeout(body.AttemptTimeout)
			if err != nil {
				return store.ConfigItem{}, err
			}
			it := store.ConfigItem{ID: body.Name}
			b := providerItem{providerBody: providerBody{Type: body.Type, BaseURL: body.BaseURL, HealthCheck: body.HealthCheck, AttemptTimeout: timeout}}
			var sp sealedProvider
			if err := h.setProviderKey(it.ID, &sp, &b, body.APIKey); err != nil {
				return it, err
			}
			if err := h.setProviderHeaders(it.ID, &sp, &b, headers); err != nil {
				return it, err
			}
			if it.Secret, it.SecretHeaders, err = sp.encode(); err != nil {
				return it, err
			}
			return it, putProvider(&it, b)
		},
		patch: func(it *store.ConfigItem, raw []byte) error {
			var body providerPatch
			if err := decodeBytes(raw, &body); err != nil {
				return err
			}
			var b providerItem
			if err := json.Unmarshal(it.Body, &b); err != nil {
				return err
			}
			sp, err := parseSealed(*it)
			if err != nil {
				return err
			}
			moved := (body.Type != nil && *body.Type != b.Type) || (body.BaseURL != nil && *body.BaseURL != b.BaseURL)
			// Otherwise a stored key could be sent to a new host by someone who never saw it.
			if moved && sp.APIKey != "" && body.APIKey == nil {
				return invalid("api_key", "send api_key again, or null to drop it, when type or base_url changes")
			}
			if moved && len(b.Headers) > 0 && body.Headers == nil {
				return invalid("headers", "send headers again, or null to drop them, when type or base_url changes")
			}
			if body.Type != nil {
				b.Type = *body.Type
			}
			if body.BaseURL != nil {
				b.BaseURL = *body.BaseURL
			}
			if body.AttemptTimeout != nil {
				if b.AttemptTimeout, err = parseAttemptTimeout(body.AttemptTimeout); err != nil {
					return err
				}
			}
			if body.APIKey != nil {
				var key *string
				if err := json.Unmarshal(body.APIKey, &key); err != nil {
					return invalid("api_key", "api_key must be a string, or null to remove it")
				}
				if err := h.setProviderKey(it.ID, &sp, &b, deref(key)); err != nil {
					return err
				}
			}
			if body.HealthCheck != nil {
				var hc *healthCheckBody
				// As strict as a create, so an unknown key is named rather than dropped.
				if err := decodeBytes(body.HealthCheck, &hc); err != nil {
					var ae *apiError
					if errors.As(err, &ae) && ae.field != "" {
						return err
					}
					return invalid("health_check", "health_check must be an object with interval and path, or null to stop probing")
				}
				b.HealthCheck = hc
			}
			if body.Headers != nil {
				headers, err := parseHeaders(body.Headers, true)
				if err != nil {
					return err
				}
				// On a move the headers sent are all the provider keeps, as with api_key.
				if moved || headers == nil {
					b.Headers, sp.Headers = nil, nil
				}
				if err := h.setProviderHeaders(it.ID, &sp, &b, headers); err != nil {
					return err
				}
			}
			if it.Secret, it.SecretHeaders, err = sp.encode(); err != nil {
				return err
			}
			return putProvider(it, b)
		},
		deletable: func(ctx context.Context, it store.ConfigItem) error {
			routes, err := h.d.Store.ListConfigItems(ctx, it.OrgID, kindRoutes)
			if err != nil {
				return err
			}
			if ids := usedBy(routes, it.ID); len(ids) > 0 {
				return &apiError{status: http.StatusConflict, code: "in_use",
					message: "provider " + it.ID + " is used by routes " + strings.Join(ids, ", ") + "; change or delete them first"}
			}
			return nil
		},
	}
}

// parseHeaders reads the headers of a request: an object of header name to string, where in
// a patch null removes a header, and null for the whole field removes them all, given back as
// a nil map. A name given twice whatever its case, and a header CheckHeaders refuses, are
// errors naming the header but never its value.
func parseHeaders(raw json.RawMessage, patch bool) (map[string]*string, error) {
	if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var in map[string]*string
	if err := json.Unmarshal(raw, &in); err != nil {
		if patch {
			return nil, invalid("headers", "headers must be an object of header name to a string, or null to remove one")
		}
		return nil, invalid("headers", "headers must be an object of header name to a string")
	}
	set := map[string]string{}
	seen := map[string]string{}
	for name, v := range in {
		canon := http.CanonicalHeaderKey(name)
		if other, ok := seen[canon]; ok {
			return nil, invalid("headers", "header %q is given twice, as %q and %q", canon, other, name)
		}
		seen[canon] = name
		switch {
		case v != nil:
			set[name] = *v
		case !patch:
			return nil, invalid("headers", "header %q must be a string", name)
		}
	}
	if err := provider.CheckHeaders(set); err != nil {
		return nil, invalid("headers", "%s", err.Error())
	}
	if in == nil {
		in = map[string]*string{}
	}
	return in, nil
}

// setProviderKey seals key into sp, or removes the key when key is empty.
func (h *handler) setProviderKey(id string, sp *sealedProvider, b *providerItem, key string) error {
	if key == "" {
		sp.APIKey, b.KeyLast4, b.KeySet = "", "", false
		return nil
	}
	sealed, err := h.seal(key, secretContext(id), "api_key")
	if err != nil {
		return err
	}
	sp.APIKey, b.KeyLast4, b.KeySet = sealed, last4(key), true
	return nil
}

// setProviderHeaders seals each header of headers into sp, replacing a stored one of the same
// name whatever its case, and removes those whose value is nil.
func (h *handler) setProviderHeaders(id string, sp *sealedProvider, b *providerItem, headers map[string]*string) error {
	for name, v := range headers {
		canon := http.CanonicalHeaderKey(name)
		for stored := range b.Headers {
			if http.CanonicalHeaderKey(stored) == canon {
				delete(b.Headers, stored)
				delete(sp.Headers, stored)
			}
		}
		if v == nil {
			continue
		}
		sealed, err := h.seal(*v, headerContext(id, name), "headers")
		if err != nil {
			return err
		}
		if b.Headers == nil {
			b.Headers = map[string]string{}
		}
		if sp.Headers == nil {
			sp.Headers = map[string]string{}
		}
		b.Headers[name], sp.Headers[name] = last4(*v), sealed
	}
	return nil
}

// seal seals a provider secret, with an answer that says what to set when there is no key.
func (h *handler) seal(plain, context, field string) (string, error) {
	sealed, err := h.d.Secrets.Seal(plain, context)
	if errors.Is(err, secrets.ErrNoKey) {
		return "", &apiError{status: http.StatusBadRequest, code: "secrets_key_missing", field: field,
			message: "provider keys and headers are stored encrypted, and no secrets_key is set; set secrets_key or TRANSPONDER_SECRETS_KEY to the same value on every replica"}
	}
	return sealed, err
}

// putProvider checks b and stores it as the item's body.
func putProvider(it *store.ConfigItem, b providerItem) error {
	spec, ok := registry.Lookup(b.Type)
	if !ok {
		return invalid("type", "type %q is not known; known types are %s", b.Type, strings.Join(registry.Types(), ", "))
	}
	if spec.NeedsBaseURL && b.BaseURL == "" {
		return invalid("base_url", "a provider of type %s needs base_url", b.Type)
	}
	if b.BaseURL != "" {
		if u, err := url.Parse(b.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return invalid("base_url", "base_url must be an http or https URL")
		}
	}
	if hc := b.HealthCheck; hc != nil {
		d, err := time.ParseDuration(hc.Interval)
		if err != nil || d < time.Second {
			return invalid("health_check.interval", "health_check.interval must be a duration of at least 1s, such as 10s")
		}
		if hc.Path != "" && !strings.HasPrefix(hc.Path, "/") {
			return invalid("health_check.path", "health_check.path must start with /")
		}
		if hc.DownAfter != nil && *hc.DownAfter < 1 {
			return invalid("health_check.down_after", "health_check.down_after must be a whole number of at least 1, or left out for 2")
		}
		if hc.UpAfter != nil && *hc.UpAfter < 1 {
			return invalid("health_check.up_after", "health_check.up_after must be a whole number of at least 1, or left out for 1")
		}
		hc.Interval = d.String()
	}
	raw, err := json.Marshal(b)
	it.Body = raw
	return err
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
