// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/jobvm/cli/provider"
)

// The managed egress proxy pair (egress = managed_proxy, terraform
// modules/egress-proxy). Resource names follow the module: NAME-proxy is
// the backend service and the forwarding rule, NAME-proxy is the network
// tag of the proxy VMs, and NAME-proxy-egress-N are the egress addresses.

// selfTestMaxAge is the age limit of the proxy self test result. The proxy
// VM writes it every 2 minutes.
const selfTestMaxAge = 10 * time.Minute

func (c *Checker) proxyName() string { return c.F.Name + "-proxy" }

// managedProxyEgress is gcp.egress for managed_proxy: the forwarding rule
// has the proxy address, and a firewall rule lets the runner subnet reach
// the proxy port.
func (c *Checker) managedProxyEgress(ctx context.Context, s *subnet) provider.Result {
	raw := c.F.Env["JOBVM_HTTP_PROXY"]
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Port() == "" {
		return fail("terraform apply (the module sets JOBVM_HTTP_PROXY)", "proxy URL %s is not valid", proxyForReport(raw))
	}
	var fr struct {
		IPAddress string   `json:"IPAddress"`
		Ports     []string `json:"ports"`
	}
	if err := c.API.Get(ctx, fmt.Sprintf("%sprojects/%s/regions/%s/forwardingRules/%s", computeAPI, c.F.Project, c.F.Region, c.proxyName()), &fr); err != nil {
		if IsNotFound(err) {
			return fail("terraform apply", "forwarding rule %s not found; the runners have no proxy", c.proxyName())
		}
		return c.apiErr("get forwarding rule", err)
	}
	if fr.IPAddress != u.Hostname() {
		return fail("terraform apply", "forwarding rule %s has %s, the controller uses %s", c.proxyName(), fr.IPAddress, u.Hostname())
	}
	fws, err := c.firewalls(ctx, s)
	if err != nil {
		return c.apiErr("list firewalls", err)
	}
	cidr, _ := netip.ParsePrefix(s.IPCidrRange)
	open := portOpenTo(fws, []string{c.proxyName()}, cidr, u.Port())
	if open == "" {
		return fail("terraform apply (rule "+c.proxyName()+"-clients)",
			"no firewall rule lets %s reach the proxy VMs on tcp:%s", s.IPCidrRange, u.Port())
	}
	r := pass("managed proxy pair at %s (load balancer %s), rule %s", u.Host, c.proxyName(), open)
	r.Details = []string{"health of the proxy VMs: see gcp.egress-proxy"}
	return r
}

// portOpenTo returns the name of an ingress rule that lets cidr reach
// tcp:port on VMs with one of tags, or "".
func portOpenTo(fws []firewall, tags []string, cidr netip.Prefix, port string) string {
	for _, f := range fws {
		if f.Direction != "INGRESS" || len(f.Allowed) == 0 || !f.appliesTo(tags, "") || !rangesCover(f.SourceRanges, cidr) {
			continue
		}
		for _, a := range f.Allowed {
			if a.Protocol == "all" || (a.Protocol == "tcp" && portIn(a.Ports, port)) {
				return f.Name
			}
		}
	}
	return ""
}

type proxyHealth struct {
	Instance    string
	IP          string
	HealthState string
}

// egressProxy is gcp.egress-proxy: the health of the two proxy VMs in the
// load balancer, their egress IPs, and the self test that each proxy VM
// runs through its own squid.
func (c *Checker) egressProxy(ctx context.Context) provider.Result {
	if c.egressMode() != "managed_proxy" {
		return skip("egress is %s, not managed_proxy", c.egressMode())
	}
	var bs struct {
		Backends []struct {
			Group string `json:"group"`
		} `json:"backends"`
	}
	bsURL := fmt.Sprintf("%sprojects/%s/regions/%s/backendServices/%s", computeAPI, c.F.Project, c.F.Region, c.proxyName())
	if err := c.API.Get(ctx, bsURL, &bs); err != nil {
		if IsNotFound(err) {
			return fail("terraform apply", "backend service %s not found", c.proxyName())
		}
		return c.apiErr("get backend service", err)
	}
	var all []proxyHealth
	for _, b := range bs.Backends {
		var h struct {
			HealthStatus []struct {
				Instance    string `json:"instance"`
				IPAddress   string `json:"ipAddress"`
				HealthState string `json:"healthState"`
			} `json:"healthStatus"`
		}
		if err := c.API.Post(ctx, bsURL+"/getHealth", map[string]string{"group": b.Group}, &h); err != nil {
			return c.apiErr("get backend health", err)
		}
		if len(h.HealthStatus) == 0 {
			all = append(all, proxyHealth{Instance: lastPart(b.Group) + " (no VM)", HealthState: "NO_VM"})
		}
		for _, x := range h.HealthStatus {
			all = append(all, proxyHealth{Instance: x.Instance, IP: x.IPAddress, HealthState: x.HealthState})
		}
	}
	healthy := 0
	stale, unread := 0, 0
	var details []string
	for _, p := range all {
		if p.HealthState == "HEALTHY" {
			healthy++
		}
		line := fmt.Sprintf("%s: %s", lastPart(p.Instance), p.HealthState)
		if zone, name, ok := zoneAndName(p.Instance); ok {
			ext, st := c.proxyVM(ctx, zone, name)
			line += fmt.Sprintf(", egress IP %s, self test %s", ext, st)
			if strings.HasPrefix(st, "unknown") {
				unread++
			} else if !strings.HasPrefix(st, "ok") {
				stale++
			}
		}
		details = append(details, line)
	}
	details = append(details, "the 2 proxy VMs use 2 IN_USE_ADDRESSES and 2 STATIC_ADDRESSES, and E2 CPUS quota")
	var r provider.Result
	switch {
	case healthy == 0:
		r = fail("gcloud compute instance-groups managed list-instances "+c.proxyName()+"-0 --zone ZONE; read the serial port of the proxy VMs",
			"no healthy proxy VM: runner VMs have no egress")
	case healthy < 2:
		r = warn("wait for autohealing (up to 10 min), or run gcloud compute instances get-serial-port-output VM --zone ZONE --project PROJECT",
			"%d of %d proxy VMs healthy: egress works, but without a spare", healthy, len(all))
	case stale > 0:
		r = warn("run gcloud compute instances get-serial-port-output VM --zone ZONE --project PROJECT; the self test writes guest attribute jobvm/egress",
			"%d proxy VMs healthy, but %d self tests are not ok or older than %s", healthy, stale, selfTestMaxAge)
	case unread > 0:
		r = skip("%d proxy VMs healthy, but %d self tests are not checked: no permission to read the guest attributes", healthy, unread)
	default:
		r = pass("%d proxy VMs healthy in load balancer %s; self tests ok", healthy, c.proxyName())
	}
	r.Details = details
	return r
}

// zoneAndName splits an instance URL: .../zones/Z/instances/N.
func zoneAndName(link string) (string, string, bool) {
	parts := strings.Split(link, "/")
	for i := 0; i+3 < len(parts); i++ {
		if parts[i] == "zones" && parts[i+2] == "instances" {
			return parts[i+1], parts[i+3], true
		}
	}
	return "", "", false
}

// proxyVM returns the external IP of a proxy VM and its self test result.
func (c *Checker) proxyVM(ctx context.Context, zone, name string) (string, string) {
	base := fmt.Sprintf("%sprojects/%s/zones/%s/instances/%s", computeAPI, c.F.Project, zone, name)
	ext := "unknown"
	var inst struct {
		NetworkInterfaces []struct {
			AccessConfigs []struct {
				NatIP string `json:"natIP"`
			} `json:"accessConfigs"`
		} `json:"networkInterfaces"`
	}
	if err := c.API.Get(ctx, base, &inst); err == nil {
		ext = "none"
		for _, n := range inst.NetworkInterfaces {
			for _, a := range n.AccessConfigs {
				if a.NatIP != "" {
					ext = a.NatIP
				}
			}
		}
	}
	var ga struct {
		QueryValue struct {
			Items []struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			} `json:"items"`
		} `json:"queryValue"`
	}
	if err := c.API.Get(ctx, base+"/getGuestAttributes?queryPath=jobvm%2F", &ga); err != nil {
		if IsDenied(err) {
			return ext, "unknown (no permission to read guest attributes)"
		}
		return ext, "missing"
	}
	for _, it := range ga.QueryValue.Items {
		if it.Key != "egress" {
			continue
		}
		// "ok 200 2026-11-21T12:00:00Z"
		f := strings.Fields(it.Value)
		if len(f) == 3 {
			if t, err := time.Parse(time.RFC3339, f[2]); err == nil && c.now().Sub(t) > selfTestMaxAge {
				return ext, "stale (" + it.Value + ")"
			}
		}
		return ext, it.Value
	}
	return ext, "missing"
}
