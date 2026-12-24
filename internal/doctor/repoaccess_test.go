// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// The App is on the owner, but not on one repository of --repo: GitHub
// sends no job of it, and each other check is silent about that.
func TestRepoAccess(t *testing.T) {
	inst := func(id int, login, typ, sel string) map[string]any {
		return map[string]any{"id": id, "account": map[string]any{"login": login, "type": typ}, "repository_selection": sel}
	}
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{
		"/repos/acme/a/installation":      map[string]any{"id": 7},
		"/repos/acme/paused/installation": map[string]any{"id": 7, "suspended_at": "2026-11-20T00:00:00Z"},
		"/app/installations?per_page=100": []any{inst(7, "Acme", "Organization", "selected"), inst(8, "all", "User", "all")},
	}}
	calls := map[string]int{}
	gc := ghSetup(t, g, provider.Credential{Kind: "app", AppID: 7, PrivateKey: testKey(t)}, []string{"acme/a"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls[r.URL.Path]++
		g.ServeHTTP(w, r)
	}))
	defer srv.Close()
	gc.GH = &GH{BaseURL: srv.URL, WebURL: "https://github.com", HTTP: srv.Client()}

	expect(t, check(t, gc, "gh.repo-access"), provider.Pass, "the App is installed on each --repo: acme/a")
	if len(calls) != 1 || calls["/repos/acme/a/installation"] != 1 {
		t.Errorf("calls %v: want one for each repository", calls)
	}
	clear(calls)
	gc.Repos = []string{"acme/a", "acme/b", "acme/c", "all/typo", "new/x", "acme/paused"}
	r := check(t, gc, "gh.repo-access")
	expect(t, r, provider.Fail, "the App is not installed on acme/b, acme/c, all/typo, new/x: GitHub sends no job of it to this install; the installation of acme/paused is suspended")
	for _, w := range []string{
		"add acme/b, acme/c at https://github.com/organizations/Acme/settings/installations/7",
		"check the name all/typo in --repo: the App has each repository of all",
		"install the App on new (gh.auth has the link)",
	} {
		if !strings.Contains(r.Fix, w) {
			t.Errorf("fix %q has no %q", r.Fix, w)
		}
	}
	if n := calls["/app/installations"]; n != 1 || len(calls) != 7 {
		t.Errorf("calls %v: want one for each repository and one list", calls)
	}
	gc.Repos = nil
	expect(t, check(t, gc, "gh.repo-access"), provider.Skip, "needs --repo")
	// A token install has no App.
	tc := ghSetup(t, g, provider.Credential{Kind: "token", Token: "x"}, []string{"acme/a"})
	expect(t, check(t, tc, "gh.repo-access"), provider.Skip, "a token")
	// Another answer than 404 is no proof.
	delete(g.routes, "/repos/acme/a/installation")
	gc.Repos = []string{"acme/a"}
	gc.GH.BaseURL = "http://127.0.0.1:1"
	expect(t, check(t, gc, "gh.repo-access"), provider.Warn, "cannot ask GitHub about acme/a")
}

// Only a 404 tells that the App is not there. Each other status is a WARN
// with its own fix.
func TestRepoAccessErrors(t *testing.T) {
	for _, tc := range []struct {
		status    int
		body, fix string
	}{
		{401, `{"message":"Bad credentials"}`, "check the App ID and the private key"},
		{403, `{"message":"Resource not accessible"}`, "check that the App is not suspended"},
		{403, `{"message":"API rate limit exceeded"}`, "wait up to 1 hour"},
		{429, `{"message":"slow down"}`, "wait up to 1 hour"},
		{500, `{}`, "GitHub did not answer as expected"},
		{503, `{}`, "GitHub did not answer as expected"},
	} {
		gc := ghSetup(t, &fakeGitHub{}, provider.Credential{Kind: "app", AppID: 7, PrivateKey: testKey(t)}, []string{"acme/a", "acme/b"})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		gc.GH = &GH{BaseURL: srv.URL, HTTP: srv.Client()}
		r := check(t, gc, "gh.repo-access")
		srv.Close()
		if r.Status != provider.Warn || strings.Count(r.Fix, tc.fix) != 1 || (tc.status != 401 && strings.Contains(r.Fix, "private key")) {
			t.Errorf("%d %s: %s %q, fix %q", tc.status, tc.body, r.Status, r.Reason, r.Fix)
		}
	}
}

func TestRepoAccessStage(t *testing.T) {
	if s := StageOf("gh.repo-access"); s != GitHub {
		t.Errorf("stage %s", s)
	}
}
