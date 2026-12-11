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

// agentServer is a controller that answers GET /version with the
// agent_delivery ad (no key when ad is "").
func agentServer(t *testing.T, ad string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			http.NotFound(w, r)
			return
		}
		if ad == "" {
			fmt.Fprintln(w, `{"version":"0.1.0"}`)
			return
		}
		fmt.Fprintln(w, `{"version":"0.1.0","agent_delivery":`+ad+`}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// gcp.features shows agent_delivery with the mode and the sizes of GET
// /version. "direct" with startup.sh over 256 KiB is a WARN: the
// controller then uses gzip.
func TestFeaturesAgentDelivery(t *testing.T) {
	for _, c := range []struct {
		name, env, answer string
		status            provider.Status
		detail            string
	}{
		{"gzip default", "", `{"requested":"gzip","mode":"gzip","agent_bytes":247627,"startup_script_bytes":2822,"agent_gz_bytes":107724}`, provider.Pass,
			"agent_delivery = gzip: startup-script has the loader, jobvm-agent-gz has startup.sh as base64 of gzip (startup.sh 247627 bytes, startup-script 2822 bytes, jobvm-agent-gz 107724 bytes)"},
		{"gzip old controller", "gzip", "", provider.Pass,
			"agent_delivery = gzip: startup-script has the loader, jobvm-agent-gz has startup.sh as base64 of gzip"},
		{"direct fits", "direct", `{"requested":"direct","mode":"direct","agent_bytes":247627,"startup_script_bytes":247627}`, provider.Pass,
			"agent_delivery = direct: startup-script has startup.sh (startup.sh 247627 bytes, startup-script 247627 bytes)"},
		{"direct too large", "direct", `{"requested":"direct","mode":"gzip","forced":true,"agent_bytes":270000,"startup_script_bytes":2822,"agent_gz_bytes":110000}`, provider.Warn,
			"agent_delivery = direct: startup.sh is 270000 bytes, more than the GCE limit of 262144 bytes for one metadata value: the controller uses gzip"},
		{"not valid", "zstd", "", provider.Pass, `agent_delivery = "zstd": not valid (want gzip or direct): the controller uses gzip`},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := agentServer(t, c.answer)
			var f *fakeAPI
			if c.env == "" {
				f = healthy(srv.URL)
			} else {
				f = healthy(srv.URL, envItem("JOBVM_AGENT_DELIVERY", c.env))
			}
			r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
			want(t, r, c.status, c.detail)
			if c.status == provider.Warn && (!strings.Contains(r.Reason, "agent_delivery = direct") || !strings.Contains(r.Fix, `agent_delivery = "gzip"`)) {
				t.Errorf("reason %q fix %q", r.Reason, r.Fix)
			}
		})
	}
}
