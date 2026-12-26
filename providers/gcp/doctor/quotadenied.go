// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The quota requests that Google denied, and what to do instead: the same
// request again gets the same answer.

import (
	"strings"

	"github.com/jobvm/cli/provider"
)

// DeniedQuota is a request that Google denied for a quota that the plan needs.
type DeniedQuota struct {
	Pref     QuotaPref
	Limit    float64
	HasLimit bool
	Need     float64  // the value that the plan asks for; 0: it asks for none
	Unit     string   // of Need
	Instead  []string // what to do; each one is a sentence without a dot
}

// insteadOf are the ways around a quota that does not grow.
func insteadOf(k QuotaKey) []string {
	region := "add another region (overflow_regions in main.tf)"
	switch {
	case isAddress(k):
		return []string{"use Cloud NAT, so that the VMs need no external address (egress = \"nat\" in main.tf)", region}
	case isDisk(k):
		return []string{"use a smaller boot disk (disk_default_gb in main.tf)", region}
	case k.Region == "":
		return []string{"use smaller VMs for your jobs (cpu= in the label)"}
	case strings.Contains(k.ID, "CPUS"):
		return []string{"use another machine family (default_families_x64 in main.tf)", region, "use smaller VMs for your jobs (cpu= in the label)"}
	}
	return []string{region}
}

// Denied returns the denied requests of the quotas that are too small now.
func (r *QuotaReport) Denied() []DeniedQuota {
	want := map[QuotaKey]QuotaRequest{}
	for _, q := range r.planned() {
		want[q.Key] = q
	}
	var out []DeniedQuota
	for _, p := range r.Prefs {
		if p.State() != "denied" {
			continue
		}
		for _, l := range r.Lines {
			if l.Key != p.Key() || l.Status == provider.Pass || l.HasLimit && l.Limit >= p.Preferred {
				continue
			}
			d := DeniedQuota{Pref: p, Limit: l.Limit, HasLimit: l.HasLimit, Unit: l.Unit, Instead: insteadOf(l.Key)}
			if q, ok := want[l.Key]; ok {
				d.Need = q.Value
			}
			out = append(out, d)
			break
		}
	}
	return out
}

// Text tells what Google denied.
func (d DeniedQuota) Text() string {
	s := "Google denied your request for " + num(d.Pref.Preferred) + "."
	if d.HasLimit {
		s += " The limit stays " + num(d.Limit) + "."
	}
	return s
}
