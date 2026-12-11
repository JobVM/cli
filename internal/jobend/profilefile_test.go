// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestProfileFolders(t *testing.T) {
	launch := time.Date(2026, 11, 26, 23, 59, 50, 0, time.FixedZone("x", 3600))
	got := ProfileFolders("gs://b-profiles/jobs/", "jobvm-123", launch)
	want := []string{"gs://b-profiles/jobs/2026-11-26/jobvm-123", "gs://b-profiles/jobs/2026-11-27/jobvm-123"}
	if !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	for _, c := range []struct {
		url, vm string
		at      time.Time
	}{{"", "vm", launch}, {"https://x", "vm", launch}, {"gs://b/jobs", "", launch}, {"gs://b/jobs", "a/b", launch}, {"gs://b/jobs", "vm", time.Time{}}} {
		if got := ProfileFolders(c.url, c.vm, c.at); got != nil {
			t.Errorf("%+v: %v", c, got)
		}
	}
	// A folder of the guest is trusted only when the rule gives it.
	if !InProfileFolders(want[1], "gs://b-profiles/jobs", "jobvm-123", launch) ||
		InProfileFolders("gs://other/jobs/2026-11-26/jobvm-123", "gs://b-profiles/jobs", "jobvm-123", launch) ||
		InProfileFolders("gs://b-profiles/jobs/2026-11-25/jobvm-123", "gs://b-profiles/jobs", "jobvm-123", launch) {
		t.Error("InProfileFolders")
	}
}

// bigProfile is a full report of the size of the largest profile.json of
// the 40 real jobs of 2026-11-27 (27,090 bytes): 15 steps, 20 top
// functions, 10 flow domains, 30 action refs, 3 build tools.
func bigProfile() Profile {
	frames := func(n int, wait string) []ProfileFrame {
		var out []ProfileFrame
		for i := 0; i < n; i++ {
			out = append(out, ProfileFrame{Fn: fmt.Sprintf("github.com/example/project/internal/pkg%d.(*Server).handleRequest%d", i%7, i),
				Mod: "app", Lang: "go", Wait: wait, MS: int64(1000 - i)})
		}
		return out
	}
	cg := func() *ProfileCgUsage {
		return &ProfileCgUsage{PeakMB: 3000, PeakSrc: "reset", AnonMB: 1200, FileMB: 1800, KernMB: 40, Refault: 12, PgScan: 3000,
			PgSteal: 2000, CPUMS: 45000, UserMS: 40000, SysMS: 5000, RdB: 1 << 30, WrB: 1 << 29, RdOps: 4000, WrOps: 3000,
			StallMS: map[string]int64{"cpu_some": 1234, "mem_some": 12, "io_some": 2345, "io_full": 300}}
	}
	p := Profile{V: 1, Parts: ProfileParts,
		CPU:    &ProfileOut{Hz: 19, Samples: 5000, MS: 263000, Langs: map[string]int64{"go": 200000}, Top: frames(20, "")},
		OffCPU: &ProfileOut{Ratio: 0.02, Samples: 3000, MS: 900000, Waits: map[string]int64{"fsync": 7900, "lock": 800000}, Top: frames(20, "lock")},
		Sched:  &ProfileSched{RunqP95US: 128, StealPct: 0.3},
		Disks:  []ProfileDisk{{Dev: "nvme0n1p1", Ops: 40000, P95US: 512, Hist: make([]uint64, 24)}},
		Docker: &ProfileDocker{Pulls: 2, Builds: 1, Steps: 9},
		Tests:  &ProfileTests{Files: 3, Tests: 812, Failures: 1},
		GPU:    &ProfileGPU{Count: 1, UtilP95: 90, MemMaxMB: 12000, MemTotalMB: 23000, Samples: 100},
		Exec:   &ProfileExec{Execs: 15900, Procs: 15800, PeakRSSMB: 2100, PeakExe: "rustc"},
		Cg:     &ProfileCg{Cgroup: "/jobvm.slice/jobvm-job.slice", Reset: true, Docker: true, Usage: cg()},
		Net:    &ProfileNet{Flows: 2700, FileBytes: 66820, RawBytes: 597821, Hosts: 120, Domains: 14},
		Inv: &ProfileInv{FileBytes: 5942, RawBytes: 38410, DurMS: 900, Sizes: map[string]int64{"work": 1, "workspace": 2, "npm": 3},
			Actions: 30, Unpinned: 12, Pkgs: 1200, Eco: []ProfileEco{{Eco: "npm", Pkgs: 1200}}, Images: 2},
		Build:    &ProfileBuild{ScanMS: 40, Switches: []string{"gradle"}},
		URL:      "gs://acme-profiles-x/jobs/2026-11-26/jobvm-x64-1",
		FilesCut: map[string]int64{"net": 120},
	}
	for i := 0; i < 10; i++ {
		p.Net.Top = append(p.Net.Top, ProfileNetDest{Domain: fmt.Sprintf("registry%d.example.com", i), Tx: 1 << 20, Rx: 1 << 28, Conns: 270, MS: 300000})
	}
	for i := 0; i < 30; i++ {
		p.Inv.Act = append(p.Inv.Act, ProfileAction{Name: fmt.Sprintf("example-org/setup-tool-%d", i), Ref: "v4"})
	}
	for _, tool := range []string{"sccache", "gradle", "buildkit"} {
		bt := ProfileBuildTool{Tool: tool, Src: "stats", Runs: 2, Units: 776, MS: 600000, Hits: 500, Misses: 276, HitPct: 64.4}
		for i := 0; i < 10; i++ {
			bt.Top = append(bt.Top, ProfileBuildUnit{Name: fmt.Sprintf(":module%d:compileKotlin", i), MS: 30000, Cache: "miss"})
		}
		p.Build.Tools = append(p.Build.Tools, bt)
	}
	for i := 0; i < 15; i++ {
		p.Steps = append(p.Steps, ProfileStep{Step: fmt.Sprintf("__run_%d", i), CPUMS: 14000, CPU: frames(2, ""), OffMS: 50000,
			Off: frames(2, "lock"), Waits: map[string]int64{"lock": 40000}, RunqP95US: 128, BlkOps: 2000, RSSMaxMB: 900, Cg: cg()})
	}
	return p
}

// TestParseProfileFile: the controller reads the full profile.json of a
// job with a cut guest attribute; it keeps all of a real-sized report,
// and cuts a larger one to the job.timeline limit with the long lists
// first.
func TestParseProfileFile(t *testing.T) {
	p := bigProfile()
	b, _ := json.Marshal(p)
	if len(b) < 24000 || len(b) > 32000 {
		t.Fatalf("the test report has %d bytes; want the size of a real profile.json", len(b))
	}
	got, ok := ParseProfileFile(b, MaxProfileJSON)
	if !ok {
		t.Fatal("refused")
	}
	if got.Cut || len(got.Steps) != 15 || len(got.CPU.Top) != 20 || len(got.Inv.Act) != 30 || len(got.Build.Tools[0].Top) != 10 {
		t.Errorf("a real-sized report lost data: cut %v steps %d", got.Cut, len(got.Steps))
	}
	// A guest attribute of 8 KiB: the same rule as the plugin.
	got, ok = ParseProfileFile(b, 8192)
	if !ok {
		t.Fatal("refused")
	}
	out, _ := json.Marshal(got)
	if len(out) > 8192 || !got.Cut {
		t.Fatalf("%d bytes, cut %v", len(out), got.Cut)
	}
	if got.CPU.MS != 263000 || got.OffCPU.Waits["fsync"] != 7900 || got.Tests.Tests != 812 || got.GPU.Samples != 100 ||
		got.Cg.Usage.StallMS["io_some"] != 2345 || len(got.Net.Top) != 10 || got.Inv.Pkgs != 1200 || got.Inv.Actions != 30 ||
		len(got.Build.Tools) != 3 || got.Build.Tools[0].Hits != 500 || got.FilesCut["net"] != 120 || got.URL == "" {
		t.Errorf("lost a column value: %s", out)
	}
	for _, s := range got.Steps {
		if len(s.CPU)+len(s.Off) > 0 || s.Cg.RdB != 0 {
			t.Errorf("step %s keeps its details", s.Step)
		}
	}
	for _, bt := range got.Build.Tools {
		if len(bt.Top) > 0 {
			t.Errorf("tool %s keeps its units", bt.Tool)
		}
	}
	// Too large or bad: refused.
	for _, s := range [][]byte{nil, []byte("{"), []byte(`{"v":1,` + strings.Repeat(" ", MaxProfileFileBytes) + `}`)} {
		if _, ok := ParseProfileFile(s, MaxProfileJSON); ok {
			t.Errorf("accepted %.20q", s)
		}
	}
}

func TestFilesCut(t *testing.T) {
	p, ok := ParseProfile(`{"v":1,"parts":[],"files_cut":{"net":5,"inventory":-3,"evil key":1,"steps":0,"profile":7}}`)
	if !ok {
		t.Fatal("refused")
	}
	if p.FilesCut["net"] != 5 || p.FilesCut["profile"] != 7 || len(p.FilesCut) != 2 {
		t.Errorf("files_cut %v", p.FilesCut)
	}
	if got := p.CutKeys(); !slices.Equal(got, []string{"net_cut", "profile_cut"}) {
		t.Errorf("keys %v", got)
	}
}

// F-07: a profile.json of 1 MiB with many empty objects, or with deep
// nesting, is refused before the decode.
func TestParseProfileFileBomb(t *testing.T) {
	n := (MaxProfileFileBytes - 64) / 3
	bomb := []byte(`{"v":1,"steps":[` + strings.Repeat(`{},`, n) + `{}]}`)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, ok := ParseProfileFile(bomb, MaxProfileJSON)
	runtime.ReadMemStats(&after)
	if ok {
		t.Fatal("the bomb is accepted")
	}
	if d := after.TotalAlloc - before.TotalAlloc; d > 16<<20 {
		t.Errorf("the parse allocated %d MiB", d>>20)
	}
	deep := []byte(`{"v":1,"steps":[` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `]}`)
	if _, ok := ParseProfileFile(deep, MaxProfileJSON); ok {
		t.Error("deep nesting is accepted")
	}
}
