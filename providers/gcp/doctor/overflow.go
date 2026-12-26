// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The overflow regions check (docs/multi-region.md). An install with
// JOBVM_OVERFLOW_REGIONS launches a job in an overflow region when the
// home region has no quota or capacity. Each overflow region needs an
// entry in JOBVM_REGIONS with a subnet, the instance templates of the
// region (when the install uses templates), egress, and quota.

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"slices"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/partial"
)

// OwnZones returns the names of silent that can have VMs of the install.
// It returns all of them when the service was not read: its overflow
// regions are then not known.
func (f *Facts) OwnZones(silent []string) []string {
	if f.Service == nil || f.Region == "" {
		return silent
	}
	var out []string
	for _, s := range silent {
		if slices.ContainsFunc(append([]string{f.Region}, f.OverflowRegions()...), func(r string) bool { return partial.InRegion(s, r) }) {
			out = append(out, s)
		}
	}
	return out
}

// OverflowRegions returns the overflow regions of the install, in order.
func (f *Facts) OverflowRegions() []string { return splitList(f.Get("JOBVM_OVERFLOW_REGIONS", "")) }

// regionDefs reads JOBVM_REGIONS.
func (f *Facts) regionDefs() (map[string]provider.Region, error) {
	js := f.Get("JOBVM_REGIONS", "")
	if js == "" {
		return nil, nil
	}
	var m map[string]provider.Region
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		return nil, fmt.Errorf("JOBVM_REGIONS: %w", err)
	}
	return m, nil
}

// ForRegion returns a copy of the facts for another region (the quota
// report of an overflow region).
func (f *Facts) ForRegion(region string) *Facts {
	g := *f
	g.Region = region
	return &g
}

func shortLink(s string) string {
	if i := strings.Index(s, "projects/"); i >= 0 {
		return s[i:]
	}
	return s
}

func (c *Checker) overflowRegions(ctx context.Context) provider.Result {
	names := c.F.OverflowRegions()
	if len(names) == 0 {
		return skip("no overflow regions (overflow_regions is empty)")
	}
	defs, err := c.F.regionDefs()
	if err != nil {
		return fail("check JOBVM_REGIONS (Terraform overflow_regions)", "%v", err)
	}
	usesTemplates := c.F.Get("JOBVM_INSTANCE_TEMPLATE_X64", "") != "" || c.F.Get("JOBVM_INSTANCE_TEMPLATE_ARM64", "") != ""
	// The regions do not depend on each other: read them at the same time.
	parts := make([]overflowRegion, len(names))
	together(len(names), func(i int) {
		def, ok := defs[names[i]]
		if !ok {
			parts[i].add(names[i], provider.Fail, "not in JOBVM_REGIONS: the controller refuses to start")
			return
		}
		c.overflowRegion(ctx, &parts[i], names[i], def, usesTemplates)
	})
	r := provider.Result{Status: provider.Pass}
	var bad, short []string
	for i, p := range parts {
		r.Status = core.Worse(r.Status, p.r.Status)
		r.Details = append(r.Details, p.r.Details...)
		for _, l := range p.unread {
			r.ReadErrors.Line(l)
		}
		if p.bad {
			bad = append(bad, names[i])
		}
		if p.short {
			short = append(short, names[i])
		}
	}
	switch r.Status {
	case provider.Pass:
		r.Reason = fmt.Sprintf("%d overflow region(s) ready: %s", len(names), strings.Join(names, ", "))
	case provider.Fail:
		r.Reason = "overflow region not ready: " + strings.Join(bad, ", ")
		r.Fix = docsurl.Links("set overflow_regions in Terraform and apply (it makes the subnet, the NAT and the templates); see docs/multi-region.md")
	default:
		r.Reason = "An overflow region is not fully ready: " + strings.Join(short, ", ")
		r.Fix = docsurl.Links("See the quota of each region: jobvm quota plan. Then ask Google for more (docs/multi-region.md)")
	}
	return r
}

// overflowRegion is the result of one overflow region.
type overflowRegion struct {
	r          provider.Result
	unread     []string // the detail lines of a read that failed
	bad, short bool
}

func (p *overflowRegion) add(region string, s provider.Status, line string) {
	p.r.Status = core.Worse(p.r.Status, s)
	p.r.Details = append(p.r.Details, string(s)+" "+region+": "+line)
	p.bad = p.bad || s == provider.Fail
	p.short = p.short || s == provider.Warn
}

// overflowRegion checks the parts of one overflow region.
func (c *Checker) overflowRegion(ctx context.Context, p *overflowRegion, name string, def provider.Region, usesTemplates bool) {
	p.r.Status = provider.Pass
	worse := p.add
	unread := func(region, line string) {
		worse(region, provider.Warn, line)
		p.unread = append(p.unread, p.r.Details[len(p.r.Details)-1])
	}
	if name == c.F.Region {
		worse(name, provider.Fail, "the home region is in the overflow list")
		return
	}
	// Subnet.
	var s subnet
	switch {
	case def.Subnetwork == "":
		worse(name, provider.Warn, "no subnet: the VMs use the default network")
	default:
		err := c.API.Get(ctx, computeAPI+shortLink(def.Subnetwork), &s)
		switch {
		case err != nil && IsNotFound(err):
			worse(name, provider.Fail, "subnet "+shortLink(def.Subnetwork)+" not found")
		case err != nil:
			unread(name, "subnet: "+core.Trunc(err.Error(), 100))
		case !strings.Contains(shortLink(s.SelfLink), "/regions/"+name+"/"):
			worse(name, provider.Fail, "subnet "+s.Name+" is not in "+name)
		default:
			line := fmt.Sprintf("subnet %s %s", s.Name, s.IPCidrRange)
			if !s.PrivateIPGoogleAccess {
				worse(name, provider.Warn, line+", no Private Google Access")
			} else {
				p.r.Details = append(p.r.Details, "PASS "+name+": "+line+", Private Google Access on")
			}
		}
	}
	// Templates: one per arch, in the region.
	for _, t := range []struct{ arch, path string }{{"x64", def.TemplateX64}, {"arm64", def.TemplateArm64}} {
		if t.path == "" {
			if usesTemplates {
				worse(name, provider.Warn, "no "+t.arch+" instance template: the controller sends the full VM request")
			}
			continue
		}
		path := shortLink(t.path)
		if !strings.Contains(path, "/regions/"+name+"/") {
			worse(name, provider.Fail, t.arch+" template "+path+" is not in "+name+"; the controller does not use it")
			continue
		}
		var tmpl struct {
			Name string `json:"name"`
		}
		if err := c.API.Get(ctx, computeAPI+path, &tmpl); err != nil {
			if IsNotFound(err) {
				worse(name, provider.Fail, t.arch+" template "+path+" not found")
			} else {
				unread(name, t.arch+" template: "+core.Trunc(err.Error(), 100))
			}
			continue
		}
		p.r.Details = append(p.r.Details, "PASS "+name+": "+t.arch+" template "+tmpl.Name)
	}
	// Egress: Cloud NAT is regional. self_nat: gcp.egress and
	// gcp.egress-nat check the routes and the NAT VMs of each region.
	if c.egressMode() == "nat" && s.Name != "" {
		switch n, err := c.regionNAT(ctx, name, s); {
		case err != nil:
			unread(name, "Cloud NAT not checked: "+core.Trunc(err.Error(), 100))
		case n == nil:
			worse(name, provider.Fail, "no Cloud NAT covers "+s.Name+": the VMs cannot reach GitHub")
		default:
			ports := n.MinPortsPerVM
			if ports == 0 {
				ports = 64
			}
			if p := n.timeWaitProblem(ports); p != "" {
				worse(name, provider.Warn, p+"; run terraform apply (the module sets tcp_time_wait_timeout_sec = 30)")
			}
		}
	}
	// Quota: the same need as the home region (the worst case: the
	// whole peak moves to this region).
	rep, err := c.quotaReport(ctx, name)
	if err != nil {
		unread(name, "quotas: "+core.Trunc(err.Error(), 100))
		return
	}
	for _, l := range rep.Lines {
		switch l.Status {
		case provider.Fail, provider.Warn:
			worse(name, l.Status, l.Text())
		case provider.Skip:
			// A limit that the Cloud Quotas API did not give.
			line := "SKIP " + name + ": " + l.Text()
			if rep.InfoErr != nil {
				p.unread = append(p.unread, line)
			}
			p.r.Details = append(p.r.Details, line)
		}
	}
	if rep.Status == provider.Pass {
		p.r.Details = append(p.r.Details, "PASS "+name+": quotas fit the planned peak")
	}
}

// regionNAT returns the Cloud NAT gateway in the region that covers the
// subnet, or nil. An error tells that it cannot read the routers.
func (c *Checker) regionNAT(ctx context.Context, region string, s subnet) (*nat, error) {
	var routers struct {
		Items []struct {
			Network string `json:"network"`
			Nats    []nat  `json:"nats"`
		} `json:"items"`
	}
	proj := netProject(s.SelfLink)
	if proj == "" {
		proj = c.F.Project
	}
	if err := c.API.Get(ctx, fmt.Sprintf("%sprojects/%s/regions/%s/routers", computeAPI, proj, region), &routers); err != nil {
		return nil, err
	}
	for _, rt := range routers.Items {
		if !sameLink(rt.Network, s.Network) {
			continue
		}
		for _, n := range rt.Nats {
			if strings.HasPrefix(n.SourceSubnetworkIPRangesToNat, "ALL_SUBNETWORKS") {
				return &n, nil
			}
			for _, sn := range n.Subnetworks {
				if sameLink(sn.Name, s.SelfLink) || lastPart(sn.Name) == s.Name {
					return &n, nil
				}
			}
		}
	}
	return nil, nil
}
