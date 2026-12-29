// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/provider"
)

// fakeGHES serves GET /api/v3/meta with installed_version and the App
// endpoints that the links need. It counts the calls outside /api/v3.
func fakeGHES(t *testing.T, version string) (*httptest.Server, *int) {
	outside := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v3/") {
			outside++
		}
		if r.URL.Path == "/api/v3/meta" {
			json.NewEncoder(w).Encode(map[string]any{"verifiable_password_authentication": true, "installed_version": version})
			return
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	return srv, &outside
}

func TestHostCheckGHES(t *testing.T) {
	for _, c := range []struct {
		version, runner string
		status          provider.Status
		sub             string
	}{
		{"3.9.12", "", provider.Fail, "JobVM needs 3.10 or later"},
		{"3.10.0", "", provider.Pass, "no known minimum runner version"},
		{"3.22.1", "2.338.2", provider.Pass, "needs actions/runner 2.334.0 or later"},
		{"3.22.1", "2.330.0", provider.Warn, "the setting runner_version 2.330.0 is older than 2.334.0"},
		{"enterprise", "", provider.Warn, "is not a version"},
	} {
		srv, outside := fakeGHES(t, c.version)
		h := github.MustHost(srv.URL)
		g := &GitHubChecks{GH: NewGH(h, ""), Install: &provider.Install{RunnerVersion: c.runner}}
		if g.GH.BaseURL != srv.URL+"/api/v3" || g.web() != srv.URL {
			t.Fatalf("GH %+v web %s", g.GH, g.web())
		}
		r := g.hostCheck(t.Context())
		expect(t, r, c.status, c.sub)
		if *outside != 0 {
			t.Errorf("%s: %d calls outside /api/v3", c.version, *outside)
		}
	}
}

func TestHostCheckCloud(t *testing.T) {
	g := &GitHubChecks{GH: NewGH(github.Host{}, "")}
	expect(t, g.hostCheck(t.Context()), provider.Pass, "github.com")
	g = &GitHubChecks{GH: NewGH(github.MustHost("octocorp.ghe.com"), "")}
	expect(t, g.hostCheck(t.Context()), provider.Pass, "GHE.com (data residency): octocorp.ghe.com")
	if g.GH.BaseURL != "https://api.octocorp.ghe.com" {
		t.Errorf("API %s", g.GH.BaseURL)
	}
	// Only GITHUB_API_URL is set: the web URL follows the API URL.
	gh := &GH{BaseURL: "https://ghe.example.com/api/v3"}
	if w := gh.WebURLOrDefault(); w != "https://ghe.example.com" {
		t.Errorf("web %s", w)
	}
	if w := (*GH)(nil).WebURLOrDefault(); w != "https://github.com" {
		t.Errorf("nil web %s", w)
	}
	if StageOf("gh.host") != GitHub {
		t.Error("gh.host is in the github stage")
	}
}

// TestLinksGHES: the App links of the checks point to the GHES host.
func TestLinksGHES(t *testing.T) {
	g := &GitHubChecks{GH: NewGH(github.MustHost("ghe.example.com"), "")}
	if l := appSettingsLink(g.web(), "jobvm-x", "acme", "Organization"); l != "https://ghe.example.com/organizations/acme/settings/apps/jobvm-x/permissions" {
		t.Errorf("link %s", l)
	}
}
