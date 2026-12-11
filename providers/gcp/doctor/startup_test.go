// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// startupServer answers /status with 200 and /healthz/startup with code.
func startupServer(t *testing.T, code int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz/startup" {
			w.WriteHeader(code)
			return
		}
		fmt.Fprintln(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// controllerTemplate returns the template of the controller service in
// the fake, to change it.
func controllerTemplate(f *fakeAPI) map[string]any {
	svc := f.resp["GET "+runAPI+"projects/p1/locations/us-central1/services/jobvm-controller"].(map[string]any)
	return svc["template"].(map[string]any)
}

// withStartup gives the controller service the startup probe and min
// warm instances.
func withStartup(f *fakeAPI, probe bool, min int) {
	tpl := controllerTemplate(f)
	if min > 0 {
		tpl["scaling"] = map[string]any{"minInstanceCount": min}
	}
	if probe {
		ctr := tpl["containers"].([]any)[0].(map[string]any)
		ctr["startupProbe"] = map[string]any{"httpGet": map[string]any{"path": "/healthz/startup"}, "periodSeconds": 2}
	}
}

func TestControllerStartup(t *testing.T) {
	cases := []struct {
		name  string
		probe bool
		min   int
		code  int
		want  provider.Status
		sub   string
	}{
		{"probe and route", true, 0, 200, provider.Pass, "startup probe: HTTP GET /healthz/startup"},
		{"warm instances cost", true, 2, 200, provider.Pass, "about 19.72 USD a month"},
		{"no probe, route", false, 0, 200, provider.Pass, "startup probe: none"},
		{"probe, old image", true, 0, 404, provider.Fail, "does not start"},
		{"no probe, old image", false, 0, 404, provider.Warn, "controller_startup_probe = true (the default)"},
		{"warm-up not done", true, 0, 503, provider.Warn, "warm-up of this instance is not done"},
		{"other answer", true, 0, 500, provider.Warn, "HTTP 500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := startupServer(t, tc.code)
			f := healthy(srv.URL)
			withStartup(f, tc.probe, tc.min)
			r := runCheck(t, checker(t, f, srv, nil), "gcp.controller-startup")
			want(t, r, tc.want, tc.sub)
			if tc.code == 404 && !strings.Contains(r.Fix, "controller_startup_probe = false") {
				t.Errorf("fix %q: want the controller_startup_probe = false fix", r.Fix)
			}
		})
	}
}

func TestControllerStartupNoService(t *testing.T) {
	srv := startupServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", runAPI+"projects/p1/locations/us-central1/services/jobvm-controller", &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.controller-startup"), provider.Skip, "unknown")
}
