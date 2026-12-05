package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/raven-clown/transponder/internal/secrets"
	"github.com/raven-clown/transponder/internal/store"
)

// sealedProvider is what the secret of a provider made through the API holds. Without headers
// it is the sealed api_key alone, as before headers existed, so a row without them reads the
// same on an older version. With headers it is this struct as JSON, which an older version
// cannot open, so the docs say to remove such headers before going back to one. A sealed value starts with
// "v1.", so a secret that starts with "{" is always the JSON form.
type sealedProvider struct {
	APIKey string `json:"api_key,omitempty"`
	// Headers maps a header name, as given, to its sealed value.
	Headers map[string]string `json:"headers,omitempty"`
}

func parseSealed(s string) (sealedProvider, error) {
	if !strings.HasPrefix(s, "{") {
		return sealedProvider{APIKey: s}, nil
	}
	var sp sealedProvider
	if err := json.Unmarshal([]byte(s), &sp); err != nil {
		return sp, fmt.Errorf("reading the sealed secrets: %w", err)
	}
	return sp, nil
}

func (sp sealedProvider) encode() (string, error) {
	if len(sp.Headers) == 0 {
		return sp.APIKey, nil
	}
	raw, err := json.Marshal(sp) //nolint:gosec // every value is sealed; this goes to the secret column only
	return string(raw), err
}

// headerContext binds a sealed header value to its provider and header, so a value cannot be
// moved to another header or provider.
func headerContext(provider, name string) string {
	return secretContext(provider) + "/headers/" + http.CanonicalHeaderKey(name)
}

// wrongKeyHint is added when a stored secret does not open with the configured key.
const wrongKeyHint = "; if secrets_key changed, set previous_secrets_key to the old key and run transponder secrets rotate"

// openProvider opens the key and header values of a provider made through the API.
func openProvider(box *secrets.Box, it store.ConfigItem) (string, map[string]string, error) {
	sp, err := parseSealed(it.Secret)
	if err != nil {
		return "", nil, fmt.Errorf("provider %q: %w", it.ID, err)
	}
	wrap := func(what string, err error) error {
		if errors.Is(err, secrets.ErrWrongKey) {
			return fmt.Errorf("provider %q %s: %w%s", it.ID, what, err, wrongKeyHint)
		}
		return fmt.Errorf("provider %q %s: %w", it.ID, what, err)
	}
	var key string
	if sp.APIKey != "" {
		if key, err = box.Open(sp.APIKey, secretContext(it.ID)); err != nil {
			return "", nil, wrap("api_key", err)
		}
	}
	var headers map[string]string
	for name, sealed := range sp.Headers {
		v, err := box.Open(sealed, headerContext(it.ID, name))
		if err != nil {
			return "", nil, wrap(fmt.Sprintf("header %q", name), err)
		}
		if headers == nil {
			headers = make(map[string]string, len(sp.Headers))
		}
		headers[name] = v
	}
	return key, headers, nil
}

// resealProvider seals the key and header values of it again under box's current key, and
// reports whether any of them was under another key.
func resealProvider(box *secrets.Box, it store.ConfigItem) (string, bool, error) {
	sp, err := parseSealed(it.Secret)
	if err != nil {
		return "", false, fmt.Errorf("provider %q: %w", it.ID, err)
	}
	var changed bool
	if sp.APIKey != "" {
		sealed, c, err := box.Reseal(sp.APIKey, secretContext(it.ID))
		if err != nil {
			return "", false, fmt.Errorf("provider %q api_key: %w", it.ID, err)
		}
		sp.APIKey, changed = sealed, changed || c
	}
	for name, v := range sp.Headers {
		sealed, c, err := box.Reseal(v, headerContext(it.ID, name))
		if err != nil {
			return "", false, fmt.Errorf("provider %q header %q: %w", it.ID, name, err)
		}
		sp.Headers[name], changed = sealed, changed || c
	}
	out, err := sp.encode()
	return out, changed, err
}
