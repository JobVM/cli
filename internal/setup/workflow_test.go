// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package setup

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/firstjob"
)

// TestFirstWorkflow: the form goes only to the GitHub host of the install,
// and only with valid names.
func TestFirstWorkflow(t *testing.T) {
	h := &Handler{Token: "tok", WebURL: "https://github.example", Log: quiet()}
	mux := http.NewServeMux()
	h.Routes(mux)
	get := func(owner, repo, env string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/setup/workflow?"+url.Values{"owner": {owner}, "repo": {repo}, "env": {env}}.Encode(), nil))
		return rec
	}
	for _, repo := range []string{"web.app", " web.app ", "acme/web.app", "Acme/web.app"} {
		rec := get("acme", repo, "test")
		if want := firstjob.URL("https://github.example", "acme", "web.app", "test"); rec.Code != 303 || rec.Header().Get("Location") != want {
			t.Errorf("%q: %d %s", repo, rec.Code, rec.Header().Get("Location"))
		}
	}
	for _, x := range [][3]string{{"acme", "", ""}, {"acme", "...", ""}, {"acme", "other/web", ""}, {"acme", "a/b/c", ""}, {"a.b", "web", ""}, {"", "web", ""}, {"acme", "web", "x\n- run: y"}, {"acme", "//evil.example", ""}} {
		if rec := get(x[0], x[1], x[2]); rec.Code != 400 || rec.Header().Get("Location") != "" || !strings.Contains(rec.Body.String(), "not valid") {
			t.Errorf("%q: %d %s", x, rec.Code, rec.Header().Get("Location"))
		}
	}
}
