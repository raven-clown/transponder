package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/raven-clown/transponder/internal/secrets"
	"github.com/raven-clown/transponder/internal/store"
)

// sealedProvider holds the sealed values of a provider made through the API. APIKey goes to the
// secret column as it always has, and Headers to secret_headers, so a version without headers
// still opens the key and only leaves the headers out.
type sealedProvider struct {
	APIKey string
	// Headers maps a header name, as given, to its sealed value.
	Headers map[string]string
}

// parseSealed keeps only the header values whose names the body still lists. An older version
// writes the body back without them and leaves secret_headers alone, so a value it dropped,
// perhaps while moving the provider to another host, is not sent.
func parseSealed(it store.ConfigItem) (sealedProvider, error) {
	sp := sealedProvider{APIKey: it.Secret}
	if it.SecretHeaders == "" {
		return sp, nil
	}
	var all map[string]string
	if err := json.Unmarshal([]byte(it.SecretHeaders), &all); err != nil {
		return sp, fmt.Errorf("reading the sealed headers: %w", err)
	}
	var b providerBody
	if err := json.Unmarshal(it.Body, &b); err != nil {
		return sp, err
	}
	for name, v := range all {
		if _, ok := b.Headers[name]; !ok {
			continue
		}
		if sp.Headers == nil {
			sp.Headers = make(map[string]string, len(b.Headers))
		}
		sp.Headers[name] = v
	}
	return sp, nil
}

// encode returns the values of the secret and secret_headers columns.
func (sp sealedProvider) encode() (secret, headers string, err error) {
	if len(sp.Headers) == 0 {
		return sp.APIKey, "", nil
	}
	raw, err := json.Marshal(sp.Headers)
	return sp.APIKey, string(raw), err
}

// headerContext binds a sealed header value to its provider and header, so a value cannot be
// moved to another header or provider.
func headerContext(provider, name string) string {
	return secretContext(provider) + "/headers/" + http.CanonicalHeaderKey(name)
}

// wrongKeyHint is added when a stored secret does not open with the configured key.
const wrongKeyHint = "; if secrets_key changed, set previous_secrets_key to the old key and run transponder secrets rotate"

// wrongKeyHeaderHint is added for a header value. A rotate by a version without provider headers
// seals only the key again, so the old key may be gone; then the header can only be dropped and
// set again.
const wrongKeyHeaderHint = wrongKeyHint + " with a version that has provider headers, or, without the old key, " +
	`PATCH the provider with "headers": null and set the headers again`

// lostHeaderError is a header value that opens with no key while the provider's key does, as
// after a rotate by a version that sealed only the keys. Runtime makes only that provider unusable instead of failing the
// whole config, since the value cannot come back without the old key.
type lostHeaderError struct{ error }

func (e lostHeaderError) Unwrap() error { return e.error }

// openProvider opens the key and header values of a provider made through the API.
func openProvider(box *secrets.Box, it store.ConfigItem) (string, map[string]string, error) {
	sp, err := parseSealed(it)
	if err != nil {
		return "", nil, fmt.Errorf("provider %q: %w", it.ID, err)
	}
	wrap := func(what, hint string, err error) error {
		if errors.Is(err, secrets.ErrWrongKey) {
			return fmt.Errorf("provider %q %s: %w%s", it.ID, what, err, hint)
		}
		return fmt.Errorf("provider %q %s: %w", it.ID, what, err)
	}
	var key string
	if sp.APIKey != "" {
		if key, err = box.Open(sp.APIKey, secretContext(it.ID)); err != nil {
			return "", nil, wrap("api_key", wrongKeyHint, err)
		}
	}
	var headers map[string]string
	for name, sealed := range sp.Headers {
		v, err := box.Open(sealed, headerContext(it.ID, name))
		if err != nil {
			err = wrap(fmt.Sprintf("header %q", name), wrongKeyHeaderHint, err)
			// Only a key that opened while its header did not is an older version's rotate.
			// Without one, a wrong secrets_key looks the same, and must stop the load.
			if errors.Is(err, secrets.ErrWrongKey) && sp.APIKey != "" {
				err = lostHeaderError{err}
			}
			return "", nil, err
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
func resealProvider(box *secrets.Box, it store.ConfigItem) (store.ConfigItem, bool, error) {
	sp, err := parseSealed(it)
	if err != nil {
		return it, false, fmt.Errorf("provider %q: %w", it.ID, err)
	}
	var changed bool
	if sp.APIKey != "" {
		sealed, c, err := box.Reseal(sp.APIKey, secretContext(it.ID))
		if err != nil {
			return it, false, fmt.Errorf("provider %q api_key: %w", it.ID, err)
		}
		sp.APIKey, changed = sealed, changed || c
	}
	for name, v := range sp.Headers {
		sealed, c, err := box.Reseal(v, headerContext(it.ID, name))
		if err != nil {
			if errors.Is(err, secrets.ErrWrongKey) {
				return it, false, fmt.Errorf("provider %q header %q: %w%s", it.ID, name, err, wrongKeyHeaderHint)
			}
			return it, false, fmt.Errorf("provider %q header %q: %w", it.ID, name, err)
		}
		sp.Headers[name], changed = sealed, changed || c
	}
	it.Secret, it.SecretHeaders, err = sp.encode()
	return it, changed, err
}
