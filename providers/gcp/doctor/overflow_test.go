// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
)

const (
	westSub  = "projects/p1/regions/us-west1/subnetworks/jobvm-runners-us-west1"
	westTmpl = "projects/p1/regions/us-west1/instanceTemplates/jobvm-runner-x64-us-west1-1"
)

// overflowFake is a healthy NAT install with the overflow region us-west1.
func overflowFake(statusURL string, regionsJSON string) *fakeAPI {
	f := healthy(statusURL,
		map[string]any{"name": "JOBVM_OVERFLOW_REGIONS", "value": "us-west1"},
		map[string]any{"name": "JOBVM_REGIONS", "value": regionsJSON})
	f.set("GET", computeAPI+westSub, map[string]any{"selfLink": "https://www.googleapis.com/compute/v1/" + westSub,
		"name": "jobvm-runners-us-west1", "network": net, "ipCidrRange": "10.65.0.0/20", "privateIpGoogleAccess": true})
	f.set("GET", computeAPI+westTmpl, map[string]any{"name": "jobvm-runner-x64-us-west1-1"})
	f.set("GET", computeAPI+"projects/p1/regions/us-west1/routers", map[string]any{"items": []any{map[string]any{
		"name": "jobvm-us-west1", "network": net, "nats": []any{map[string]any{"name": "jobvm-us-west1",
			"sourceSubnetworkIpRangesToNat": "ALL_SUBNETWORKS_ALL_IP_RANGES", "tcpTimeWaitTimeoutSec": 30}}}}})
	f.set("GET", computeAPI+"projects/p1/regions/us-west1", map[string]any{"quotas": []any{
		map[string]any{"metric": "CPUS", "limit": 100, "usage": 0},
		map[string]any{"metric": "N2D_CPUS", "limit": 100, "usage": 0},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 4096, "usage": 0},
	}})
	return f
}

const westJSON = `{"us-west1":{"zones":["us-west1-a","us-west1-b"],"subnetwork":"` + westSub + `","template_x64":"` + westTmpl + `"}}`

func TestOverflowCheck(t *testing.T) {
	srv := statusServer(t, 200)
	// No overflow regions: no check.
	c := checker(t, healthy(srv.URL), srv, nil)
	for _, ch := range c.Checks() {
		if ch.ID == "gcp.overflow-regions" {
			t.Fatal("check present without overflow regions")
		}
	}
	f := overflowFake(srv.URL, westJSON)
	r := runCheck(t, checker(t, f, srv, nil), "gcp.overflow-regions")
	want(t, r, provider.Pass, "1 overflow region(s) ready: us-west1")
	want(t, r, provider.Pass, "x64 template jobvm-runner-x64-us-west1-1")

	// Missing subnet: FAIL.
	f = overflowFake(srv.URL, westJSON)
	delete(f.resp, "GET "+computeAPI+westSub)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.overflow-regions"), provider.Fail, "subnet "+westSub+" not found")

	// Missing template: FAIL.
	f = overflowFake(srv.URL, westJSON)
	delete(f.resp, "GET "+computeAPI+westTmpl)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.overflow-regions"), provider.Fail, "x64 template "+westTmpl+" not found")

	// No NAT in the overflow region (egress nat): FAIL.
	f = overflowFake(srv.URL, westJSON)
	f.set("GET", computeAPI+"projects/p1/regions/us-west1/routers", map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.overflow-regions"), provider.Fail, "no Cloud NAT covers jobvm-runners-us-west1")

	// The overflow gateway holds a closed port 120 s: WARN.
	f = overflowFake(srv.URL, westJSON)
	f.set("GET", computeAPI+"projects/p1/regions/us-west1/routers", map[string]any{"items": []any{map[string]any{
		"name": "jobvm-us-west1", "network": net, "nats": []any{map[string]any{"name": "jobvm-us-west1",
			"sourceSubnetworkIpRangesToNat": "ALL_SUBNETWORKS_ALL_IP_RANGES", "minPortsPerVm": 1024, "tcpTimeWaitTimeoutSec": 120}}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.overflow-regions"), provider.Warn, "us-west1: NAT jobvm-us-west1 TCP TIME_WAIT timeout is 120 s")

	// Not in JOBVM_REGIONS: FAIL.
	f = overflowFake(srv.URL, `{}`)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.overflow-regions"), provider.Fail, "us-west1: not in JOBVM_REGIONS")

	// A quota of the overflow region that does not fit the peak: WARN.
	f = overflowFake(srv.URL, westJSON)
	f.set("GET", computeAPI+"projects/p1/regions/us-west1", map[string]any{"quotas": []any{
		map[string]any{"metric": "N2D_CPUS", "limit": 16, "usage": 4},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 4096, "usage": 0},
	}})
	r = runCheck(t, checker(t, f, srv, map[string]string{"max-vms": "10", "vm-cpus": "2"}), "gcp.overflow-regions")
	want(t, r, provider.Warn, "N2D-CPUS us-west1: need 20 vCPU")
}

// The text output shows each read error: of a WARN with many lines, and of
// a PASS.
func TestReadErrorsInText(t *testing.T) {
	srv := statusServer(t, 200)
	denied := &HTTPError{Code: 403, Msg: "denied"}
	text := func(r provider.Result) string {
		var b strings.Builder
		core.WriteText(&b, "", []core.Report{{ID: "x", Result: r}}, false)
		return b.String()
	}
	f := overflowFake(srv.URL, westJSON)
	f.set("GET", computeAPI+westSub, denied)
	r := runCheck(t, checker(t, f, srv, nil), "gcp.overflow-regions")
	if len(r.ReadErrors) == 0 || !strings.Contains(r.ReadErrors[0], "WARN us-west1: subnet: ") || !strings.Contains(text(r), r.ReadErrors[0]) {
		t.Errorf("subnet: %q\n%s", r.ReadErrors, text(r))
	}

	f = healthy(srv.URL)
	f.set("GET", tasksAPI+queue+"/tasks", denied)
	r = runCheck(t, checker(t, f, srv, nil), "gcp.tasks")
	if r.Status != provider.Pass || !strings.Contains(text(r), "list tasks: ") {
		t.Errorf("tasks:\n%s", text(r))
	}

	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	setHeadroom(f, []quotaforecast.Line{{Region: reg, Metric: "INSTANCES", Limit: 100, Peak: 10, Forecast: 10, Headroom: 0.9}}, nil)
	f.set("GET", stateURL(quotawire.StateKey("production")), denied)
	r = runCheck(t, c, "gcp.quota-headroom")
	if r.Status != provider.Pass || !strings.Contains(text(r), "cannot read the quota view of the launcher") {
		t.Errorf("quota view:\n%s", text(r))
	}
}
