package server

import (
	"encoding/json"
	"net/http"
	"slices"
)

type wireModel struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

// models lists the route names the caller may use, without asking any provider.
func (g *gateway) models(w http.ResponseWriter, r *http.Request) {
	c := g.begin(w, r, "models")
	if c == nil {
		return
	}
	names := c.router.ModelsFor(c.id)
	data := make([]wireModel, len(names))
	for i, n := range names {
		data[i] = wireModel{ID: n, Object: "model", OwnedBy: "transponder"}
	}
	body, err := json.Marshal(struct {
		Object string      `json:"object"`
		Data   []wireModel `json:"data"`
	}{"list", data})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "api_error", "", "", "could not encode the model list")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body) //nolint:gosec // JSON we encoded, served as application/json
}

// model answers the SDKs' models.retrieve with one item of the caller's list. A name the list
// does not have is 404 whether or not a route serves it, so it shows nothing about routes the
// caller may not use.
func (g *gateway) model(w http.ResponseWriter, r *http.Request) {
	c := g.begin(w, r, "models")
	if c == nil {
		return
	}
	name := r.PathValue("model")
	if !slices.Contains(c.router.ModelsFor(c.id), name) {
		c.fail(w, http.StatusNotFound, "invalid_request_error", "model_not_found", "model", "model "+name+" is not in your model list")
		return
	}
	body, err := json.Marshal(wireModel{ID: name, Object: "model", OwnedBy: "transponder"})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "api_error", "", "", "could not encode the model")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body) //nolint:gosec // JSON we encoded, served as application/json
}
