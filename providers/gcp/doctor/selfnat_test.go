// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

const (
	routesURL = computeAPI + "projects/p1/global/routes"
	natBS     = computeAPI + "projects/p1/regions/us-central1/backendServices/jobvm-nat-us-central1"
	natFR     = "https://www.googleapis.com/compute/v1/projects/p1/regions/us-central1/forwardingRules/jobvm-nat-us-central1"
	natTag    = "jobvm-egress-us-central1"
)

func natVMItem(name, zone, ip, model string) map[string]any {
	return map[string]any{"name": name, "zone": "https://www.googleapis.com/compute/v1/projects/p1/zones/" + zone,
		"status": "RUNNING", "labels": map[string]string{"jobvm": "nat"},
		"scheduling":        map[string]any{"provisioningModel": model},
		"networkInterfaces": []any{map[string]any{"networkIP": "10.64.0.2", "accessConfigs": []any{map[string]any{"natIP": ip}}}}}
}

// selfNATFake returns a healthy install with egress = self_nat and a load
// balancer next hop in us-central1.
func selfNATFake(t *testing.T) (*fakeAPI, func() *Checker) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", routesURL, map[string]any{"items": []any{
		map[string]any{"name": "jobvm-nat-us-central1-default", "network": net, "destRange": "0.0.0.0/0", "priority": 900,
			"tags": []string{natTag}, "nextHopIlb": natFR},
		map[string]any{"name": "jobvm-nat-us-central1-private-googleapis", "network": net, "destRange": "199.36.153.8/30", "priority": 800,
			"tags": []string{natTag}, "nextHopGateway": "https://www.googleapis.com/compute/v1/projects/p1/global/gateways/default-internet-gateway"},
	}})
	f.set("GET", computeAPI+"projects/p1/regions/us-central1/forwardingRules/jobvm-nat-us-central1", map[string]any{"name": "jobvm-nat-us-central1"})
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{natVMItem("jobvm-nat-us-central1-0-abcd", "us-central1-a", "34.1.1.1", "STANDARD")}},
		"zones/us-central1-b": map[string]any{"instances": []any{natVMItem("jobvm-nat-us-central1-1-efgh", "us-central1-b", "34.2.2.2", "STANDARD")}},
	}})
	f.set("GET", natBS, map[string]any{"backends": []any{map[string]any{"group": "g0"}}})
	f.set("POST", natBS+"/getHealth", map[string]any{"healthStatus": []any{
		map[string]any{"instance": "zones/us-central1-a/instances/jobvm-nat-us-central1-0-abcd", "healthState": "HEALTHY"},
		map[string]any{"instance": "zones/us-central1-b/instances/jobvm-nat-us-central1-1-efgh", "healthState": "HEALTHY"}}})
	for _, vm := range []string{"us-central1-a/instances/jobvm-nat-us-central1-0-abcd", "us-central1-b/instances/jobvm-nat-us-central1-1-efgh"} {
		f.set("GET", computeAPI+"projects/p1/zones/"+vm+"/getGuestAttributes", map[string]any{"queryValue": map[string]any{"items": []any{
			map[string]any{"namespace": "jobvm", "key": "nat", "value": "ok ok conntrack=12/262144 " + ts(time.Minute)}}}})
	}
	return f, func() *Checker {
		c := checker(t, f, srv, nil)
		c.F.Env["JOBVM_EGRESS"] = "self_nat"
		c.F.Env["JOBVM_REGION_TAGS"] = `{"us-central1":["` + natTag + `"]}`
		return c
	}
}

func TestEgressSelfNAT(t *testing.T) {
	f, c := selfNATFake(t)
	want(t, runCheck(t, c(), "gcp.egress"), provider.Pass, "default routes active in us-central1")
	want(t, runCheck(t, c(), "gcp.egress-nat"), provider.Pass, "NAT VMs healthy in us-central1")

	// The forwarding rule of the next hop is gone.
	f.set("GET", computeAPI+"projects/p1/regions/us-central1/forwardingRules/jobvm-nat-us-central1", &HTTPError{Code: 404, Msg: "gone"})
	want(t, runCheck(t, c(), "gcp.egress"), provider.Fail, "no active default route")

	// ECMP: one route has a stopped next hop VM.
	f.set("GET", routesURL, map[string]any{"items": []any{
		map[string]any{"name": "jobvm-nat-us-central1-default-0", "network": net, "destRange": "0.0.0.0/0", "priority": 900,
			"tags": []string{natTag}, "nextHopIp": "10.64.0.2"},
		map[string]any{"name": "jobvm-nat-us-central1-default-1", "network": net, "destRange": "0.0.0.0/0", "priority": 900,
			"tags": []string{natTag}, "nextHopIp": "10.64.0.3", "warnings": []any{map[string]any{"code": "NEXT_HOP_INSTANCE_NOT_ON_NETWORK"}}},
	}})
	want(t, runCheck(t, c(), "gcp.egress"), provider.Warn, "1 of 2 default routes inactive")
	r := runCheck(t, c(), "gcp.egress")
	want(t, r, provider.Warn, "no route to private.googleapis.com")

	// No route for the region tag: no egress.
	f.set("GET", routesURL, map[string]any{})
	want(t, runCheck(t, c(), "gcp.egress"), provider.Fail, "the runner VMs have no egress")
}

func TestEgressNATHealth(t *testing.T) {
	f, c := selfNATFake(t)
	// A spot NAT VM.
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{
			natVMItem("jobvm-nat-us-central1-0-abcd", "us-central1-a", "34.1.1.1", "SPOT"),
			natVMItem("jobvm-nat-us-central1-1-efgh", "us-central1-a", "34.2.2.2", "STANDARD")}},
	}})
	f.set("GET", computeAPI+"projects/p1/zones/us-central1-a/instances/jobvm-nat-us-central1-1-efgh/getGuestAttributes", map[string]any{"queryValue": map[string]any{"items": []any{
		map[string]any{"namespace": "jobvm", "key": "nat", "value": "ok ok conntrack=1/262144 " + ts(time.Minute)}}}})
	r := runCheck(t, c(), "gcp.egress-nat")
	want(t, r, provider.Warn, "is spot")
	want(t, r, provider.Warn, "all NAT VMs are in one zone")

	// One NAT VM is unhealthy in the load balancer.
	f2, c2 := selfNATFake(t)
	f2.set("POST", natBS+"/getHealth", map[string]any{"healthStatus": []any{
		map[string]any{"instance": "zones/us-central1-a/instances/jobvm-nat-us-central1-0-abcd", "healthState": "HEALTHY"},
		map[string]any{"instance": "zones/us-central1-b/instances/jobvm-nat-us-central1-1-efgh", "healthState": "UNHEALTHY"}}})
	want(t, runCheck(t, c2(), "gcp.egress-nat"), provider.Warn, "1 of 2 NAT VMs healthy")
	// No load balancer (ecmp) and an old self test on both VMs.
	f2.set("GET", natBS, &HTTPError{Code: 404, Msg: "none"})
	for _, vm := range []string{"us-central1-a/instances/jobvm-nat-us-central1-0-abcd", "us-central1-b/instances/jobvm-nat-us-central1-1-efgh"} {
		f2.set("GET", computeAPI+"projects/p1/zones/"+vm+"/getGuestAttributes", map[string]any{"queryValue": map[string]any{"items": []any{
			map[string]any{"namespace": "jobvm", "key": "nat", "value": "ok ok conntrack=1/262144 " + ts(time.Hour)}}}})
	}
	want(t, runCheck(t, c2(), "gcp.egress-nat"), provider.Fail, "no healthy NAT VM")
	// No NAT VM at all.
	f2.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{}})
	want(t, runCheck(t, c2(), "gcp.egress-nat"), provider.Fail, "no NAT VM")

	// A silent zone of one region does not hide the fault of another region.
	cs := c2()
	cs.F.Env["JOBVM_REGION_TAGS"] = `{"us-central1":["` + natTag + `"],"europe-west1":["x"]}`
	f2.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"unreachables": []any{"zones/europe-west1-b"}})
	r = cs.egressNAT(context.Background())
	want(t, r, provider.Fail, "us-central1: no NAT VM")
	want(t, r, provider.Fail, "WARN europe-west1: the list of the VMs is not complete: no answer from europe-west1-b")
	f2.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"unreachables": []any{"zones/us-central1-b"}})
	r = c2().egressNAT(context.Background())
	want(t, r, provider.Warn, "no answer from us-central1-b")
	if !strings.Contains(r.Fix, "again when the zones answer") {
		t.Errorf("fix %q", r.Fix)
	}

	// Other egress modes skip the check.
	cc := c()
	cc.F.Env["JOBVM_EGRESS"] = "nat"
	want(t, cc.egressNAT(context.Background()), provider.Skip, "not self_nat")
}

// egress = external_ip with private_egress = self_nat: gcp.egress checks
// the NAT routes for private=true jobs, and gcp.egress-nat runs.
func TestEgressPrivateSelfNAT(t *testing.T) {
	f, c := selfNATFake(t)
	private := func() *Checker {
		cc := c()
		cc.F.Env["JOBVM_EGRESS"] = "external_ip"
		cc.F.Env["JOBVM_EXTERNAL_IP"] = "true"
		cc.F.Env["JOBVM_PRIVATE_EGRESS"] = "self_nat"
		delete(cc.F.Env, "JOBVM_REGION_TAGS")
		cc.F.Env["JOBVM_PRIVATE_REGION_TAGS"] = `{"us-central1":["` + natTag + `"]}`
		return cc
	}
	want(t, runCheck(t, private(), "gcp.egress"), provider.Pass, "external IP per VM; private=true jobs: self-managed NAT: default routes active in us-central1")
	want(t, runCheck(t, private(), "gcp.egress-nat"), provider.Pass, "NAT VMs healthy in us-central1")
	f.set("GET", routesURL, map[string]any{})
	want(t, runCheck(t, private(), "gcp.egress"), provider.Fail, "the runner VMs have no egress")

	// Without private_egress: external IPs only; the details tell that
	// private=true jobs fail fast. gcp.egress-nat is not in the list.
	cc := private()
	delete(cc.F.Env, "JOBVM_PRIVATE_EGRESS")
	r := runCheck(t, cc, "gcp.egress")
	want(t, r, provider.Pass, "external IP per VM (no NAT)")
	if !strings.Contains(strings.Join(r.Details, "\n"), "private=true fails fast") {
		t.Errorf("details %v", r.Details)
	}
	for _, ch := range cc.Checks() {
		if ch.ID == "gcp.egress-nat" {
			t.Error("gcp.egress-nat without NAT VMs")
		}
	}
}
