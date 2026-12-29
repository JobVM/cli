// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

var t0 = time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)

func sec(s float64) time.Time { return t0.Add(time.Duration(s * float64(time.Second))) }

func TestTimeline(t *testing.T) {
	p := Points{Created: sec(0), Webhook: sec(3.1), Launch: sec(3.3), InsertDone: sec(15), Kernel: sec(18),
		Agent: sec(22.5), Registered: sec(26), Assigned: sec(25.5), Ended: sec(85), Deleted: sec(86.2)}
	tl := p.Timeline()
	if !tl.Complete() {
		t.Fatalf("missing %v", tl.Missing)
	}
	want := map[string]int64{PhaseGitHubWebhook: 3100, PhaseQueueTask: 200, PhaseVMInsert: 11700, PhaseVMProvision: 3000,
		PhaseGuestBoot: 4500, PhaseRunnerRegister: 3500, PhaseGitHubAssign: 0, PhaseJob: 59500, PhaseVMDelete: 1200}
	for k, v := range want {
		if tl.Phases[k] != v {
			t.Errorf("%s = %d, want %d", k, tl.Phases[k], v)
		}
	}
	// A warm pool VM booted long before the job: the provision phase is
	// not valid. Unknown points leave their phases out.
	p = Points{Created: sec(0), Webhook: sec(3), InsertDone: sec(100), Kernel: sec(10), Agent: sec(12)}
	tl = p.Timeline()
	if _, ok := tl.Phases[PhaseVMProvision]; ok {
		t.Error("a negative phase has a value")
	}
	if !slices.Equal(tl.Missing, []string{PhaseQueueTask, PhaseVMInsert, PhaseVMProvision, PhaseRunnerRegister,
		PhaseGitHubAssign, PhaseJob, PhaseVMDelete}) {
		t.Errorf("missing %v", tl.Missing)
	}
	if tl.Phases[PhaseGuestBoot] != 2000 || tl.Phases[PhaseGitHubWebhook] != 3000 {
		t.Errorf("phases %v", tl.Phases)
	}
	// A negative vm_provision (a pool VM) and unknown points are not a
	// clock fault.
	if len(tl.ClockSuspect) != 0 {
		t.Errorf("clock suspect %v", tl.ClockSuspect)
	}
	// A slow insert: GCE wrote the start time (30 s) after the guest
	// kernel started (18 s). The insert ends at the kernel start, no
	// phase is missing, and the sum stays the total.
	p = Points{Created: sec(0), Webhook: sec(3), Launch: sec(3.2), InsertDone: sec(30), Kernel: sec(18),
		Agent: sec(22), Registered: sec(26), Assigned: sec(27), Ended: sec(85), Deleted: sec(86)}
	tl = p.Timeline()
	if !tl.Complete() || tl.Phases[PhaseVMInsert] != 14800 || tl.Phases[PhaseVMProvision] != 0 {
		t.Errorf("a late start time: missing %v, phases %v", tl.Missing, tl.Phases)
	}
	var sum int64
	for _, ms := range tl.Phases {
		sum += ms
	}
	if sum != 86000 {
		t.Errorf("a late start time: the sum is %d ms, want 86000", sum)
	}
	// A VM that resumed for the job: its kernel started before the launch.
	p.Kernel = sec(1)
	if tl = p.Timeline(); !slices.Equal(tl.Missing, []string{PhaseVMProvision}) || tl.Phases[PhaseVMInsert] != 26800 {
		t.Errorf("a resumed VM: missing %v, phases %v", tl.Missing, tl.Phases)
	}
	// A guest clock 30 s behind: the agent starts before the kernel and
	// the runner registers before the agent. A phase of -1 s is skew.
	p = Points{Created: sec(0), Webhook: sec(3), Launch: sec(3.2), InsertDone: sec(15), Kernel: sec(18),
		Agent: sec(12), Registered: sec(26), Assigned: sec(25), Ended: sec(85), Deleted: sec(86)}
	tl = p.Timeline()
	if !slices.Equal(tl.ClockSuspect, []string{PhaseGuestBoot}) || !slices.Equal(tl.Missing, []string{PhaseGuestBoot}) {
		t.Errorf("clock suspect %v, missing %v", tl.ClockSuspect, tl.Missing)
	}
	if tl.Phases[PhaseGitHubAssign] != 0 {
		t.Errorf("github_assign %d, want 0 (skew)", tl.Phases[PhaseGitHubAssign])
	}
	// A swap: the VM points are of the VM of another job. github_webhook
	// has no value; the VM phases stay. The runner registered at 26 s,
	// before the job existed (created at 28 s): github_assign starts at
	// the creation.
	p = Points{Created: sec(28), Webhook: sec(3), Launch: sec(3.3), InsertDone: sec(15), Kernel: sec(18),
		Agent: sec(22.5), Registered: sec(26), Assigned: sec(30), Ended: sec(85), Deleted: sec(86), Swap: true}
	tl = p.Timeline()
	if !slices.Equal(tl.Missing, []string{PhaseGitHubWebhook}) || len(tl.ClockSuspect) != 0 {
		t.Errorf("swap: missing %v, clock suspect %v", tl.Missing, tl.ClockSuspect)
	}
	if tl.Phases[PhaseRunnerRegister] != 3500 || tl.Phases[PhaseGitHubAssign] != 2000 || tl.Phases[PhaseQueueTask] != 300 {
		t.Errorf("swap phases %v", tl.Phases)
	}
	p.Created = sec(1) // the job waited for the runner: from the registration
	if tl = p.Timeline(); tl.Phases[PhaseGitHubAssign] != 4000 {
		t.Errorf("swap github_assign %d, want 4000", tl.Phases[PhaseGitHubAssign])
	}
	if len(StartPhases) != 7 || StartPhases[6] != PhaseGitHubAssign {
		t.Errorf("start phases %v", StartPhases)
	}
}

// The job lost its first runner to another job. Its second VM came from
// a swap launch: the time up to the swap check is runner_swap, not
// github_webhook.
func TestTimelineRunnerSwap(t *testing.T) {
	base := time.Unix(1_800_000_000, 0)
	sec := func(s float64) time.Time { return base.Add(time.Duration(s * float64(time.Second))) }
	p := Points{Created: sec(0), Webhook: sec(111), RunnerSwap: sec(111), Launch: sec(112), InsertDone: sec(124), Kernel: sec(127),
		Agent: sec(131), Registered: sec(136), Assigned: sec(137), Ended: sec(197), Deleted: sec(199)}
	tl := p.Timeline()
	if _, ok := tl.Phases[PhaseGitHubWebhook]; ok || tl.Phases[PhaseRunnerSwap] != 111000 || tl.Phases[PhaseQueueTask] != 1000 || !tl.Complete() {
		t.Errorf("phases %v, missing %v", tl.Phases, tl.Missing)
	}
	var sum int64
	for _, ph := range ReportPhases[:8] {
		sum += tl.Phases[ph]
	}
	if sum != 137000 {
		t.Errorf("start phases %d ms, want 137000", sum)
	}
	// A third job on that VM: the swap was not its own.
	p.Swap, p.Created = true, sec(100)
	tl = p.Timeline()
	if _, ok := tl.Phases[PhaseRunnerSwap]; ok || !slices.Equal(tl.Missing, []string{PhaseGitHubWebhook}) || tl.Phases[PhaseQueueTask] != 1000 {
		t.Errorf("swap: phases %v, missing %v", tl.Phases, tl.Missing)
	}
	if len(Phases) != 9 || Phases[1] != PhaseQueueTask || len(ReportPhases) != 10 {
		t.Errorf("phases %v, report phases %v", Phases, ReportPhases)
	}
}

func TestParseGuest(t *testing.T) {
	g := ParseGuest(map[string]string{
		AttrTimeline: "kernel=1795428000000 agent=1795428004000 runner=x registered=1795428009000 job_start=12 bogus",
		AttrFacts:    "oom=3 enospc=99999999 disk_free_mb=120 disk_used_pct=150 net=2 ghfail=1 preempt=1 rc=1 done=1",
	})
	if g.Kernel.UnixMilli() != 1795428000000 || g.Agent.Sub(g.Kernel) != 4*time.Second || !g.RunnerStart.IsZero() ||
		g.Registered.IsZero() || !g.JobStart.IsZero() {
		t.Errorf("times %+v", g)
	}
	if g.OOMKills != 3 || g.ENOSPC != maxFact || g.DiskFreeMB != 120 || g.DiskUsedPct != 100 || g.NetErrors != 2 ||
		g.GitHubConnFails != 1 || !g.Preempt || g.RunnerRC != 1 || !g.Done {
		t.Errorf("facts %+v", g)
	}
	if !g.DiskFull() {
		t.Error("want disk full")
	}
	e := ParseGuest(nil)
	if e.DiskFreeMB != -1 || e.RunnerRC != -1 || e.DiskFull() || e.Done {
		t.Errorf("empty %+v", e)
	}
	if (Guest{DiskFreeMB: 5000, DiskUsedPct: 98}).DiskFull() {
		t.Error("98 % used with 5 GiB free is not full")
	}
}

// TestParseGuestClock: the chrony offset and state of the timeline
// (R-OB-4). A value out of range or a bad sync value is not known.
func TestParseGuestClock(t *testing.T) {
	cases := []struct {
		tl     string
		known  bool
		off    int64
		synced int64
	}{
		{"kernel=1 clock_offset_us=-1234 clock_sync=1", true, -1234, 1},
		{"clock_offset_us=250000 clock_sync=0", true, 250000, 0},
		{"clock_offset_us=12", true, 12, -1},
		{"clock_offset_us=12 clock_sync=7", true, 12, -1},
		{"clock_offset_us=999999999999999 clock_sync=1", false, 0, -1},
		{"clock_offset_us=x clock_sync=1", false, 0, -1},
		{"kernel=1", false, 0, -1},
	}
	for _, c := range cases {
		g := ParseGuest(map[string]string{AttrTimeline: c.tl})
		if g.ClockKnown != c.known || g.ClockOffsetUS != c.off || g.ClockSync != c.synced {
			t.Errorf("%q: known %v off %d sync %d, want %v %d %d", c.tl, g.ClockKnown, g.ClockOffsetUS, g.ClockSync, c.known, c.off, c.synced)
		}
	}
	if g := ParseGuest(nil); g.ClockKnown || g.ClockSync != -1 {
		t.Errorf("empty %+v", g)
	}
}

// TestParseGuestOverhead: the overhead of the JobVM units in the
// timeline (R-DI-2). A bad or out-of-range value is not known.
func TestParseGuestOverhead(t *testing.T) {
	cases := []struct {
		tl   string
		want Overhead
	}{
		{"kernel=1 jobvm_cpu_ms=1750 jobvm_mem_mb=120 jobvm_units=2", Overhead{Known: true, CPUMS: 1750, MemMB: 120, Units: 2}},
		{"jobvm_cpu_ms=0 jobvm_mem_mb=0 jobvm_units=1", Overhead{Known: true, Units: 1}},
		{"jobvm_cpu_ms=10 jobvm_mem_mb=5", Overhead{}},
		{"jobvm_cpu_ms=10 jobvm_mem_mb=5 jobvm_units=0", Overhead{}},
		{"jobvm_cpu_ms=10 jobvm_mem_mb=5 jobvm_units=65", Overhead{}},
		{"jobvm_cpu_ms=-1 jobvm_mem_mb=5 jobvm_units=1", Overhead{}},
		{"jobvm_cpu_ms=10 jobvm_mem_mb=2199023255553 jobvm_units=1", Overhead{}},
		{"kernel=1", Overhead{}},
	}
	for _, c := range cases {
		if g := ParseGuest(map[string]string{AttrTimeline: c.tl}); g.Overhead != c.want {
			t.Errorf("%q: %+v, want %+v", c.tl, g.Overhead, c.want)
		}
	}
}

// TestParseGuestCacheWrappers: the timeline keys of the actions/cache
// wrappers (R-CT-3). 1 is on, 0 is off by a label, 2 is not in place. A bad
// value is not in the map.
func TestParseGuestCacheWrappers(t *testing.T) {
	cases := []struct {
		tl   string
		want map[string]string
	}{
		{"kernel=1 tar_wrapper=1 zstdmt_wrapper=1 unzstd_wrapper=1", map[string]string{"tar_wrapper": "on", "zstdmt_wrapper": "on", "unzstd_wrapper": "on"}},
		{"tar_wrapper=0 zstdmt_wrapper=1 unzstd_wrapper=2", map[string]string{"tar_wrapper": "off", "zstdmt_wrapper": "on", "unzstd_wrapper": "none"}},
		{"tar_wrapper=3 zstdmt_wrapper=-1 unzstd_wrapper=x", nil},
		{"tar_wrapper=1", map[string]string{"tar_wrapper": "on"}},
		{"kernel=1", nil},
	}
	for _, c := range cases {
		if g := ParseGuest(map[string]string{AttrTimeline: c.tl}); !reflect.DeepEqual(g.CacheWrappers, c.want) {
			t.Errorf("%q: %v, want %v", c.tl, g.CacheWrappers, c.want)
		}
	}
}

func TestClassify(t *testing.T) {
	done := Guest{DiskFreeMB: 9000, Done: true}
	cases := []struct {
		name string
		in   Input
		want Class
	}{
		{"user failure", Input{Conclusion: "failure", HadRunner: true, Guest: done}, JobFault},
		{"timed out", Input{Conclusion: "timed_out", HadRunner: true, Guest: done}, JobFault},
		{"user cancel", Input{Conclusion: "cancelled", HadRunner: true, Guest: done}, Cancelled},
		{"cancel before a runner", Input{Conclusion: "cancelled", Waited: time.Minute}, Cancelled},
		{"no runner for a day", Input{Conclusion: "cancelled", Waited: 24 * time.Hour}, VMNeverStarted},
		{"no runner, failure", Input{Conclusion: "failure"}, VMNeverStarted},
		{"no runner, a boot failure signature", Input{Conclusion: "failure", BootFailure: true}, BootFailure},
		{"no runner for a day, a boot failure signature", Input{Conclusion: "cancelled", Waited: 24 * time.Hour, BootFailure: true}, BootFailure},
		{"user cancel wins over a boot failure", Input{Conclusion: "cancelled", Waited: time.Hour, BootFailure: true}, Cancelled},
		{"a runner took the job after a boot failure", Input{Conclusion: "failure", HadRunner: true, BootFailure: true, Guest: done}, JobFault},
		{"fail runner", Input{Conclusion: "failure", HadRunner: true, FailRunner: true, Preempted: true}, JobFault},
		{"preempted over oom", Input{Conclusion: "failure", HadRunner: true, Preempted: true, Guest: Guest{OOMKills: 1}}, Preempted},
		{"spot notice", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{Preempt: true}}, Preempted},
		{"cancel wins over a spot notice", Input{Conclusion: "cancelled", HadRunner: true, Guest: Guest{Preempt: true}}, Cancelled},
		{"cancel wins over a preemption", Input{Conclusion: "cancelled", HadRunner: true, Preempted: true}, Cancelled},
		{"cancel wins over max hours", Input{Conclusion: "cancelled", HadRunner: true, MaxHours: true}, Cancelled},
		{"cancel wins over a lost runner", Input{Conclusion: "cancelled", HadRunner: true, RunnerLost: true}, Cancelled},
		{"cancel wins over oom", Input{Conclusion: "cancelled", HadRunner: true, Guest: Guest{OOMKills: 1}}, Cancelled},
		{"cancel on a fail runner", Input{Conclusion: "cancelled", HadRunner: true, FailRunner: true}, JobFault},
		{"fail runner after a boot refusal", Input{Conclusion: "failure", HadRunner: true, FailRunner: true, BootFailure: true}, BootFailure},
		{"max hours", Input{Conclusion: "failure", HadRunner: true, MaxHours: true, RunnerLost: true}, MaxHours},
		{"runner lost", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true}, RunnerLost},
		{"runner crashed", Input{Conclusion: "failure", HadRunner: true, Guest: crashed(139)}, RunnerCrashed},
		{"runner crashed over runner lost", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashed(139)}, RunnerCrashed},
		{"runner ended with no code", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashed(0)}, RunnerCrashed},
		{"cancel wins over a runner crash", Input{Conclusion: "cancelled", HadRunner: true, Guest: crashed(139)}, Cancelled},
		{"preempted over a runner crash", Input{Conclusion: "failure", HadRunner: true, Preempted: true, Guest: crashed(137)}, Preempted},
		{"max hours over a runner crash", Input{Conclusion: "failure", HadRunner: true, MaxHours: true, Guest: crashed(1)}, MaxHours},
		{"fail runner over a runner crash", Input{Conclusion: "failure", HadRunner: true, FailRunner: true, Guest: crashed(1)}, JobFault},
		{"the kernel killed the runner (full VM)", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: Guest{DiskFreeMB: 9000, Done: true, RunnerCrashed: true, RunnerCrashCode: 137, OOMKills: 1, OOMLog: true, OOMFull: 1}}, OOMKill},
		{"a full disk and exit code 1", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashedWith(1, func(g *Guest) { g.ENOSPC = 2 })}, DiskFull},
		{"a full disk and exit code 134", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashedWith(134, func(g *Guest) { g.DiskFreeMB = 3 })}, DiskFull},
		{"a full disk and a kill signal", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashedWith(137, func(g *Guest) { g.ENOSPC = 2 })}, RunnerCrashed},
		{"a full disk and no exit code", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashedWith(0, func(g *Guest) { g.DiskUsedPct = 100 })}, DiskFull},
		{"a full disk and exit code 139", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashedWith(139, func(g *Guest) { g.ENOSPC = 2 })}, RunnerCrashed},
		{"a full memory and exit code 1", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashedWith(1, vmFull)}, OOMKill},
		{"a full memory and exit code 134", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashedWith(134, vmFull)}, OOMKill},
		{"a kill at a container limit and exit code 134", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashedWith(134, func(g *Guest) { g.OOMKills, g.OOMLog = 1, true })}, RunnerCrashed},
		{"net errors and exit code 1", Input{Conclusion: "failure", HadRunner: true, RunnerLost: true, Guest: crashedWith(1, func(g *Guest) { g.NetErrors = 4 })}, RunnerCrashed},
		{"a full memory and exit code 139", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: 9000, Done: true, RunnerCrashed: true, RunnerCrashCode: 139, OOMKills: 1, OOMLog: true, OOMFull: 1}}, RunnerCrashed},
		{"oom at a container limit", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: -1, OOMKills: 1, OOMLog: true}}, JobFault},
		{"oom at a container limit, then no disk", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{OOMKills: 1, ENOSPC: 1, OOMLog: true}}, DiskFull},
		{"oom on a full VM", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{OOMKills: 1, OOMLog: true, OOMFull: 1}}, OOMKill},
		{"oom with free memory, no kernel count", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{OOMKills: 1, Usage: Usage{MemMaxMB: 891, MemTotalMB: 7911}}}, OOMKill},
		{"oom", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{OOMKills: 2, ENOSPC: 1}}, OOMKill},
		{"disk", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: 3, DiskUsedPct: 100}}, DiskFull},
		{"network", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: -1, NetErrors: 1}}, NetworkGitHub},
		{"one failed connect", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: -1, GitHubConnFails: 1}}, JobFault},
		{"many failed connects", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: -1, GitHubConnFails: 5}}, NetworkGitHub},
		{"many failed connects, a test failed", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: -1, GitHubConnFails: 5,
			Err: ErrSig{Sig: "0123456789abcdef", Shape: "AssertionError: expected <n> to equal <n>"}}}, JobFault},
		{"many failed connects, a test timeout", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: -1, GitHubConnFails: 5,
			Err: ErrSig{Sig: "0123456789abcdef", Shape: "Error: Test timeout of <dur> exceeded."}}}, JobFault},
		{"many failed connects, an exit code", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: -1, GitHubConnFails: 5,
			Err: ErrSig{Sig: "0123456789abcdef", Shape: "Process completed with exit code <n>."}}}, JobFault},
		{"many failed connects, git", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: -1, GitHubConnFails: 5,
			Err: ErrSig{Sig: "0123456789abcdef", Shape: "fatal: unable to access <s>: Failed to connect to <w> port <n>"}}}, NetworkGitHub},
		{"network errors of the runner", Input{Conclusion: "failure", HadRunner: true, Guest: Guest{DiskFreeMB: -1, NetErrors: 1,
			Err: ErrSig{Sig: "0123456789abcdef", Shape: "Process completed with exit code <n>."}}}, NetworkGitHub},
	}
	for _, c := range cases {
		if got := Classify(c.in); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	for _, c := range []string{"success", "skipped", "neutral", ""} {
		if Failed(c) {
			t.Errorf("Failed(%q)", c)
		}
	}
}

// TestClassesAreReasons checks that each class is a reason of
// job.failure, in the same order, and that the infra flag is right.
func TestClassesAreReasons(t *testing.T) {
	var reasons []events.Reason
	for _, s := range events.Catalog {
		if s.Name == events.JobFailure {
			reasons = s.Reasons
		}
	}
	var classes []events.Reason
	for _, c := range Classes {
		classes = append(classes, events.Reason(c))
	}
	if !slices.Equal(reasons, classes) {
		t.Errorf("catalog %v, classes %v", reasons, classes)
	}
	infra := 0
	for _, c := range Classes {
		if c.Infra() {
			infra++
		}
	}
	if infra != 9 || JobFault.Infra() || Cancelled.Infra() || Class("other").Infra() {
		t.Errorf("infra classes: %d", infra)
	}
}

func TestSummarize(t *testing.T) {
	var rs []events.Record
	for i := range 20 {
		d := map[string]any{DetailPhases: map[string]any{PhaseVMInsert: float64(10000 + i*100), PhaseGuestBoot: float64(4000)}}
		reason := "complete"
		if i%5 == 0 {
			reason = "partial"
		}
		rs = append(rs, events.Record{Event: string(events.JobTimeline), Reason: reason, Details: d})
	}
	// A record as the log reader gives it back (JSON numbers). The job had
	// no runner: its phase job, from an older release, is no job time.
	var d map[string]any
	_ = json.Unmarshal([]byte(`{"phases_ms":{"job":60000,"bad":-5}}`), &d)
	rs = append(rs, events.Record{Event: string(events.JobTimeline), Reason: "no_runner", Details: d})
	// A skipped job ("if: false") did not run: not in the job count.
	rs = append(rs, events.Record{Event: string(events.JobTimeline), Reason: "skipped"})
	rs = append(rs,
		events.Record{Event: string(events.JobFailure), Reason: "oom_kill"},
		events.Record{Event: string(events.JobFailure), Reason: "job"},
		events.Record{Event: string(events.JobFailure), Reason: "job"},
		events.Record{Event: string(events.JobFailure), Reason: "preempted"},
		events.Record{Event: string(events.JobFailure), Reason: "other"},
		events.Record{Event: string(events.VMDeleted), Reason: "job_done"})
	rep := Summarize(rs)
	if rep.Jobs != 21 || rep.Complete != 16 {
		t.Errorf("jobs %d, complete %d", rep.Jobs, rep.Complete)
	}
	if len(rep.Phases) != 2 || rep.Phases[0].Phase != PhaseVMInsert || rep.Phases[0].P50MS != 10900 || rep.Phases[0].P95MS != 11800 ||
		rep.Phases[1].Phase != PhaseGuestBoot {
		t.Errorf("phases %+v", rep.Phases)
	}
	if rep.InfraFailures != 2 || rep.InfraRate != 2.0/21 {
		t.Errorf("infra %d rate %v", rep.InfraFailures, rep.InfraRate)
	}
	var names []string
	for _, f := range rep.Failures {
		names = append(names, f.Class)
	}
	if strings.Join(names, ",") != "preempted,oom_kill,job,other" {
		t.Errorf("order %v", names)
	}
	if Quantile(nil, 0.5) != 0 || Quantile([]int64{7}, 0.95) != 7 {
		t.Error("quantile edge cases")
	}
}

// TestDocsNamePhasesAndClasses checks that docs/start-time.md names each
// phase and each class.
func TestDocsNamePhasesAndClasses(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../docs/start-time.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range Phases {
		if !strings.Contains(string(b), "`"+p+"`") {
			t.Errorf("docs/start-time.md does not name the phase %s", p)
		}
	}
	for _, c := range Classes {
		if !strings.Contains(string(b), "`"+string(c)+"`") {
			t.Errorf("docs/start-time.md does not name the class %s", c)
		}
	}
}

// sourceRepo reports a test run in the JobVM source repository. The
// public CLI mirror jobvm/cli (scripts/cli-release.sh) has the Go
// packages only, without the Terraform module, the docs and the VERSION
// file of the source repository.
func sourceRepo() bool {
	_, err := os.Stat("../../../controller/go.mod")
	return err == nil
}

// needSourceRepo skips a test that reads files of the source repository
// when it runs in the CLI mirror. In the source repository a missing
// file still fails the test.
func needSourceRepo(t *testing.T) {
	t.Helper()
	if !sourceRepo() {
		t.Skip("not in the JobVM source repository (the CLI mirror has no Terraform module and docs)")
	}
}

// TestParseOOMFull: the kills on a full VM in the facts.
func TestParseOOMFull(t *testing.T) {
	for facts, want := range map[string]struct {
		full int64
		log  bool
	}{
		"oom=1 oom_full=0 done=1":  {0, true},
		"oom=3 oom_full=2 done=1":  {2, true},
		"oom=1 done=1":             {}, // an older agent, or a log that is not complete
		"oom=1 oom_full=-1 done=1": {},
	} {
		if g := ParseGuest(map[string]string{AttrFacts: facts}); g.OOMFull != want.full || g.OOMLog != want.log {
			t.Errorf("%s: %d %v, want %+v", facts, g.OOMFull, g.OOMLog, want)
		}
	}
}

func crashed(code int64) Guest {
	return Guest{DiskFreeMB: 9000, Done: true, RunnerCrashed: true, RunnerCrashCode: code}
}

// The key runner_crash of jobvm/facts. Job code can write the key: a value
// that no exit code has is not a sign.
func TestParseRunnerCrash(t *testing.T) {
	for facts, want := range map[string]Guest{
		"job=1 rc=0 runner_crash=139 done=1": {RunnerCrashed: true, RunnerCrashCode: 139},
		"job=1 rc=0 runner_crash=0 done=1":   {RunnerCrashed: true},
		"job=1 rc=0 done=1":                  {}, // an older agent
		"runner_crash=256 done=1":            {},
		"runner_crash=-1 done=1":             {},
		"runner_crash=x done=1":              {},
	} {
		g := ParseGuest(map[string]string{AttrFacts: facts})
		if g.RunnerCrashed != want.RunnerCrashed || g.RunnerCrashCode != want.RunnerCrashCode || !g.Done {
			t.Errorf("%q: %+v", facts, g)
		}
	}
}

func crashedWith(code int64, f func(*Guest)) Guest {
	g := crashed(code)
	f(&g)
	return g
}

func vmFull(g *Guest) { g.OOMKills, g.OOMFull, g.OOMLog = 1, 1, true }
