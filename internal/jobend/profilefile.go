// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// The full report in the profiles bucket and the folder date rule
// (docs/ebpf.md, "Folder date"). The plugin cuts the guest attribute
// jobvm/profile to 8 KiB. When it was cut, the controller reads the full
// report profile.json from the folder of the job, cuts it to the
// job.timeline limit (MaxProfileJSON) and writes that.

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/provider"
)

// ProfileFile is the full report in the folder of the per-job files.
const ProfileFile = "profile.json"

// MaxProfileFileBytes is the largest profile.json that the controller
// reads (the default limit of the plugin is 256 KiB).
const MaxProfileFileBytes = 1 << 20

// MaxProfileJSON is the most bytes of the profile in job.timeline: the
// limit of a checked object in the event details (events.MaxDetailJSON)
// less a margin.
const MaxProfileJSON = 32<<10 - 512

// FileCutNames are the names of files_cut (jobprof.CutNames): the
// per-job files at their size limit. job.timeline gets <name>_cut: true.
var FileCutNames = []string{"net", "inventory", "build", "cache_use", "profile", "steps"}

// ProfileFolders returns the folders of the per-job files of a VM
// by the folder date rule: PREFIX/YYYY-MM-DD/VM with the UTC date of the
// launch of the job (VM metadata jobvm-launch-at), then the next day. A
// plugin of 2026-11-27 or older used the date of its start, which can be
// after midnight. nil without an upload URL, a VM name or a launch time.
func ProfileFolders(uploadURL, vm string, launch time.Time) []string {
	u := strings.TrimRight(uploadURL, "/")
	if _, ok := provider.ParseFileLocation(u); !ok || vm == "" || strings.ContainsAny(vm, "/.") || launch.IsZero() {
		return nil
	}
	d := launch.UTC()
	return []string{u + "/" + d.Format("2006-01-02") + "/" + vm, u + "/" + d.AddDate(0, 0, 1).Format("2006-01-02") + "/" + vm}
}

// InProfileFolders tells if a folder (for example the url of the guest
// report) is one of ProfileFolders. A guest is not trusted: the
// controller reads only a folder that the rule gives.
func InProfileFolders(folder, uploadURL, vm string, launch time.Time) bool {
	return slices.Contains(ProfileFolders(uploadURL, vm, launch), strings.TrimRight(folder, "/"))
}

// ParseProfileFile parses and checks a profile.json file and cuts it to
// max bytes of JSON (Fit). ok is false for a bad or too large file.
func ParseProfileFile(b []byte, max int) (Profile, bool) {
	p, ok := parseProfile(string(b), MaxProfileFileBytes)
	if !ok {
		return Profile{}, false
	}
	p.Fit(max)
	return p, true
}

// CutKeys returns the job.timeline keys of the cut files, for example
// net_cut.
func (p *Profile) CutKeys() []string {
	var out []string
	for _, k := range FileCutNames {
		if p.FilesCut[k] > 0 {
			out = append(out, k+"_cut")
		}
	}
	return out
}

func (p *Profile) cleanCut() {
	var m map[string]int64
	for _, k := range FileCutNames {
		if v := p.FilesCut[k]; v > 0 {
			if m == nil {
				m = map[string]int64{}
			}
			m[k] = min(v, int64(maxProfileCnt))
		}
	}
	p.FilesCut = m
	p.Dropped = max(0, min(p.Dropped, int64(maxProfileCnt)))
}

func profileSize(p *Profile) int { b, _ := json.Marshal(p); return len(b) }

// cutList keeps the first n items of s and adds the removed count to d.
func cutList[T any](s []T, n int, d *int64) []T {
	if len(s) <= n {
		return s
	}
	*d += int64(len(s) - n)
	return s[:n]
}

// Fit cuts the profile to max bytes of JSON in the order of the plugin
// (jobprof.Report.Fit): the values of the job.timeline and job_facts
// columns stay, the long lists go first. It returns false when the
// profile still does not fit.
func (p *Profile) Fit(max int) bool {
	fits := func() bool { return profileSize(p) <= max }
	if fits() {
		return true
	}
	p.Cut = true
	for i := range p.Disks {
		p.Disks[i].Hist = nil
	}
	if fits() {
		return true
	}
	for n := 3; n >= 0; n-- {
		for i := range p.Steps {
			p.Steps[i].CPU, p.Steps[i].Off = cutList(p.Steps[i].CPU, n, &p.Dropped), cutList(p.Steps[i].Off, n, &p.Dropped)
		}
		if fits() {
			return true
		}
	}
	for i := range p.Steps {
		if c := p.Steps[i].Cg; c != nil {
			p.Steps[i].Cg = &ProfileCgUsage{PeakMB: c.PeakMB, PeakSrc: c.PeakSrc, AnonMB: c.AnonMB, OOMKill: c.OOMKill, CPUMS: c.CPUMS}
		}
	}
	if fits() {
		return true
	}
	if p.Build != nil {
		for n := 3; n >= 0; n-- {
			for i := range p.Build.Tools {
				p.Build.Tools[i].Top = cutList(p.Build.Tools[i].Top, n, &p.Dropped)
			}
			if fits() {
				return true
			}
		}
	}
	if u := p.CacheUse; u != nil {
		for i := range u.Ent {
			for j := range u.Ent[i].Roots {
				p.Dropped += int64(len(u.Ent[i].Roots[j].Kids))
				u.Ent[i].Roots[j].Kids = nil
			}
		}
		if fits() {
			return true
		}
		for _, n := range []int{2, 1} {
			for i := range u.Ent {
				u.Ent[i].Roots = cutList(u.Ent[i].Roots, n, &p.Dropped)
			}
			if fits() {
				return true
			}
		}
		u.Ent = cutList(u.Ent, 3, &p.Dropped)
		if fits() {
			return true
		}
	}
	for _, o := range []*ProfileOut{p.CPU, p.OffCPU} {
		if o != nil {
			o.Top = cutList(o.Top, 5, &p.Dropped)
		}
	}
	p.Pkgs = cutList(p.Pkgs, 10, &p.Dropped)
	if p.Inv != nil {
		p.Inv.Act = cutList(p.Inv.Act, 10, &p.Dropped)
	}
	for len(p.Steps) > 0 && !fits() {
		p.Steps = cutList(p.Steps, len(p.Steps)-1, &p.Dropped)
	}
	for _, o := range []*ProfileOut{p.CPU, p.OffCPU} {
		for o != nil && len(o.Top) > 0 && !fits() {
			o.Top = cutList(o.Top, len(o.Top)-1, &p.Dropped)
		}
	}
	for len(p.Pkgs) > 0 && !fits() {
		p.Pkgs = cutList(p.Pkgs, len(p.Pkgs)-1, &p.Dropped)
	}
	for p.Inv != nil && len(p.Inv.Act) > 0 && !fits() {
		p.Inv.Act = cutList(p.Inv.Act, len(p.Inv.Act)-1, &p.Dropped)
	}
	// The other flow domains (the egress baseline needs them): late
	// here, first in the plugin, because the plugin cuts the guest
	// report and the controller then reads profile.json.
	if p.Net != nil && len(p.Net.Names) > 0 && !fits() {
		p.Dropped += int64(len(p.Net.Names))
		p.Net.Names = nil
	}
	if p.Net != nil && !fits() {
		p.Net.Top = cutList(p.Net.Top, 5, &p.Dropped)
		for len(p.Net.Top) > 0 && !fits() {
			p.Net.Top = cutList(p.Net.Top, len(p.Net.Top)-1, &p.Dropped)
		}
	}
	for p.CacheUse != nil && len(p.CacheUse.Ent) > 0 && !fits() {
		p.CacheUse.Ent = cutList(p.CacheUse.Ent, len(p.CacheUse.Ent)-1, &p.Dropped)
	}
	if !fits() {
		p.Disks = cutList(p.Disks, 4, &p.Dropped)
	}
	return fits()
}
