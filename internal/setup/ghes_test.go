// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package setup

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/github"
)

// TestManifestFlowGHES runs the manifest flow against a fake GitHub
// Enterprise Server: the web pages at the host root, the REST API under
// /api/v3 (docs/ghes.md).
func TestManifestFlowGHES(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v3/users/acme":
			json.NewEncoder(w).Encode(map[string]any{"login": "acme", "type": "Organization"})
		case r.Method == "POST" && r.URL.Path == "/api/v3/app-manifests/abc123/conversions":
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{
				"id": 7, "slug": "jobvm-p", "pem": "-----BEGIN RSA PRIVATE KEY-----", "webhook_secret": "whs",
				"owner": map[string]any{"login": "acme", "type": "Organization"},
			})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	host, err := github.ParseHost(srv.URL)
	if err != nil || host.Kind() != github.GHES {
		t.Fatalf("host %v %v", host, err)
	}

	store := &memStore{}
	h := &Handler{
		Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p",
		APIURL: host.API(), WebURL: host.Web(), Store: store,
		Log: quiet(), Owners: []string{"acme"}, Expires: time.Now().Add(TokenLifetime),
	}
	c := newClient(t, h)
	c.login("tok")
	rec := c.get("/setup")
	if rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' "+srv.URL+";") {
		t.Errorf("CSP must allow the GHES origin: %s", csp)
	}
	action, _ := formOf(t, rec.Body.String())
	if action.Scheme+"://"+action.Host != srv.URL || action.Path != "/organizations/acme/settings/apps/new" {
		t.Errorf("action %s, want %s/organizations/acme/settings/apps/new", action, srv.URL)
	}
	rec = c.get("/setup/callback?code=abc123&state=" + action.Query().Get("state"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), srv.URL+"/apps/jobvm-p/installations/new") {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body)
	}
	if len(store.saved) != 1 || store.saved[0].AppID != 7 {
		t.Errorf("saved %+v", store.saved)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"GET /api/v3/users/acme", "POST /api/v3/app-manifests/abc123/conversions"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Errorf("calls %v, want %v", paths, want)
	}
}

// TestStartFormGHECom checks the form of the console for a GHE.com
// subdomain: the web host is SUBDOMAIN.ghe.com.
func TestStartFormGHECom(t *testing.T) {
	host := github.MustHost("octocorp.ghe.com")
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p",
		APIURL: host.API(), WebURL: host.Web(), Log: quiet(), Expires: time.Now().Add(TokenLifetime)}
	action, _, _, err := h.StartForm(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(action, "https://octocorp.ghe.com/settings/apps/new?state=") {
		t.Errorf("action %s", action)
	}
}
