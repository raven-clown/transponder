package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/store"
)

const kindKeys = "keys"

var namePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type keyJSON struct {
	Name          string   `json:"name"`
	Role          string   `json:"role"`
	Teams         []string `json:"teams"`
	Disabled      bool     `json:"disabled"`
	ExpiresAt     *string  `json:"expires_at"`
	Last4         string   `json:"last4"`
	Version       int64    `json:"version"`
	Source        string   `json:"source"`
	ManagedByFile bool     `json:"managed_by_file"`
	CreatedAt     string   `json:"created_at"`
	UpdatedAt     string   `json:"updated_at"`
}

type keyWithSecretJSON struct {
	keyJSON
	Secret string `json:"secret"`
}

func toKeyJSON(k store.APIKey) keyJSON {
	teams := k.Teams
	if teams == nil {
		teams = []string{}
	}
	role, err := auth.ParseRole(k.Role)
	if err != nil {
		role = auth.RoleMember
	}
	return keyJSON{
		Name:          k.Name,
		Role:          string(role),
		Teams:         teams,
		Disabled:      k.Disabled,
		ExpiresAt:     optTime(k.ExpiresAt),
		Last4:         k.Last4,
		Version:       k.Version,
		Source:        k.Source,
		ManagedByFile: k.Source == store.SourceFile,
		CreatedAt:     formatTime(k.CreatedAt),
		UpdatedAt:     formatTime(k.UpdatedAt),
	}
}

func (h *handler) listKeys(w http.ResponseWriter, r *http.Request) {
	p, err := readPage(r)
	if err != nil {
		h.fail(w, r, "keys", err)
		return
	}
	id, _ := auth.FromContext(r.Context())
	keys, err := h.d.Store.ListKeys(r.Context(), orgOf(id))
	if err != nil {
		h.fail(w, r, "keys", err)
		return
	}
	items := make([]keyJSON, 0, len(keys))
	for _, k := range keys {
		items = append(items, toKeyJSON(k))
	}
	writeJSON(w, http.StatusOK, keyPage(items, p, func(k keyJSON) string { return k.Name }))
}

func (h *handler) getKey(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.FromContext(r.Context())
	k, err := h.d.Store.KeyByName(r.Context(), orgOf(id), r.PathValue("name"))
	if err != nil {
		h.fail(w, r, "key "+r.PathValue("name"), err)
		return
	}
	writeVersioned(w, http.StatusOK, k.Version, toKeyJSON(k))
}

type keyCreate struct {
	Name      string          `json:"name"`
	Role      string          `json:"role"`
	Teams     []string        `json:"teams"`
	Disabled  bool            `json:"disabled"`
	ExpiresAt json.RawMessage `json:"expires_at"`
}

func (h *handler) createKey(w http.ResponseWriter, r *http.Request) {
	var body keyCreate
	if err := decode(w, r, &body); err != nil {
		h.fail(w, r, "key", err)
		return
	}
	if !namePattern.MatchString(body.Name) {
		h.fail(w, r, "key", invalid("name", "name must be 1 to 64 letters, digits, dots, dashes or underscores"))
		return
	}
	role, err := auth.ParseRole(body.Role)
	if err != nil {
		h.fail(w, r, "key", invalid("role", "role must be admin, viewer or member"))
		return
	}
	expires, err := readExpiry(body.ExpiresAt)
	if err != nil {
		h.fail(w, r, "key", err)
		return
	}
	if err := CheckExpiry(expires, h.d.Now()); err != nil {
		h.fail(w, r, "key", err)
		return
	}
	teams, err := readTeams(body.Teams)
	if err != nil {
		h.fail(w, r, "key", err)
		return
	}
	plain, hash, last4, err := auth.NewKey()
	if err != nil {
		h.fail(w, r, "key", err)
		return
	}
	id, _ := auth.FromContext(r.Context())
	now := h.d.Now()
	k := store.APIKey{
		OrgID:     orgOf(id),
		Name:      body.Name,
		Hash:      hash,
		Last4:     last4,
		Role:      string(role),
		Teams:     teams,
		Disabled:  body.Disabled,
		ExpiresAt: expires,
		CreatedAt: now,
		UpdatedAt: now,
		Source:    store.SourceAPI,
	}
	var created store.APIKey
	if err := h.commit(r, keyCreation(h.d.Store, k, &created)); err != nil {
		h.fail(w, r, "key "+k.Name, err)
		return
	}
	writeVersioned(w, http.StatusCreated, created.Version, keyWithSecretJSON{toKeyJSON(created), plain})
}

// ValidKeyName reports whether name can name a key: 1 to 64 letters, digits, dots, dashes or
// underscores.
func ValidKeyName(name string) bool { return namePattern.MatchString(name) }

// CheckExpiry refuses an expiry that is not after now, for the admin API and transponder keys
// create alike. The zero time means no expiry and passes.
func CheckExpiry(expires, now time.Time) error {
	if !expires.IsZero() && !expires.After(now) {
		return invalid("expires_at", "expires_at is in the past; a key that has expired cannot be used")
	}
	return nil
}

// CreateKey stores k with an audit record by actor in one config write, as the API does, for
// a caller outside it such as transponder keys create. A name in use is store.ErrConflict.
func CreateKey(ctx context.Context, st Store, k store.APIKey, actor string) (store.APIKey, error) {
	var created store.APIKey
	// Through the same path as commit, without the request's identity and reload.
	err := writeAudited(ctx, st, store.AuditRecord{OrgID: k.OrgID, Time: k.CreatedAt, Actor: actor}, keyCreation(st, k, &created))
	return created, err
}

// keyCreation is the write that stores k and reads it back into created, for the API and
// CreateKey alike, so a key made either way has the same audit record.
func keyCreation(st Store, k store.APIKey, created *store.APIKey) change {
	return change{kind: kindKeys, resource: k.Name, action: actionCreate, apply: func(ctx context.Context) (any, any, error) {
		if err := st.CreateKey(ctx, k); err != nil {
			return nil, nil, err
		}
		var err error
		if *created, err = st.KeyByName(ctx, k.OrgID, k.Name); err != nil {
			return nil, nil, err
		}
		return nil, toKeyJSON(*created), nil
	}}
}

type keyPatch struct {
	Role      *string         `json:"role"`
	Teams     *[]string       `json:"teams"`
	Disabled  *bool           `json:"disabled"`
	ExpiresAt json.RawMessage `json:"expires_at"`
}

func (h *handler) updateKey(w http.ResponseWriter, r *http.Request) {
	version, err := ifMatch(r)
	if err != nil {
		h.fail(w, r, "key", err)
		return
	}
	var body keyPatch
	if err := decode(w, r, &body); err != nil {
		h.fail(w, r, "key", err)
		return
	}
	var role auth.Role
	if body.Role != nil {
		if role, err = auth.ParseRole(*body.Role); err != nil || *body.Role == "" {
			h.fail(w, r, "key", invalid("role", "role must be admin, viewer or member"))
			return
		}
	}
	var teams []string
	if body.Teams != nil {
		if teams, err = readTeams(*body.Teams); err != nil {
			h.fail(w, r, "key", err)
			return
		}
	}
	expires, err := readExpiry(body.ExpiresAt)
	if err != nil {
		h.fail(w, r, "key", err)
		return
	}
	name := r.PathValue("name")
	updated, err := h.changeKey(r, name, version, actionUpdate, func(k *store.APIKey) {
		if body.Role != nil {
			k.Role = string(role)
		}
		if body.Teams != nil {
			k.Teams = teams
		}
		if body.Disabled != nil {
			k.Disabled = *body.Disabled
		}
		if body.ExpiresAt != nil {
			k.ExpiresAt = expires
		}
	})
	if err != nil {
		h.fail(w, r, "key "+name, err)
		return
	}
	writeVersioned(w, http.StatusOK, updated.Version, toKeyJSON(updated))
}

func (h *handler) rotateKey(w http.ResponseWriter, r *http.Request) {
	version, err := ifMatch(r)
	if err != nil {
		h.fail(w, r, "key", err)
		return
	}
	plain, hash, last4, err := auth.NewKey()
	if err != nil {
		h.fail(w, r, "key", err)
		return
	}
	name := r.PathValue("name")
	updated, err := h.changeKey(r, name, version, actionRotate, func(k *store.APIKey) {
		k.Hash, k.Last4 = hash, last4
	})
	if err != nil {
		h.fail(w, r, "key "+name, err)
		return
	}
	writeVersioned(w, http.StatusOK, updated.Version, keyWithSecretJSON{toKeyJSON(updated), plain})
}

// changeKey reads the key, checks it may be changed, applies edit and stores it, all in one
// transaction with the audit record.
func (h *handler) changeKey(r *http.Request, name string, version int64, action string, edit func(*store.APIKey)) (store.APIKey, error) {
	id, _ := auth.FromContext(r.Context())
	var updated store.APIKey
	err := h.commit(r, change{kind: kindKeys, resource: name, action: action,
		apply: func(ctx context.Context) (any, any, error) {
			k, err := h.editable(ctx, orgOf(id), name, version)
			if err != nil {
				return nil, nil, err
			}
			before := toKeyJSON(k)
			wasAdmin, oldEnd := h.usableAdmin(k), lifeEnd(k)
			edit(&k)
			k.UpdatedAt = h.d.Now()
			if updated, err = h.d.Store.UpdateKey(ctx, k, k.Version); err != nil {
				return nil, nil, err
			}
			// An expiry brought closer shortens the key's life as disabling it does, just later.
			// Compared in the milliseconds the store keeps, so the key cannot count for itself.
			shortened := wasAdmin && (!h.usableAdmin(updated) || lifeEnd(updated).UnixMilli() < oldEnd.UnixMilli())
			if err := h.keepAnAdmin(ctx, k.OrgID, shortened, oldEnd); err != nil {
				return nil, nil, err
			}
			return before, toKeyJSON(updated), nil
		}})
	return updated, err
}

// usableAdmin reports whether k can call every admin API operation now.
func (h *handler) usableAdmin(k store.APIKey) bool {
	return k.Role == string(auth.RoleAdmin) && !k.Disabled && (k.ExpiresAt.IsZero() || k.ExpiresAt.After(h.d.Now()))
}

// forever stands for the end of a key with no expiry.
var forever = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// lifeEnd is when k stops working by its expiry, or forever when it has none.
func lifeEnd(k store.APIKey) time.Time {
	if k.ExpiresAt.IsZero() {
		return forever
	}
	return k.ExpiresAt
}

// keepAnAdmin runs inside a key write's transaction, after the write, and refuses a write that
// shortened the life of a usable admin key when no admin key is left at oldEnd, the end that key
// had. Checking now only would let two writes, each leaving the other key, end with every
// admin key expiring. The count is read in the transaction, which config writes take one at a
// time, so two admins removing each other's keys cannot both pass.
// With a role mapping that names admin, someone is expected to sign in as admin, so a key is
// not needed.
func (h *handler) keepAnAdmin(ctx context.Context, org string, shortened bool, oldEnd time.Time) error {
	if !shortened || h.d.OIDC != nil && h.d.OIDC.MapsAdmin() {
		return nil
	}
	// The key's last working millisecond, so another key that ends at the same instant counts.
	has, err := h.d.Store.HasAdminKey(ctx, org, oldEnd.Truncate(time.Millisecond).Add(-time.Millisecond))
	if err != nil {
		return err
	}
	if !has {
		return &apiError{status: http.StatusConflict, code: "last_admin",
			message: "this would leave no usable admin key; create another admin key first"}
	}
	return nil
}

func (h *handler) deleteKey(w http.ResponseWriter, r *http.Request) {
	version, err := ifMatch(r)
	if err != nil {
		h.fail(w, r, "key", err)
		return
	}
	id, _ := auth.FromContext(r.Context())
	name := r.PathValue("name")
	err = h.commit(r, change{kind: kindKeys, resource: name, action: actionDelete,
		apply: func(ctx context.Context) (any, any, error) {
			k, err := h.editable(ctx, orgOf(id), name, version)
			if err != nil {
				return nil, nil, err
			}
			if err := h.d.Store.DeleteKey(ctx, k.OrgID, k.Name, k.Version); err != nil {
				return nil, nil, err
			}
			return toKeyJSON(k), nil, h.keepAnAdmin(ctx, k.OrgID, h.usableAdmin(k), lifeEnd(k))
		}})
	if err != nil {
		h.fail(w, r, "key "+name, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// editable reads a key inside the write's transaction and refuses one from the file or one
// whose version is not the one the caller read.
func (h *handler) editable(ctx context.Context, org, name string, version int64) (store.APIKey, error) {
	k, err := h.d.Store.KeyByName(ctx, org, name)
	if err != nil {
		return k, err
	}
	if k.Source == store.SourceFile {
		return k, managedByFile("key " + name)
	}
	if version > 0 && k.Version != version {
		return k, store.ErrVersionConflict
	}
	return k, nil
}

func managedByFile(what string) *apiError {
	return &apiError{status: http.StatusConflict, code: "managed_by_file",
		message: what + " is declared in the YAML file; change it there"}
}

// readExpiry reads an optional RFC 3339 time, where null or absent is no expiry.
// An explicit zero timestamp is refused so it cannot pass for "no expiry".
func readExpiry(raw json.RawMessage) (time.Time, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return time.Time{}, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return time.Time{}, invalid("expires_at", "expires_at must be an RFC 3339 time or null")
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, invalid("expires_at", "expires_at must be an RFC 3339 time or null")
	}
	if t.IsZero() {
		return time.Time{}, invalid("expires_at", "expires_at must not be the zero time; use null for no expiry")
	}
	return t, nil
}

func readTeams(teams []string) ([]string, error) {
	for _, t := range teams {
		if t == "" {
			return nil, invalid("teams", "teams must not hold an empty name")
		}
	}
	if len(teams) == 0 {
		return nil, nil
	}
	return teams, nil
}

// SetKeyDisabled sets the disabled flag of the key name in org with an audit record by actor,
// in one config write, for transponder keys disable and enable. Like CreateKey it skips the
// last_admin check and the reload. A key from the YAML file is refused, as the API refuses it.
func SetKeyDisabled(ctx context.Context, st Store, org, name string, disabled bool, now time.Time, actor string) (store.APIKey, error) {
	var updated store.APIKey
	err := writeAudited(ctx, st, store.AuditRecord{OrgID: org, Time: now, Actor: actor}, change{kind: kindKeys, resource: name, action: actionUpdate,
		apply: func(ctx context.Context) (any, any, error) {
			k, err := st.KeyByName(ctx, org, name)
			if err != nil {
				return nil, nil, err
			}
			if k.Source == store.SourceFile {
				return nil, nil, managedByFile("key " + name)
			}
			before := toKeyJSON(k)
			k.Disabled = disabled
			k.UpdatedAt = now
			if updated, err = st.UpdateKey(ctx, k, k.Version); err != nil {
				return nil, nil, err
			}
			return before, toKeyJSON(updated), nil
		}})
	return updated, err
}
