package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/raven-clown/transponder/internal/provider/echo"
	"github.com/raven-clown/transponder/internal/router"
)

func TestListModels(t *testing.T) {
	e := setupRoutes(t, []router.Route{
		{Match: "fast", Targets: []router.Target{{Provider: echo.New("echo"), Type: "echo", Model: "small"}}},
		{Match: "*", Targets: []router.Target{{Provider: echo.New("echo"), Type: "echo"}}},
	})
	res, err := e.doPath(http.MethodGet, "/v1/models", e.auth(), "")
	if err != nil {
		t.Fatal(err)
	}
	if res.status != http.StatusOK || res.header.Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, headers %v", res.status, res.header)
	}
	want := `{"object":"list","data":[{"id":"fast","object":"model","created":0,"owned_by":"transponder"}]}`
	if string(res.body) != want {
		t.Fatalf("body %s", res.body)
	}

	res, err = e.doPath(http.MethodGet, "/v1/models", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.status != http.StatusUnauthorized || errorCode(t, res) != "invalid_api_key" {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
}

func TestListModelsEmpty(t *testing.T) {
	e := setup(t, echo.New("echo"))
	res, err := e.doPath(http.MethodGet, "/v1/models", e.auth(), "")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Object string            `json:"object"`
		Data   []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(res.body, &body); err != nil || body.Object != "list" || body.Data == nil || len(body.Data) != 0 {
		t.Fatalf("body %s: %v", res.body, err)
	}
}

// GET /v1/models/{model} answers one item of the caller's list, and 404 for any other name, so
// a route the caller may not use looks the same as one that does not exist.
func TestRetrieveModel(t *testing.T) {
	platform, err := router.ParseAccess([]string{"team:platform"})
	if err != nil {
		t.Fatal(err)
	}
	target := []router.Target{{Provider: echo.New("echo"), Type: "echo"}}
	e := setupRoutes(t, []router.Route{
		{Match: "fast", Targets: target},
		{Match: "meta-llama/Llama-3.1-8B", Targets: target},
		{Match: "team-only", Access: platform, Targets: target},
		{Match: "claude-*", Targets: target},
	})
	for _, tt := range []struct {
		name, model string
		status      int
		want        string // body for a 200, error code otherwise
	}{
		{"listed", "fast", http.StatusOK, `{"id":"fast","object":"model","created":0,"owned_by":"transponder"}`},
		{"name with a slash", "meta-llama/Llama-3.1-8B", http.StatusOK, `{"id":"meta-llama/Llama-3.1-8B","object":"model","created":0,"owned_by":"transponder"}`},
		{"refused by allow", "team-only", http.StatusNotFound, "model_not_found"},
		{"served by a glob, not listed", "claude-test", http.StatusNotFound, "model_not_found"},
		{"unknown", "other", http.StatusNotFound, "model_not_found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res, err := e.doPath(http.MethodGet, "/v1/models/"+tt.model, e.auth(), "")
			if err != nil {
				t.Fatal(err)
			}
			if res.status != tt.status {
				t.Fatalf("status %d: %s", res.status, res.body)
			}
			if tt.status == http.StatusOK {
				if res.header.Get("Content-Type") != "application/json" || string(res.body) != tt.want {
					t.Fatalf("headers %v, body %s", res.header, res.body)
				}
			} else if code := errorCode(t, res); code != tt.want || !strings.Contains(string(res.body), "model "+tt.model+" is not in your model list") {
				t.Fatalf("code %q: %s", code, res.body)
			}
		})
	}

	res, err := e.doPath(http.MethodGet, "/v1/models/fast", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.status != http.StatusUnauthorized || errorCode(t, res) != "invalid_api_key" {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
}
