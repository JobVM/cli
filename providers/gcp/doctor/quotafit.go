// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// What fits now, and the "fits the quotas" first-run profile of
// "jobvm init --fit-quotas". See docs/quotas.md, "First run in a new
// project".

import (
	"fmt"
	"math"
	"strings"
)

// Disk sizes of the fit profile. A default job has the label default
// (75 GB). The profile does not go below MinFitDiskGB: the stock Ubuntu
// image has 10 GB, and the work dir, the Docker images and the caches of
// a job need the rest.
const (
	DefaultDiskGB = 75
	MinFitDiskGB  = 30
)

// lineJobs returns the number of default jobs that the line holds, with
// the fallback families. ok is false when the line does not limit the
// default job (no limit read, no limit, or the spot quota with limit 0).
func (l QuotaLine) lineJobs() (int, bool) {
	if l.PerJob <= 0 || !l.HasLimit || l.Unlimited || (strings.HasPrefix(l.Key.ID, "PREEMPTIBLE-") && l.Limit == 0) {
		return 0, false
	}
	if l.AltJobs < 0 && len(l.Alts) > 0 {
		return 0, false
	}
	own := l.Peak - l.PerVM*float64(l.peakJobs)
	n := max(0, int(math.Floor((l.Limit-own)/l.PerJob)))
	return n + max(0, l.AltJobs), true
}

// DefaultJobsFit returns the number of parallel default jobs that the
// current limits hold, and the first limit. ok is false when no limit
// was read.
func (r *QuotaReport) DefaultJobsFit() (n int, first QuotaKey, ok bool) {
	for _, l := range r.Lines {
		j, lim := l.lineJobs()
		if !lim {
			continue
		}
		if !ok || j < n {
			n, first, ok = j, l.Key, true
		}
	}
	return n, first, ok
}

// FitProfile is the result of Fit: smaller settings that fit the
// current limits. A zero value of a field means no change.
type FitProfile struct {
	Peak   int    // the planned peak
	Before int    // default jobs that fit with the plan settings
	MaxVMs int    // the module variable max_vms
	DiskGB int    // the module variable disk_default_gb; 0: no change
	Egress string // the module variable egress; "": no change
	// AddrLimit is true when the external IP per VM (IN_USE_ADDRESSES)
	// caps max_vms: a request for more addresses gives more parallel jobs.
	AddrLimit bool
	Changes   []string
}

// isDisk tells if the quota is the boot disk quota of the default job.
func isDisk(k QuotaKey) bool {
	switch k.ID {
	case "SSD-TOTAL-GB-per-project-region", "DISKS-TOTAL-GB-per-project-region", "HDB-TOTAL-GB-per-project-region":
		return true
	}
	return false
}

func isAddress(k QuotaKey) bool { return k.ID == "IN-USE-ADDRESSES-per-project-region" }

// Fit computes the first-run profile. It keeps the vCPU and VM limits,
// and it moves the address and disk limits out of the way:
//
//   - the external IP per VM (IN_USE_ADDRESSES) is the limit: with
//     keepEgress (the default of jobvm init --fit-quotas, or an egress of
//     the user), max_vms stays at the address limit (AddrLimit). Without
//     keepEgress (--fit-quotas=nat): egress nat (Cloud NAT; the runner VMs
//     get no external IP);
//   - the boot disk quota is the limit: a smaller default boot disk, at
//     least MinFitDiskGB, in steps of 5 GB;
//   - max_vms is the number of default jobs that then fit, at most the
//     peak. A job over max_vms waits in the queue; it does not fail.
func (r *QuotaReport) Fit(keepEgress bool) FitProfile {
	cfg := r.Need.Config
	disk := cfg.DiskGB
	if disk <= 0 {
		disk = DefaultDiskGB
	}
	p := FitProfile{Peak: cfg.PeakJobs}
	p.Before, _, _ = r.DefaultJobsFit()
	target := cfg.PeakJobs
	var addr, diskLine *QuotaLine
	for i := range r.Lines {
		l := &r.Lines[i]
		j, ok := l.lineJobs()
		switch {
		case !ok:
		case isAddress(l.Key):
			addr = l
		case isDisk(l.Key):
			diskLine = l
		default:
			target = min(target, j)
		}
	}
	if addr != nil {
		if j, _ := addr.lineJobs(); j < target && keepEgress {
			target = j
			p.AddrLimit = true
		} else if j < target {
			p.Egress = "nat"
			p.Changes = append(p.Changes, fmt.Sprintf("egress = \"nat\": %s %s holds %d VMs with an external IP; with Cloud NAT the runner VMs need no external IP", addr.Key, num(addr.Limit), j))
		}
	}
	jobs := target
	if diskLine != nil {
		own := diskLine.Peak - diskLine.PerVM*float64(diskLine.peakJobs)
		free := diskLine.Limit - own
		if j, _ := diskLine.lineJobs(); j < target && target > 0 {
			d := int(math.Floor(free/float64(target))) / 5 * 5
			d = min(max(d, MinFitDiskGB), disk)
			if d < disk {
				p.DiskGB = d
				p.Changes = append(p.Changes, fmt.Sprintf("disk_default_gb = %d: %s %s holds %d boot disks of %d GB, and %d of %d GB",
					d, diskLine.Key, num(diskLine.Limit), j, disk, int(math.Floor(free/float64(d))), d))
				disk = d
			}
			jobs = min(jobs, int(math.Floor(free/float64(disk))))
		}
	}
	p.MaxVMs = max(0, jobs)
	if p.AddrLimit && p.MaxVMs < target {
		p.AddrLimit = false // the disk limit is lower
	}
	switch {
	case p.MaxVMs >= p.Peak:
	case p.AddrLimit:
		p.Changes = append(p.Changes, fmt.Sprintf("max_vms = %d: %s %s holds %d VMs with an external IP; more jobs wait in the queue", p.MaxVMs, addr.Key, num(addr.Limit), p.MaxVMs))
	default:
		p.Changes = append(p.Changes, fmt.Sprintf("max_vms = %d: the vCPU, VM and disk limits hold %d parallel default jobs; more jobs wait in the queue", p.MaxVMs, p.MaxVMs))
	}
	return p
}
