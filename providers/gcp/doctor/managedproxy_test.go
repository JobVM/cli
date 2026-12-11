// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

const (
	bsURL  = computeAPI + "projects/p1/regions/us-central1/backendServices/jobvm-proxy"
	vmA    = "https://www.googleapis.com/compute/v1/projects/p1/zones/us-central1-a/instances/jobvm-proxy-0-abcd"
	vmB    = "https://www.googleapis.com/compute/v1/projects/p1/zones/us-central1-b/instances/jobvm-proxy-1-efgh"
	groupA = "https://www.googleapis.com/compute/v1/projects/p1/zones/us-central1-a/instanceGroups/jobvm-proxy-0"
)

// managedProxyFake returns a healthy install with egress = managed_proxy.
// The fake answers one getHealth for both groups, so each test sees both
// VMs twice (4 rows); the checks count rows.
func managedProxyFake(t *testing.T) (*fakeAPI, func() *Checker) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", computeAPI+"projects/p1/regions/us-central1/forwardingRules/jobvm-proxy", map[string]any{
		"IPAddress": "10.64.0.3", "ports": []string{"3128"}})
	f.set("GET", computeAPI+"projects/p1/global/firewalls", map[string]any{"items": []any{map[string]any{
		"name": "jobvm-proxy-clients", "network": net, "direction": "INGRESS", "sourceRanges": []string{"10.64.0.0/16"},
		"targetTags": []string{"jobvm-proxy"}, "allowed": []any{map[string]any{"IPProtocol": "tcp", "ports": []string{"3128"}}}}}})
	f.set("GET", bsURL, map[string]any{"backends": []any{map[string]any{"group": groupA}}})
	f.set("POST", bsURL+"/getHealth", map[string]any{"healthStatus": []any{
		map[string]any{"instance": vmA, "ipAddress": "10.64.0.4", "healthState": "HEALTHY"},
		map[string]any{"instance": vmB, "ipAddress": "10.64.0.5", "healthState": "HEALTHY"}}})
	for i, vm := range []string{vmA, vmB} {
		base := computeAPI + strings.TrimPrefix(vm, "https://www.googleapis.com/compute/v1/")
		f.set("GET", base, map[string]any{"networkInterfaces": []any{map[string]any{
			"accessConfigs": []any{map[string]any{"natIP": []string{"34.1.1.1", "34.2.2.2"}[i]}}}}})
		f.set("GET", base+"/getGuestAttributes", map[string]any{"queryValue": map[string]any{"items": []any{
			map[string]any{"namespace": "jobvm", "key": "egress", "value": "ok 200 " + ts(2*time.Minute)}}}})
	}
	return f, func() *Checker {
		c := checker(t, f, srv, nil)
		c.F.Env["JOBVM_EGRESS"] = "managed_proxy"
		c.F.Env["JOBVM_HTTP_PROXY"] = "http://10.64.0.3:3128"
		return c
	}
}

func TestEgressManagedProxy(t *testing.T) {
	f, c := managedProxyFake(t)
	want(t, runCheck(t, c(), "gcp.egress"), provider.Pass, "rule jobvm-proxy-clients")
	want(t, runCheck(t, c(), "gcp.egress-proxy"), provider.Pass, "egress IP 34.2.2.2, self test ok 200")

	// The controller uses another address than the forwarding rule.
	cc := c()
	cc.F.Env["JOBVM_HTTP_PROXY"] = "http://10.64.0.9:3128"
	want(t, runCheck(t, cc, "gcp.egress"), provider.Fail, "the controller uses 10.64.0.9")

	// No firewall rule for the proxy port.
	f.set("GET", computeAPI+"projects/p1/global/firewalls", map[string]any{})
	want(t, runCheck(t, c(), "gcp.egress"), provider.Fail, "no firewall rule")

	// Without Private Google Access, the cache cannot skip the proxy.
	f.set("GET", computeAPI+sub, map[string]any{"name": "jobvm-runners", "network": net, "privateIpGoogleAccess": false})
	want(t, runCheck(t, c(), "gcp.subnet"), provider.Fail, "managed_proxy egress")
}

func TestEgressProxyHealth(t *testing.T) {
	f, c := managedProxyFake(t)
	// One proxy is down: egress works, but without a spare.
	f.set("POST", bsURL+"/getHealth", map[string]any{"healthStatus": []any{
		map[string]any{"instance": vmA, "healthState": "HEALTHY"},
		map[string]any{"instance": vmB, "healthState": "UNHEALTHY"}}})
	want(t, runCheck(t, c(), "gcp.egress-proxy"), provider.Warn, "1 of 2 proxy VMs healthy")
	// Both are down.
	f.set("POST", bsURL+"/getHealth", map[string]any{"healthStatus": []any{
		map[string]any{"instance": vmA, "healthState": "UNHEALTHY"}}})
	want(t, runCheck(t, c(), "gcp.egress-proxy"), provider.Fail, "no healthy proxy VM")
	// An old self test result.
	f.set("POST", bsURL+"/getHealth", map[string]any{"healthStatus": []any{
		map[string]any{"instance": vmA, "healthState": "HEALTHY"},
		map[string]any{"instance": vmB, "healthState": "HEALTHY"}}})
	base := computeAPI + strings.TrimPrefix(vmB, "https://www.googleapis.com/compute/v1/")
	f.set("GET", base+"/getGuestAttributes", map[string]any{"queryValue": map[string]any{"items": []any{
		map[string]any{"namespace": "jobvm", "key": "egress", "value": "ok 200 " + ts(time.Hour)}}}})
	want(t, runCheck(t, c(), "gcp.egress-proxy"), provider.Warn, "stale (ok 200")
	f.set("GET", base+"/getGuestAttributes", map[string]any{"queryValue": map[string]any{"items": []any{
		map[string]any{"namespace": "jobvm", "key": "egress", "value": "fail 000 " + ts(time.Minute)}}}})
	want(t, runCheck(t, c(), "gcp.egress-proxy"), provider.Warn, "self test fail 000")
	// No backend service.
	f.set("GET", bsURL, &HTTPError{Code: 404})
	want(t, runCheck(t, c(), "gcp.egress-proxy"), provider.Fail, "backend service jobvm-proxy not found")
}

func TestEgressModeDefault(t *testing.T) {
	_, c := managedProxyFake(t)
	cc := c()
	// The check exists only for managed_proxy.
	cc.F.Env["JOBVM_EGRESS"] = "external_ip"
	for _, ch := range cc.Checks() {
		if ch.ID == "gcp.egress-proxy" {
			t.Errorf("gcp.egress-proxy with egress external_ip")
		}
	}
	want(t, runCheck(t, cc, "gcp.egress"), provider.Pass, "external IP")
	// JOBVM_EGRESS=existing and no NAT: not verified, not a failure.
	f, c2 := managedProxyFake(t)
	f.set("GET", computeAPI+"projects/p1/regions/us-central1/routers", map[string]any{})
	cc = c2()
	cc.F.Env["JOBVM_EGRESS"] = "existing"
	want(t, runCheck(t, cc, "gcp.egress"), provider.Warn, "not verified")
}

func TestPreflightEgressDefault(t *testing.T) {
	f := preflightFake()
	f.set("POST", crmAPI+"projects/p1:getEffectiveOrgPolicy", map[string]any{
		"listPolicy": map[string]any{"allowedValues": []string{"in:europe-locations"}}})
	// The default egress is external_ip: a restriction of external IPs fails.
	r := preflightRun(t, f, nil, "pre.gcp.orgpolicy")
	if d := strings.Join(r.Details, "\n"); !strings.Contains(d, "vmExternalIpAccess: FAIL external IPs are restricted") {
		t.Errorf("default egress: %s", d)
	}
	r = preflightRun(t, f, map[string]string{"egress": "nat"}, "pre.gcp.orgpolicy")
	if d := strings.Join(r.Details, "\n"); !strings.Contains(d, "fine with egress nat") {
		t.Errorf("egress nat: %s", d)
	}
	r = preflightRun(t, f, map[string]string{"egress": "managed_proxy"}, "pre.gcp.orgpolicy")
	if d := strings.Join(r.Details, "\n"); !strings.Contains(d, "must allow the 2 proxy VMs") {
		t.Errorf("egress managed_proxy: %s", d)
	}
}
