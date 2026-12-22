// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package setup

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
)

// demoPages returns the setup pages in each state.
func demoPages(t *testing.T) map[string]*httptest.ResponseRecorder {
	t.Helper()
	const long = "acme-platform-engineering-group-emea-01"
	gh := ghConversion("acme", "Organization")
	t.Cleanup(gh.Close)
	h := &Handler{
		Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p",
		APIURL: gh.URL, WebURL: "https://github.example", Store: &memStore{},
		Log: quiet(), Owners: []string{"acme", long}, Page: PageOn,
		OwnerType: func(context.Context, string) (string, error) { return "Organization", nil },
	}
	c := newClient(t, h)
	pages := map[string]*httptest.ResponseRecorder{"unlock": c.get("/setup"), "unlock-error": c.login("wrong")}
	c.login("tok")
	pages["choice"] = c.get("/setup")
	pages["form"] = c.get("/setup?owner=" + long)
	pages["bad-owner"] = c.get("/setup?owner=%3Cscript%3E")
	state := url.QueryEscape(c.formState("/setup?owner=acme"))
	pages["installed"] = c.get("/setup/callback?code=abc123&state=" + state)
	pages["error"] = c.get("/setup/callback?code=abc123&state=wrong")
	pages["old-link"] = c.get("/setup?token=x")
	h.Owners = nil
	pages["ask-owner"] = c.get("/setup")
	h.Configured = func() bool { return true }
	// A slug comes from GitHub: the page escapes it.
	h.Store = &memAppsStore{apps: []AppConfig{{Name: "jobvm-1", AppID: 1234567, Slug: "jobvm-<script>alert(1)</script>", Owner: long}}}
	pages["configured"] = c.get("/setup")
	pages["add"] = c.get("/setup?add=1&owner=" + long)
	return pages
}

// TestServeDemo serves the setup pages in each state, to look at them in
// a browser. It runs only with JOBVM_SETUP_DEMO, a listen address.
func TestServeDemo(t *testing.T) {
	addr := os.Getenv("JOBVM_SETUP_DEMO")
	if addr == "" {
		t.Skip("JOBVM_SETUP_DEMO is not set")
	}
	mux := http.NewServeMux()
	var names []string
	for name, rec := range demoPages(t) {
		names = append(names, "/"+name)
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, _ *http.Request) {
			for _, k := range []string{"Content-Type", "Content-Security-Policy"} {
				w.Header().Set(k, rec.Header().Get(k))
			}
			w.Write(rec.Body.Bytes())
		})
	}
	slices.Sort(names)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		for _, n := range names {
			fmt.Fprintln(w, n)
		}
	})
	t.Fatal(http.ListenAndServe(addr, mux))
}

// TestPagesStructure checks each setup page: one main landmark, a header
// cell for each permission, a label for each field, and no name that is
// not escaped.
func TestPagesStructure(t *testing.T) {
	pages := demoPages(t)
	for name, rec := range pages {
		body := rec.Body.String()
		if strings.Count(body, "<main>") != 1 || strings.Count(body, "</main>") != 1 || strings.Count(body, "<h1>") != 1 {
			t.Errorf("%s: not one main element with one h1", name)
		}
		if strings.Contains(strings.ReplaceAll(body, "<script>"+unlockScript, ""), "<script") {
			t.Errorf("%s: a name is not escaped", name)
		}
		if strings.Contains(body, "<table") != strings.Contains(body, `<th scope="row">`) {
			t.Errorf("%s: the table has no row headers", name)
		}
	}
	for _, name := range []string{"configured", "add"} {
		if !strings.Contains(pages[name].Body.String(), "jobvm-&lt;script&gt;") {
			t.Errorf("%s: no App slug", name)
		}
	}
	if b := pages["unlock-error"].Body.String(); !strings.Contains(b, `id="error" role="alert"`) || !strings.Contains(b, `aria-describedby="error"`) {
		t.Errorf("the error does not belong to the field: %s", b)
	}
	if b := pages["unlock"].Body.String(); strings.Contains(b, "aria-invalid") {
		t.Errorf("the first view has an error: %s", b)
	}
}
