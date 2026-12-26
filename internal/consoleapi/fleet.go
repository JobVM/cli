// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/plural"
)

// FleetSpec is the use of the places now.
var FleetSpec = Spec{Name: "fleet", Scope: ScopeRead, Out: Fleet{},
	Description: "The use of max_vms now, the jobs that wait for a place, the VMs of the jobs, the warm pools, and the runs-on line of each fleet and preset.",
	Params: []Param{
		{Name: "repo", Type: String, Description: "only the VMs of these repositories: owner/name, or a part of it"},
		{Name: "limit", Type: Integer, Min: 1, Max: 200, Default: "100", Description: "at most this number of VMs"},
		{Name: "offset", Type: Integer, Min: 0, Max: 5000, Default: "0", Description: "leave out this number of VMs first"},
	}}

// FleetWait is one job that waits for a place.
type FleetWait struct {
	Job   int64     `json:"job_id,omitempty"` // 0: not known
	Fleet string    `json:"fleet,omitempty"`
	Since time.Time `json:"since"`
}

// Text names the job and its fleet: "job 77, fleet release". "": both are not
// known.
func (w FleetWait) Text() string {
	var out []string
	if w.Job != 0 {
		out = append(out, "job "+strconv.FormatInt(w.Job, 10))
	}
	if w.Fleet != "" {
		out = append(out, "fleet "+w.Fleet)
	}
	return strings.Join(out, ", ")
}

// Fleet is the result of the feature fleet. The texts of jobs and repositories
// in it are not trusted.
type Fleet struct {
	Read
	// Error tells that the VM list is not known. Then Install, Fleets, VMs
	// and Pools have no data: 0 is not "no VM". Errors has it for a client.
	Error string `json:"-"`
	Next  string `json:"next_step,omitempty"` // what to do about an error, or about a full install
	Held  string `json:"held,omitempty"`      // the operator mode when it holds new jobs
	// Install is the use of max_vms. Nil: not known.
	Install *FleetLimit `json:"install"`
	VCPUs   *FleetVCPUs `json:"vcpus,omitempty"` // only with max_vcpus
	// Quota is the number of jobs that the quotas of Google hold. Nil: not known.
	Quota    *QuotaFit    `json:"quota,omitempty"`
	Fleets   []FleetLimit `json:"fleets"`
	Waiting  *int         `json:"jobs_waiting"` // jobs that wait for a place; null: not known
	Oldest   *FleetWait   `json:"longest_wait,omitempty"`
	WaitErr  string       `json:"-"`
	NamesErr string       `json:"-"`   // some job names can be missing
	Partial  string       `json:"-"`   // the zones that did not answer; Errors has them for a client
	VMs      []FleetRow   `json:"vms"` // the VMs of jobs, the oldest first
	// VMsTotal are the VMs that match, before limit and offset.
	VMsTotal int         `json:"vms_total"`
	Offset   int         `json:"offset"`
	Pools    []FleetPool `json:"warm_pools"`
	Labels   FleetLabels `json:"labels"`
}

// FleetRow is one VM of a job.
type FleetRow struct {
	Name     string    `json:"name,omitempty"`
	Repo     string    `json:"repo,omitempty"`
	Workflow string    `json:"workflow,omitempty"`
	Job      string    `json:"job,omitempty"`
	JobID    string    `json:"job_id,omitempty"`
	Fleet    string    `json:"fleet,omitempty"`
	Zone     string    `json:"zone"`
	Type     string    `json:"machine_type"`
	Price    string    `json:"provisioning"` // "spot" or "on-demand"
	State    string    `json:"state"`        // "Starts", "Runs" or "Stopped"
	Note     string    `json:"note,omitempty"`
	Created  time.Time `json:"created"`
	Uses     bool      `json:"uses_place"`
	// Hidden: the exclude list has the repository, or can have it.
	Hidden bool `json:"repository_not_shown,omitempty"`
}

// Mark is the style class of the state.
func (r FleetRow) Mark() string {
	if r.State == "Runs" {
		return "pass"
	}
	return "skip"
}

// FleetLimit is the use of one limit: the install or one fleet.
type FleetLimit struct {
	Name    string `json:"name,omitempty"`
	VMs     int    `json:"vms"`          // VMs and starts that use a place
	Max     int    `json:"max_vms"`      // 0: no limit
	Waiting *int   `json:"jobs_waiting"` // null: not known, or the fleet has no limit
	Full    bool   `json:"full"`
}

// QuotaFirst tells that the quotas of Google hold fewer jobs than max_vms.
func (f Fleet) QuotaFirst() bool {
	return f.Quota != nil && f.Install != nil && (f.Install.Max == 0 || f.Quota.Jobs < f.Install.Max)
}

// Text is the limit in words.
func (q QuotaFit) Text() string {
	if q.Jobs == 0 {
		return "No job fits in your Google quotas."
	}
	return "About " + plural.N(q.Jobs, "job", "jobs") + " can run at the same time."
}

// Why names the quota.
func (q QuotaFit) Why() string {
	return "Your Google quota for " + q.Limit + " is the limit (for jobs of the default size)."
}

// FleetVCPUs is the use of max_vcpus, from the names of the machine types.
type FleetVCPUs struct {
	Used    int `json:"used_about"`
	Max     int `json:"max_vcpus"`
	Unknown int `json:"vms_not_counted,omitempty"`
}

// Percent is the part of the limit in use, for the bar.
func (f FleetLimit) Percent() int {
	if f.Max == 0 {
		return 0
	}
	return min(100, 100*f.VMs/f.Max)
}

// Free is the count of free places.
func (f FleetLimit) Free() int { return max(0, f.Max-f.VMs) }

// FleetPool is one warm pool.
type FleetPool struct {
	Name    string    `json:"name"`
	Label   string    `json:"runs_on,omitempty"`
	Mode    string    `json:"mode"`
	Price   string    `json:"provisioning"`
	Want    int       `json:"size_now"`
	Upper   bool      `json:"size_is_limit,omitempty"` // the size can be less: a forecast or a cost limit
	Ready   int       `json:"ready"`
	Prepare int       `json:"in_preparation"`
	Zones   string    `json:"zones,omitempty"`
	Oldest  time.Time `json:"oldest_vm,omitzero"`
	Gone    bool      `json:"not_in_settings,omitempty"`
}

// FleetLabels are the texts for runs-on.
type FleetLabels struct {
	Examples []string     `json:"examples"`
	Own      []FleetLabel `json:"fleets_and_presets"`
	Builtin  []FleetLabel `json:"default_presets"`
	Plain    []string     `json:"plain_labels,omitempty"`
}

// FleetLabel is one preset or fleet with the text for a workflow file.
type FleetLabel struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"` // "fleet" or "preset"
	RunsOn string `json:"runs_on"`
	Spec   string `json:"spec,omitempty"`
	Locked string `json:"locked,omitempty"`
	Repos  string `json:"allowed_repos,omitempty"`
	Max    int    `json:"max_vms,omitempty"`
}
