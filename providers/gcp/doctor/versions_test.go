// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// versionServer answers /status and /version. An empty v answers 404 on
// /version (a controller before 0.1.0).
func versionServer(t *testing.T, v string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/version" && v != "":
			fmt.Fprintf(w, `{"version":%q}`+"\n", v)
		case r.URL.Path == "/status":
			fmt.Fprintln(w, "ok")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestVersionsMatch(t *testing.T) {
	srv := versionServer(t, "0.1.0")
	want(t, runCheck(t, checker(t, healthy(srv.URL), srv, nil), "gcp.versions"), provider.Pass, "all parts are 0.1.0")
}

func TestVersionsOldCacheBundle(t *testing.T) {
	srv := versionServer(t, "0.2.0")
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_VERSION", "value": "0.2.0"})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.versions")
	want(t, r, provider.Warn, "cache bundle 0.1.0")
	if r.Fix == "" {
		t.Error("no fix text")
	}
}

func TestVersionsOldController(t *testing.T) {
	// The controller has no /version: a controller before 0.1.0.
	srv := versionServer(t, "")
	r := runCheck(t, checker(t, healthy(srv.URL), srv, nil), "gcp.versions")
	want(t, r, provider.Warn, "does not report its version")
	want(t, r, provider.Warn, "before 0.1.0")
}

func TestVersionsNoRelease(t *testing.T) {
	srv := versionServer(t, "dev")
	// A module before 0.1.0: no JOBVM_VERSION. A later env item wins, so
	// an empty value works as "not set".
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_VERSION", "value": ""})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.versions"), provider.Warn, "no release version")
}

func TestVersionsCollectorBundle(t *testing.T) {
	srv := versionServer(t, "0.1.0")
	f := healthy(srv.URL,
		map[string]any{"name": "JOBVM_VM_COLLECTOR", "value": "jobvm"},
		map[string]any{"name": "JOBVM_VM_OTELCOL_BUNDLE", "value": "gs://ab/jobvm-otelcol/0.165.1-jobvm.2/jobvm-otelcol-{arch}.tar.gz"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.versions"), provider.Warn, "collector bundle 0.165.1-jobvm.2")

	f = healthy(srv.URL,
		map[string]any{"name": "JOBVM_VM_COLLECTOR", "value": "jobvm"},
		map[string]any{"name": "JOBVM_VM_OTELCOL_BUNDLE", "value": "gs://ab/jobvm-otelcol/0.1.0/jobvm-otelcol-{arch}.tar.gz"})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.versions")
	want(t, r, provider.Warn, "collector bundle x64: missing")
	if !strings.HasPrefix(r.Fix, "otelcol/build.sh out gs://ab/jobvm-otelcol/0.1.0") {
		t.Errorf("fix without release_base_url: %q", r.Fix)
	}
	f = healthy(srv.URL,
		map[string]any{"name": "JOBVM_VM_COLLECTOR", "value": "jobvm"},
		map[string]any{"name": "JOBVM_VM_OTELCOL_BUNDLE", "value": "gs://ab/jobvm-otelcol/0.1.0/jobvm-otelcol-{arch}.tar.gz"},
		map[string]any{"name": "JOBVM_RELEASE_BASE_URL", "value": "https://rel.example/r"})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.versions")
	want(t, r, provider.Warn, "collector bundle x64: missing")
	copyAt := strings.Index(r.Fix, "copies the bundles of its version from https://rel.example/r")
	upAt := strings.Index(r.Fix, "otelcol/build.sh out gs://ab/jobvm-otelcol/0.1.0")
	if copyAt < 0 || upAt < copyAt || !strings.Contains(r.Fix, "first job") {
		t.Errorf("fix with release_base_url: %q", r.Fix)
	}
	for _, a := range []string{"x64", "arm64"} {
		f.set("GET", storageAPI+"b/ab/o/jobvm-otelcol%2F0.1.0%2Fjobvm-otelcol-"+a+".tar.gz", map[string]any{"size": "100", "updated": ts(time.Hour)})
	}
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.versions"), provider.Pass, "collector bundle: 0.1.0")
}

func TestBundleFolder(t *testing.T) {
	if v := bundleFolder("gs://b/jobvm-cache/0.1.0/jobvm-cache-{arch}.tar.gz", "jobvm-cache"); v != "0.1.0" {
		t.Errorf("got %q", v)
	}
	if v := bundleFolder("", "jobvm-cache"); v != "" {
		t.Errorf("got %q", v)
	}
}

// F-03: a controller with no manifest pin does not copy the bundles. The
// fix of a missing bundle is then the upload, with no "wait" text. The
// fix names no internal page (a user sees only the public docs).
func TestBundleFixNoManifestPin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			fmt.Fprintln(w, `{"version":"0.1.0","manifest_pin":false}`)
		case "/status":
			fmt.Fprintln(w, "ok")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f := healthy(srv.URL,
		map[string]any{"name": "JOBVM_VM_COLLECTOR", "value": "jobvm"},
		map[string]any{"name": "JOBVM_VM_OTELCOL_BUNDLE", "value": "gs://ab/jobvm-otelcol/0.1.0/jobvm-otelcol-{arch}.tar.gz"},
		map[string]any{"name": "JOBVM_RELEASE_BASE_URL", "value": "https://rel.example/r"})
	f.set("GET", storageAPI+"b/ab/o/jobvm-cache%2F0.1.0%2Fjobvm-cache-arm64.tar.gz", &HTTPError{Code: 404})
	for _, id := range []string{"gcp.versions", "gcp.cache"} {
		r := runCheck(t, checker(t, f, srv, nil), id)
		if r.Status != provider.Warn {
			t.Fatalf("%s: status %v, want WARN", id, r.Status)
		}
		if !strings.Contains(r.Fix, "no manifest pin") || strings.Contains(r.Fix, "Wait some minutes") || !strings.Contains(r.Fix, " out gs://ab/") || strings.Contains(r.Fix, "docs/distribution.md") {
			t.Errorf("%s: fix %q", id, r.Fix)
		}
	}
	r := runCheck(t, checker(t, f, srv, nil), "gcp.versions")
	if !strings.Contains(strings.Join(r.Details, "\n"), "no manifest pin") {
		t.Errorf("gcp.versions details %q", r.Details)
	}
}
