package admin

import (
	"net/http"

	"github.com/raven-clown/transponder/internal/router"
)

type statusJSON struct {
	Version       string           `json:"version"`
	StartedAt     string           `json:"started_at"`
	UptimeSeconds int64            `json:"uptime_seconds"`
	Store         storeStatusJSON  `json:"store"`
	Config        configStatusJSON `json:"config"`
	Cooldowns     []cooldownJSON   `json:"cooldowns"`
	Upstreams     []upstreamJSON   `json:"upstreams"`
	OIDC          *oidcStatusJSON  `json:"oidc,omitempty"`
}

type upstreamJSON struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	InFlight int    `json:"in_flight"`
	// MaxConcurrency and Queued are shown for a target with a cap.
	MaxConcurrency int  `json:"max_concurrency,omitempty"`
	Queued         *int `json:"queued,omitempty"`
	// The rest is set for a provider with a health check only.
	Up          *bool   `json:"up,omitempty"`
	CheckedAt   *string `json:"checked_at,omitempty"`
	LastFailure string  `json:"last_failure,omitempty"`
}

func upstreamOf(u router.Upstream) upstreamJSON {
	out := upstreamJSON{Provider: u.Provider, Model: u.Model, InFlight: u.InFlight}
	if u.MaxConcurrency > 0 {
		out.MaxConcurrency, out.Queued = u.MaxConcurrency, &u.Queued
	}
	if h := u.Health; h != nil {
		out.Up, out.CheckedAt, out.LastFailure = &h.Up, optTime(h.CheckedAt), h.LastFailure
	}
	return out
}

type oidcStatusJSON struct {
	Issuer      string  `json:"issuer"`
	Keys        int     `json:"keys"`
	FetchedAt   *string `json:"fetched_at,omitempty"`
	LastError   string  `json:"last_error,omitempty"`
	LastErrorAt *string `json:"last_error_at,omitempty"`
}

type cooldownJSON struct {
	Route    string `json:"route"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Failures int    `json:"failures"`
	Until    string `json:"until"`
}

type storeStatusJSON struct {
	Kind    string `json:"kind"`
	Healthy bool   `json:"healthy"`
	Error   string `json:"error,omitempty"`
}

type configStatusJSON struct {
	Version       int64   `json:"version"`
	LoadedAt      string  `json:"loaded_at"`
	ReloadFailed  bool    `json:"reload_failed"`
	FailedVersion int64   `json:"failed_version,omitempty"`
	Error         string  `json:"error,omitempty"`
	FailedAt      *string `json:"failed_at,omitempty"`
}

func (h *handler) status(w http.ResponseWriter, r *http.Request) {
	now := h.d.Now()
	out := statusJSON{
		Version:       h.d.Version,
		StartedAt:     formatTime(h.d.Started),
		UptimeSeconds: int64(now.Sub(h.d.Started).Seconds()),
		Store:         storeStatusJSON{Kind: h.d.StoreKind, Healthy: true},
		Cooldowns:     []cooldownJSON{},
		Upstreams:     []upstreamJSON{},
	}
	if rt := h.router(); rt != nil {
		for _, c := range rt.Cooldowns() {
			out.Cooldowns = append(out.Cooldowns, cooldownJSON{
				Route: c.Route, Provider: c.Provider, Model: c.Model,
				Failures: c.Failures, Until: formatTime(c.Until),
			})
		}
		for _, u := range rt.Upstreams() {
			out.Upstreams = append(out.Upstreams, upstreamOf(u))
		}
	}
	if h.d.OIDC != nil {
		st := h.d.OIDC.KeyState()
		out.OIDC = &oidcStatusJSON{
			Issuer:      st.Issuer,
			Keys:        st.Keys,
			FetchedAt:   optTime(st.FetchedAt),
			LastError:   st.LastError,
			LastErrorAt: optTime(st.LastErrorAt),
		}
	}
	if err := h.d.Store.Ping(r.Context()); err != nil {
		out.Store.Healthy, out.Store.Error = false, err.Error()
	}
	if h.d.Reload != nil {
		st := h.d.Reload.Status()
		out.Config = configStatusJSON{
			Version:       st.Version,
			LoadedAt:      formatTime(st.LoadedAt),
			ReloadFailed:  st.Failed,
			FailedVersion: st.FailedVersion,
			Error:         st.Error,
		}
		if st.Failed {
			out.Config.FailedAt = optTime(st.FailedAt)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// router is the router this replica serves with, or nil.
func (h *handler) router() *router.Router {
	if h.d.Router == nil {
		return nil
	}
	return h.d.Router()
}

type resolveJSON struct {
	Route   string              `json:"route"`
	Targets []resolveTargetJSON `json:"targets"`
}

type resolveTargetJSON struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Tier     int    `json:"tier"`
	Weight   int    `json:"weight"`
}

// resolve shows the route a model name matches and its targets in the order this replica
// would try them now.
func (h *handler) resolve(w http.ResponseWriter, r *http.Request) {
	model := r.URL.Query().Get("model")
	if model == "" {
		writeError(w, http.StatusBadRequest, "invalid", "model", "model names the model to resolve")
		return
	}
	var plan router.Plan
	err := router.ErrNoRoute
	if rt := h.router(); rt != nil {
		plan, err = rt.Plan(model)
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "no_route", "model", "no route matches the model")
		return
	}
	out := resolveJSON{Route: plan.Route, Targets: make([]resolveTargetJSON, 0, len(plan.Targets))}
	for _, t := range plan.Targets {
		out.Targets = append(out.Targets, resolveTargetJSON{Provider: t.Provider.Name(), Model: t.Model, Tier: t.Tier, Weight: t.Weight})
	}
	writeJSON(w, http.StatusOK, out)
}
