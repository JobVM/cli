// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jobvm/cli/provider"
)

// bundleCheckServer answers /version with a bundle_hash_check value (raw
// JSON; empty: no key).
func bundleCheckServer(t *testing.T, bc string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			if bc == "" {
				fmt.Fprintln(w, `{"version":"0.1.0","manifest_pin":true}`)
				return
			}
			fmt.Fprintf(w, `{"version":"0.1.0","manifest_pin":true,"bundle_hash_check":%s}`+"\n", bc)
		case "/status":
			fmt.Fprintln(w, "ok")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBundleHash(t *testing.T) {
	cases := []struct {
		name, bc string
		status   provider.Status
		sub      string
	}{
		{"enforce all", `{"mode":"enforce","state":"loaded","hashed":{"jobvm-cache-bundle":true}}`,
			provider.Pass, "bundle_hash_check = enforce: the VMs check the SHA-256 of each bundle"},
		{"enforce missing", `{"mode":"enforce","state":"loaded","hashed":{"jobvm-cache-bundle":false},"why":{"jobvm-cache-bundle":"version folder 0.0.9, the controller release is 0.1.0"}}`,
			provider.Fail, "no release hash for jobvm-cache-bundle: the VMs refuse it"},
		{"enforce read error", `{"mode":"enforce","state":"error","error":"release: SHA-256 mismatch"}`,
			provider.Fail, "no release hash for each bundle"},
		{"warn dev build", `{"mode":"warn","state":"none","hashed":{"jobvm-cache-bundle":false},"why":{"":"this controller has no manifest pin"}}`,
			provider.Warn, "bundle_hash_check = warn: the VMs use jobvm-cache-bundle with no SHA-256 check"},
		{"warn all hashed", `{"mode":"warn","state":"loaded","hashed":{"jobvm-cache-bundle":true}}`,
			provider.Pass, "bundle_hash_check = warn"},
		{"off", `{"mode":"off","state":"off"}`, provider.Warn, "bundle_hash_check = off"},
		{"pending", `{"mode":"enforce","state":"pending"}`, provider.Warn, "has not read the release manifest yet"},
		{"old controller", "", provider.Warn, "does not report the bundle hash check"},
	}
	for _, c := range cases {
		srv := bundleCheckServer(t, c.bc)
		r := runCheck(t, checker(t, healthy(srv.URL), srv, nil), "gcp.bundle-hash")
		t.Run(c.name, func(t *testing.T) { want(t, r, c.status, c.sub) })
		if c.status != provider.Pass && r.Fix == "" {
			t.Errorf("%s: no fix", c.name)
		}
	}
	// No bundle path: nothing to check.
	srv := bundleCheckServer(t, `{"mode":"enforce","state":"none"}`)
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_CACHE_BUNDLE", "value": ""})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.bundle-hash"), provider.Pass, "the VMs download no bundle")
}
