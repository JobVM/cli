// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// The self-managed NAT VMs (egress = self_nat, terraform modules/self-nat).
// Resource names follow the module, with PREFIX = NAME-nat-REGION:
//   - the NAT VMs: PREFIX-N-xxxx (label jobvm=nat), one per zone,
//   - the default route: PREFIX-default (next hop: the load balancer
//     PREFIX) or PREFIX-default-N (ECMP, next hop: the internal IP of VM N),
//   - the Google API routes: PREFIX-private-googleapis and
//     PREFIX-restricted-googleapis,
//   - the guest attribute jobvm/nat: "ok REASON conntrack=N/M TIME", written
//     each minute by the NAT VM.

// natSelfTestMaxAge is the age limit of the NAT VM self test result.
const natSelfTestMaxAge = 5 * time.Minute

// natRegions returns the regions with NAT VMs and the tag of each: the
// keys of JOBVM_REGION_TAGS (egress = self_nat) or of
// JOBVM_PRIVATE_REGION_TAGS (private_egress = self_nat). Without it: the
// home region and the tag that the module uses.
func (c *Checker) natRegions() map[string]string {
	out := map[string]string{}
	env := "JOBVM_REGION_TAGS"
	if c.privateSelfNAT() {
		env = "JOBVM_PRIVATE_REGION_TAGS"
	}
	var m map[string][]string
	if err := json.Unmarshal([]byte(c.F.Env[env]), &m); err == nil {
		for r, tags := range m {
			if len(tags) > 0 {
				out[r] = tags[0]
			}
		}
	}
	if len(out) == 0 {
		out[c.F.Region] = c.F.Name + "-egress-" + c.F.Region
	}
	return out
}

func (c *Checker) natPrefix(region string) string { return c.F.Name + "-nat-" + region }

type route struct {
	Name           string   `json:"name"`
	Network        string   `json:"network"`
	DestRange      string   `json:"destRange"`
	Priority       int      `json:"priority"`
	Tags           []string `json:"tags"`
	NextHopIlb     string   `json:"nextHopIlb"`
	NextHopIP      string   `json:"nextHopIp"`
	NextHopGateway string   `json:"nextHopGateway"`
	Warnings       []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"warnings"`
}

// natRoutes returns the routes of the NAT module in the network project.
func (c *Checker) natRoutes(ctx context.Context, s *subnet) ([]route, error) {
	var out struct {
		Items []route `json:"items"`
	}
	proj := netProject(s.Network)
	filter := fmt.Sprintf(`name eq "%s-nat-.*"`, c.F.Name)
	if err := c.API.Get(ctx, computeAPI+"projects/"+proj+"/global/routes?maxResults=500&filter="+url.QueryEscape(filter), &out); err != nil {
		return nil, err
	}
	var mine []route
	for _, r := range out.Items {
		if sameLink(r.Network, s.Network) {
			mine = append(mine, r)
		}
	}
	return mine, nil
}

// selfNATEgress is gcp.egress for self_nat: in each region, a default route
// through the NAT VMs for the region tag (active, with an existing next
// hop), and the Google API routes through the default internet gateway.
func (c *Checker) selfNATEgress(ctx context.Context, s *subnet) provider.Result {
	routes, err := c.natRoutes(ctx, s)
	if err != nil {
		return c.apiErr("list routes", err)
	}
	regions := c.natRegions()
	names := sortedKeys(regions)
	r := provider.Result{Status: provider.Pass}
	var bad []string
	worse := func(st provider.Status, line string) {
		r.Status = core.Worse(r.Status, st)
		r.Details = append(r.Details, string(st)+" "+line)
		if st != provider.Pass {
			bad = append(bad, line)
		}
	}
	for _, region := range names {
		tag, prefix := regions[region], c.natPrefix(region)
		var active, inactive []string
		apis := map[string]bool{}
		for _, rt := range routes {
			if !strings.HasPrefix(rt.Name, prefix+"-") || !slices.Contains(rt.Tags, tag) {
				continue
			}
			switch {
			case rt.DestRange == "0.0.0.0/0" && (rt.NextHopIlb != "" || rt.NextHopIP != ""):
				hop := rt.NextHopIP
				if rt.NextHopIlb != "" {
					hop = "load balancer " + lastPart(rt.NextHopIlb)
					if err := c.API.Get(ctx, computeAPI+shortLink(rt.NextHopIlb), &struct{}{}); IsNotFound(err) {
						inactive = append(inactive, rt.Name+" (forwarding rule "+lastPart(rt.NextHopIlb)+" not found)")
						continue
					}
				}
				if len(rt.Warnings) > 0 {
					inactive = append(inactive, fmt.Sprintf("%s via %s (%s)", rt.Name, hop, rt.Warnings[0].Code))
					continue
				}
				active = append(active, fmt.Sprintf("%s via %s, priority %d", rt.Name, hop, rt.Priority))
			case rt.NextHopGateway != "" && strings.HasSuffix(rt.NextHopGateway, "default-internet-gateway"):
				apis[rt.DestRange] = true
			}
		}
		switch {
		case len(active) == 0:
			worse(provider.Fail, fmt.Sprintf("%s: no active default route through the NAT VMs for tag %s: the runner VMs have no egress", region, tag))
		case len(inactive) > 0:
			worse(provider.Warn, fmt.Sprintf("%s: %d of %d default routes inactive: %s", region, len(inactive), len(active)+len(inactive), strings.Join(inactive, "; ")))
		default:
			worse(provider.Pass, fmt.Sprintf("%s: %s", region, strings.Join(active, "; ")))
		}
		if !apis["199.36.153.8/30"] {
			worse(provider.Warn, fmt.Sprintf("%s: no route to private.googleapis.com (199.36.153.8/30) through the default internet gateway for tag %s: Google API traffic goes through the NAT VMs", region, tag))
		}
	}
	switch r.Status {
	case provider.Pass:
		r.Reason = fmt.Sprintf("self-managed NAT: default routes active in %s", strings.Join(names, ", "))
	case provider.Fail:
		r.Reason = "self-managed NAT: " + bad[0]
		r.Fix = "terraform apply; gcloud compute routes list --filter=\"name~" + c.F.Name + "-nat-\""
	default:
		r.Reason = "self-managed NAT: " + strings.Join(bad, "; ")
		r.Fix = "see gcp.egress-nat for the NAT VMs; terraform apply restores missing routes"
	}
	r.Details = append(r.Details, "health of the NAT VMs: see gcp.egress-nat")
	return r
}

// natVM is one NAT VM as the check sees it.
type natVM struct {
	Name, Zone, Status, EgressIP, SelfTest string
	Spot                                   bool
}

// egressNAT is gcp.egress-nat: in each region, the NAT VMs run and their
// self test is ok and new. With a load balancer next hop, the VMs are
// HEALTHY in it. WARN for a spot NAT VM, for NAT VMs in one zone only, and
// for one healthy NAT VM of two or more.
func (c *Checker) egressNAT(ctx context.Context) provider.Result {
	if !c.hasNATVMs() {
		return skip("egress is %s, not self_nat, and no private_egress", c.egressMode())
	}
	all, silent, err := listInstances(ctx, c.API, c.F.Project, "labels.jobvm=nat")
	if err != nil {
		return c.apiErr("list NAT VMs", err)
	}
	regions := c.natRegions()
	names := sortedKeys(regions)
	r := provider.Result{Status: provider.Pass}
	var bad []string
	worse := func(st provider.Status, line string) {
		r.Status = core.Worse(r.Status, st)
		if st != provider.Pass {
			bad = append(bad, line)
		}
		r.Details = append(r.Details, string(st)+" "+line)
	}
	total := 0
	noAnswers := 0 // the regions with a silent zone
	for _, region := range names {
		prefix := c.natPrefix(region)
		if s := inRegion(silent, region); len(s) > 0 {
			// Without the VMs of a zone, the number of the NAT VMs is not known.
			worse(provider.Warn, region+": "+noAnswer(s))
			noAnswers++
			continue
		}
		var vms []natVM
		for _, in := range all {
			if !strings.HasPrefix(in.Name, prefix+"-") {
				continue
			}
			v := natVM{Name: in.Name, Zone: lastPart(in.Zone), Status: in.Status,
				Spot: in.Scheduling.ProvisioningModel == "SPOT" || in.Scheduling.Preemptible, EgressIP: "none"}
			for _, n := range in.NetworkInterfaces {
				for _, a := range n.AccessConfigs {
					if a.NatIP != "" {
						v.EgressIP = a.NatIP
					}
				}
			}
			v.SelfTest = c.natSelfTest(ctx, v.Zone, v.Name)
			vms = append(vms, v)
		}
		lbHealth, lbErr := c.natLBHealth(ctx, region, prefix)
		if errors.Is(lbErr, errNoLBRead) {
			// With next_hop = ecmp there is no load balancer: no SKIP.
			r.Details = append(r.Details, r.ReadErrors.Line(region+": "+lbErr.Error()))
			lbErr = nil
		}
		if lbErr != nil {
			r.Details = append(r.Details, r.ReadErrors.Line(region+": the load balancer health is not checked: "+core.Trunc(lbErr.Error(), 100)))
		}
		zones := map[string]bool{}
		healthy, unread := 0, 0
		for _, v := range vms {
			zones[v.Zone] = true
			ok := v.Status == "RUNNING" && strings.HasPrefix(v.SelfTest, "ok")
			// unknown: no proof of a fault, but a read was refused.
			unknown := v.Status == "RUNNING" && strings.HasPrefix(v.SelfTest, "unknown")
			line := fmt.Sprintf("%s (%s): %s, egress IP %s, self test %s", v.Name, v.Zone, v.Status, v.EgressIP, v.SelfTest)
			if lbErr != nil {
				unknown = unknown || ok
				ok = false
			} else if lbHealth != nil {
				h := lbHealth[v.Name]
				if h == "" {
					// A new load balancer reports no state for some seconds.
					h = "no health state (not in the load balancer, or new)"
				}
				line += ", load balancer " + h
				ok = ok && h == "HEALTHY"
				unknown = unknown && h == "HEALTHY"
			}
			if ok {
				healthy++
			} else if unknown {
				unread++
			}
			r.Details = append(r.Details, line)
			if v.Spot {
				worse(provider.Warn, fmt.Sprintf("%s: NAT VM %s is spot: a preemption stops its share of the egress", region, v.Name))
			}
		}
		total += len(vms)
		switch {
		case len(vms) == 0:
			worse(provider.Fail, fmt.Sprintf("%s: no NAT VM (%s-*)", region, prefix))
			continue
		case unread > 0 && healthy+unread == len(vms):
			worse(provider.Skip, fmt.Sprintf("%s: %d of %d NAT VMs healthy, %d not checked: no permission to read the self test or the load balancer health", region, healthy, len(vms), unread))
		case healthy == 0 && unread == 0:
			worse(provider.Fail, fmt.Sprintf("%s: no healthy NAT VM of %d: the runner VMs have no egress", region, len(vms)))
		case unread > 0:
			worse(provider.Warn, fmt.Sprintf("%s: %d of %d NAT VMs not healthy, %d not checked: no permission to read the self test or the load balancer health", region, len(vms)-healthy-unread, len(vms), unread))
		case healthy < len(vms):
			worse(provider.Warn, fmt.Sprintf("%s: %d of %d NAT VMs healthy: egress works, but without a spare", region, healthy, len(vms)))
		default:
			worse(provider.Pass, fmt.Sprintf("%s: %d NAT VMs healthy", region, healthy))
		}
		if len(zones) < 2 {
			worse(provider.Warn, fmt.Sprintf("%s: all NAT VMs are in one zone: a zone outage stops the egress", region))
		}
	}
	r.Details = append(r.Details, fmt.Sprintf("the %d NAT VMs use %d IN_USE_ADDRESSES and %d STATIC_ADDRESSES, and E2 CPUS quota", total, total, total))
	switch r.Status {
	case provider.Pass:
		r.Reason = fmt.Sprintf("NAT VMs healthy in %s; self tests ok", strings.Join(names, ", "))
	case provider.Fail:
		r.Reason = bad[0]
		r.Fix = "gcloud compute instance-groups managed list-instances " + c.natPrefix(names[0]) + "-0 --zone ZONE; read the serial port of the NAT VMs"
	case provider.Skip:
		r.Reason = strings.Join(bad, "; ")
	default:
		r.Reason = strings.Join(bad, "; ")
		r.Fix = "wait for autohealing (up to 5 min), or read the serial port of the NAT VM; set the NAT VMs to standard VMs in 2 zones (self_nat_zones)"
		if noAnswers == len(bad) {
			r.Fix = "run `jobvm doctor` again when the zones answer"
		}
	}
	return r
}

// errNoLBRead tells that the account cannot see if a load balancer exists.
var errNoLBRead = errors.New("the load balancer is not checked: no permission to read the backend service")

// natLBHealth returns the health state of each NAT VM in the load balancer
// PREFIX (next_hop = ilb), or nil when there is no load balancer (ecmp). An
// error tells that a load balancer exists and its health was not read.
func (c *Checker) natLBHealth(ctx context.Context, region, prefix string) (map[string]string, error) {
	var bs struct {
		Backends []struct {
			Group string `json:"group"`
		} `json:"backends"`
	}
	bsURL := fmt.Sprintf("%sprojects/%s/regions/%s/backendServices/%s", computeAPI, c.F.Project, region, prefix)
	if err := c.API.Get(ctx, bsURL, &bs); err != nil {
		if IsDenied(err) {
			return nil, errNoLBRead
		}
		return nil, nil
	}
	out := map[string]string{}
	for _, b := range bs.Backends {
		var h struct {
			HealthStatus []struct {
				Instance    string `json:"instance"`
				HealthState string `json:"healthState"`
			} `json:"healthStatus"`
		}
		if err := c.API.Post(ctx, bsURL+"/getHealth", map[string]string{"group": b.Group}, &h); err != nil {
			if IsDenied(err) {
				return nil, err
			}
			continue
		}
		for _, x := range h.HealthStatus {
			out[lastPart(x.Instance)] = x.HealthState
		}
	}
	return out, nil
}

// natSelfTest returns the guest attribute jobvm/nat of a NAT VM.
func (c *Checker) natSelfTest(ctx context.Context, zone, name string) string {
	var ga struct {
		QueryValue struct {
			Items []struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			} `json:"items"`
		} `json:"queryValue"`
	}
	base := fmt.Sprintf("%sprojects/%s/zones/%s/instances/%s", computeAPI, c.F.Project, zone, name)
	if err := c.API.Get(ctx, base+"/getGuestAttributes?queryPath=jobvm%2F", &ga); err != nil {
		if IsDenied(err) {
			return "unknown (no permission to read guest attributes)"
		}
		return "missing"
	}
	for _, it := range ga.QueryValue.Items {
		if it.Key != "nat" {
			continue
		}
		// "ok ok conntrack=12/262144 2026-11-22T02:00:00Z"
		f := strings.Fields(it.Value)
		if len(f) >= 2 {
			if t, err := time.Parse(time.RFC3339, f[len(f)-1]); err == nil && c.now().Sub(t) > natSelfTestMaxAge {
				return "stale (" + it.Value + ")"
			}
		}
		return it.Value
	}
	return "missing"
}
