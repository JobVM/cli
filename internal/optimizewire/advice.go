// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/textcut"
)

// Advice is a finding for a person who does not know the rules: what is
// wrong, what it does to the jobs, and what to do. It comes from the finding
// (AdviceOf), so the store does not have it. The console, the CLI and the MCP
// tools show the same advice.
type Advice struct {
	Headline string   `json:"headline"`
	Where    string   `json:"where"`  // the repository, the workflow and the job
	Effect   string   `json:"effect"` // what the problem does
	Steps    []string `json:"steps"`
	// Fixed: the steps are texts of this file. Other steps come from the rule,
	// and they can have a name from a repository: never offer to copy them.
	Fixed bool `json:"-"`
	// Error is the error line of the failed jobs. It has only words of a
	// fixed list and placeholders.
	Error string `json:"error,omitempty"`
	// Jobs is the filter for the jobs with this problem. The page Jobs,
	// "jobvm jobs" and the tool list_jobs have the same parameters.
	Jobs map[string]string `json:"jobs,omitempty"`
	// Small: the saving in 30 days is known, and it is under SmallUSD and
	// under SmallMinutes.
	Small bool `json:"small,omitempty"`
}

// The limits of a small finding, for 30 days.
const (
	SmallUSD     = 0.05
	SmallMinutes = 10
)

// Small tells that the saving is known and too small to act on. A saving
// that is not measured is not small: nobody knows it.
func (s Saving) Small() bool {
	return s.Basis != "" && s.Basis != "no_data" && s.CO2eG30d == 0 && s.USD30d < SmallUSD && s.Minutes30d < SmallMinutes
}

// kindAdvice is the advice of one kind of finding.
type kindAdvice struct {
	head   func(f Finding) string // nil: the title of the finding
	effect string
	steps  []string // nil: the sentences of the change
	key    string   // the word before the key of the scope; "": the headline has it, or it is an internal name
	jobs   func(f Finding) map[string]string
}

// say makes a headline with the evidence name of the finding. Without this
// evidence, the headline is the title.
func say(name, format string) func(Finding) string {
	return func(f Finding) string {
		for _, e := range f.Evidence {
			if e.Name == name {
				return fmt.Sprintf(format, e.Value)
			}
		}
		return f.Title
	}
}

// evidence is a value of the evidence; 0: it is not there.
func evidence(f Finding, name string) float64 {
	for _, e := range f.Evidence {
		if e.Name == name {
			return e.Value
		}
	}
	return 0
}

func text(s string) func(Finding) string { return func(Finding) string { return s } }

// words replaces internal names in the title.
func words(oldnew ...string) func(Finding) string {
	r := strings.NewReplacer(oldnew...)
	return func(f Finding) string { return r.Replace(f.Title) }
}

// failedJobs is the filter for the failed jobs in the scope of a finding, in
// the last 7 days (the longest period of the page Jobs).
func failedJobs(f Finding) map[string]string {
	m := map[string]string{"view": "failed", "days": "7"}
	for k, v := range map[string]string{"repo": f.Scope.Repo, "workflow": f.Scope.Workflow, "q": f.Scope.Job} {
		// The scope can have the file of the workflow and not its name.
		if v != "" && !(k == "workflow" && strings.Contains(v, "/")) {
			m[k] = v
		}
	}
	return m
}

func failedWith(class string) func(Finding) map[string]string {
	return func(f Finding) map[string]string {
		m := failedJobs(f)
		m["class"] = class
		return m
	}
}

var (
	errorSigRE = regexp.MustCompile(`^error:([0-9a-f]{16})$`)
	// shapeRE finds the error line in the detail of the rule same_error.
	shapeRE = regexp.MustCompile(`normalized: ("(?:[^"\\]|\\.)*")\)`)
)

func sameErrorJobs(f Finding) map[string]string {
	m := errorSigRE.FindStringSubmatch(f.Scope.Key)
	if m == nil {
		return nil
	}
	js := failedJobs(f)
	js["error"] = m[1]
	return js
}

// The effects that more than one kind has.
const (
	paysTooMuch  = "You pay for a part of the VM that the job does not use."
	cacheNoHelp  = "The job uses time for the cache and gets little or no help from it."
	longer       = "The jobs take longer, so the VMs cost more."
	waits        = "The jobs start later. This costs time, and no money."
	networkSlow  = "Downloads and calls to other services take longer, or a job fails."
	noJobCost    = "You pay for these VMs, and they did no work."
	securityRisk = "This is a security risk."
	newDomain    = "A step contacted a domain that this workflow did not use before. This is often a new dependency."
)

// kinds has the advice for each kind of the rules. TestEachKindHasAdvice
// finds a new kind that is not here.
var kinds = map[string]kindAdvice{
	// rightsize, job_memory, disk_size, disk_limit, disk_pressure
	"downsize":          {effect: paysTooMuch},
	"cpu_bound":         {effect: "The CPU is the limit, so more vCPUs can make the job faster."},
	"memory_full":       {effect: "The job can fail when it needs a little more memory."},
	"memory_near_limit": {effect: "The job can fail when it needs a little more memory.", jobs: failedWith("oom_kill")},
	"memory_far_below":  {effect: paysTooMuch},
	"disk_near_full":    {effect: "The job fails when its disk is full.", jobs: failedWith("disk_full")},
	"disk_throttled":    {effect: "The disk is the limit, so the job takes longer."},
	"io_wait":           {effect: "The CPU waits while the job reads or writes files."},
	// cache_health, cache_facts, cache_dead_weight, cache_not_used
	"key_churn":         {effect: "Most runs do not find their cache, and they save a new one.", key: "cache"},
	"no_restore_keys":   {effect: "A run with a new key starts with no cache.", key: "cache"},
	"slow_restore":      {effect: cacheNoHelp, key: "cache"},
	"save_unchanged":    {effect: "The job uses time to save files that the cache has already.", key: "cache"},
	"never_hit":         {effect: cacheNoHelp, key: "cache"},
	"duplicate_content": {effect: "The jobs save the same files more than once.", key: "cache"},
	"save_refused":      {effect: "The next run does not find the cache of this run.", key: "cache"},
	"cache_errors": {effect: "The next run can miss its cache.", key: "cache", steps: []string{
		"Open the event log, event cache.op, and read the reason of each error.",
		"Check which branch writes the cache, and check the cache key."}},
	"low_hit_rate":   {effect: "Many runs do not find their cache, so they do the work again.", key: "cache"},
	"cache_not_used": {effect: cacheNoHelp},
	"cache_dead_weight": {effect: "Each run downloads files that no step reads.", steps: []string{
		"Remove the folder that no step reads from the path of the cache.",
		"If another job needs the folder, put it in a separate cache."}},
	// regression, step_regression, slow_test, build_records
	"job_time":      {effect: longer},
	"step_time":     {effect: longer, steps: []string{"Look at the commits between the last fast run and the first slow run.", "Check what changed for this step: the step, its dependencies or the build settings.", "Fix the cause, or revert the commit."}},
	"slow_test":     {effect: longer},
	"slow_unit":     {effect: "The build waits for this one part."},
	"low_cache_hit": {effect: "The build makes parts again that it made before."},
	// queue_time, launch_hold
	"capacity": {effect: waits, steps: []string{
		"Allow more machine families, for example with the label family=c3d+n2d+c4d.",
		"Add zones or overflow regions, or use the label optimize=availability.",
		"If a quota is full, ask Google for more: jobvm quota plan",
		"To start at once, use a warm pool: its VMs exist before the job comes."}},
	"launch_wait": {effect: waits, steps: []string{
		"Look at the evidence: it has a count for each limit that held jobs.",
		"If the cost is acceptable, raise the limit of the VMs or the spend limit."}},
	"runner_swap": {effect: waits, steps: []string{
		"This is normal when many jobs come at the same time.",
		"If the wait is too long, raise the limit of the VMs.",
		"Or give the workflows different labels: a job then takes only its own runner."}},
	"boot": {effect: waits},
	"github": {effect: waits, steps: []string{
		"GitHub causes this wait.",
		"Check the connection to GitHub: jobvm doctor --stage github"}},
	"launch_hold": {effect: waits, key: "labels", head: words("the max_vms cap", "the limit of the VMs (max_vms)", "the max_vcpus cap", "the limit of the vCPUs (max_vcpus)",
		"a fleet cap", "the VM limit of a fleet", "the license runner cap", "the runner limit of the license", "the launch brake", "the launch brake: new VMs got no jobs",
		"the matrix max-parallel", "the limit max-parallel of their matrix", "the operator mode", "the end of a pause", "zone capacity", "a free machine in Google Cloud", "failed launches", "a new try: the first launch failed")},
	// spot_preemption, spot_zone
	"preempted": {effect: "A stopped job starts again, so it takes longer and costs more."},
	"zone":      {effect: "A long job in this zone often starts again."},
	// idle_waste
	"no_runner": {head: say("vms", "%.0f VMs started and got no job"), effect: noJobCost, steps: []string{
		"Look for a second set of runners with the same labels: it can take the jobs.",
		"Look for workflows that cancel many jobs before they start."}},
	"runner_idle": {head: say("vms", "%.0f VMs waited and got no job"), effect: noJobCost, steps: []string{
		"Set a shorter time for idle_limit in main.tf (the Terraform module): a VM without a job then stops earlier. To see its value now: jobvm settings",
		"If this install has a warm pool, make it smaller."}},
	"max_age": {head: say("vms", "%.0f VMs ran until their maximum age"), effect: "A job that hangs keeps its VM for hours, and you pay for it.", steps: []string{
		"Look for jobs that hang: they run much longer than usual.",
		"Set a shorter time limit for these jobs, with timeout-minutes or the label max-hours."}},
	"runner_hung": {head: say("vms", "%.0f VMs stopped because the runner did not answer"), effect: noJobCost, steps: []string{
		"Open the event log, event vm.deleted, to see these VMs and their jobs.",
		"If it is the same job each time, look at its use of memory and CPU."}},
	// docker_cache, compiler_cache
	"no_layer_cache": {effect: "Each run builds all layers of the image again."},
	"sccache":        {head: text("The Rust build has no compiler cache"), effect: "Each run compiles all files again."},
	"ccache":         {head: text("The C or C++ build has no compiler cache"), effect: "Each run compiles all files again."},
	// egress, nat_ports, egress_baseline
	"nat_wait":            {head: words("The runner register phase takes", "The registration of the runner at GitHub takes"), effect: waits},
	"dns_slow":            {head: text("The lookups of host names are slow"), effect: networkSlow},
	"dns_failures":        {head: text("Lookups of host names fail"), effect: networkSlow},
	"tcp_connect_slow":    {head: text("New network connections are slow"), effect: networkSlow},
	"tcp_failures":        {head: text("Network connections fail"), effect: networkSlow},
	"tcp_retransmits":     {head: text("The network loses packets"), effect: networkSlow},
	"nat_port_exhaustion": {effect: "New connections of the jobs wait or fail."},
	"new_domain": {head: words("New egress destination (no-dns)", "A workflow connects to IP addresses without a domain name", "New egress destination ", "A workflow connects to a new domain: "), effect: newDomain, steps: []string{
		"Open an example job and find the step that makes the connection.",
		"If you know the domain, for example from a new dependency: dismiss this finding, or add the domain to the allow list (Terraform egress_baseline).",
		"If you do not know the domain, stop the workflow and look at its last changes. It can be an attack."}},
	// flaky, flaky_test, same_error
	"flaky": {effect: "Developers wait for the second run, and you pay twice.", jobs: failedJobs, steps: []string{
		"Open the failed jobs and find the step or the test that fails.",
		"Fix it, or put the test in quarantine.",
		"Do not add a retry in the step: it hides the failure, and the cost stays."}},
	"flaky_test": {effect: "A good change can fail, and developers start the run again.", jobs: failedJobs},
	"same_error": {head: say("jobs", "%.0f jobs failed with the same error"), effect: "The time of these jobs is lost, and developers wait for a new run.", jobs: sameErrorJobs},
	// the other rules
	"coding_agent_cost":  {effect: "A new push of an agent makes the old run useless, and you pay for both.", steps: []string{"Add a concurrency group with cancel-in-progress for the branches of the agents.", "Run a smaller workflow for the pushes of agents, for example without the full matrix."}},
	"unpinned_action":    {effect: "The owner of an action can change its code, and your jobs then run the new code."},
	"vulnerable_package": {effect: securityRisk},
	"unused_permissions": {effect: "If an attacker controls a job, the job can do more than it needs."},
	"docs_only":          {effect: "You pay for tests that cannot find a problem in these changes."},
	"short_jobs":         {effect: "Each job pays for the start and the stop of its own VM."},
	"region":             {effect: "The electricity of the other region makes less CO2. This is an estimate."},
}

// HasAdvice tells that this version knows the kind.
func HasAdvice(kind string) bool { _, ok := kinds[kind]; return ok }

// AdviceOf makes the advice of a finding. A kind of a newer controller gets
// its title and its change.
func AdviceOf(f Finding) *Advice {
	k := kinds[f.Kind]
	a := &Advice{Headline: f.Title, Where: where(f.Scope, k.key), Effect: k.effect, Steps: k.steps, Fixed: len(k.steps) > 0, Small: f.Saving.Small()}
	if k.head != nil {
		a.Headline = k.head(f)
	}
	if k.jobs != nil {
		a.Jobs = k.jobs(f)
	}
	switch {
	case f.Kind == "key_churn" && evidence(f, "hit_rate_pct") >= 50:
		// The rate has the partial hits.
		a.Effect = "Many runs start with an older cache, and they save a new one."
	}
	switch {
	case f.Kind == "same_error":
		if m := shapeRE.FindStringSubmatch(f.Detail); m != nil {
			a.Error, _ = strconv.Unquote(m[1])
		}
		a.Steps = []string{"Open the failed jobs with this error, and read the log of one job.", "Fix the cause. One fix can help all these jobs.", "If a test fails only at times, fix the test or put it in quarantine."}
		if f.Confidence == Low {
			// The line does not name a cause (rule same_error).
			a.Steps[0] = "Open the failed jobs with this error, and read the lines above the error in the logs of some jobs."
			a.Steps[1] = "This line does not tell the cause, so the jobs can have different causes. Fix each one."
		}
	case f.Kind == "cache_dead_weight" && f.Change.From != "", len(a.Steps) == 0:
		a.Steps, a.Fixed = textcut.Sentences(f.Change.Text), false
	}
	return a
}

// where is the place of a finding without internal names.
func where(s Scope, key string) string {
	k := strings.TrimPrefix(s.Key, "cache:")
	s.Key = ""
	out := s.String()
	if out == "install" {
		out = "The whole install"
	}
	if key != "" && k != "" {
		out += ", " + key + " " + k
	}
	return out
}
