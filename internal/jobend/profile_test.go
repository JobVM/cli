// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const goodProfile = `{"v":1,"parts":["cpu-profile","offcpu","tests","bogus"],
"cpu":{"hz":19,"samples":1200,"ms":63000,"langs":{"go":40000,"native":23000,"evil lang":5},
 "top":[{"fn":"runtime.mallocgc","mod":"go","lang":"go","ms":9000},{"fn":"memcpy","mod":"libc.so.6","lang":"native","ms":5000}],"sym_pct":88.5},
"offcpu":{"ratio":0.05,"samples":300,"ms":120000,"waits":{"io":60000,"net":50000,"weird":1},
 "top":[{"fn":"read","mod":"node","lang":"v8js","wait":"net","ms":50000}]},
"sched":{"runq_p50_us":8,"runq_p95_us":120,"runq_p99_us":900,"runq_max_us":30000,"wakeups":100000,"steal_pct":1.5,"steal_max_pct":7},
"disks":[{"dev":"sda","ops":4000,"rd_ops":1000,"wr_ops":3000,"bytes":800000000,"p50_us":300,"p95_us":4000,"p99_us":9000,"max_us":40000,"hist":[0,1,5,9]}],
"pkgs":[{"mgr":"npm","step":"__run","n":1,"wall_ms":42000,"cpu_ms":30000,"rx":180000000}],
"docker":{"pulls":2,"pull_ms":9000,"pull_bytes":300000000,"containers":3,"failed":1,"builds":1,"build_ms":60000,"cached":7,"steps":12},
"tests":{"files":3,"tests":120,"failures":2,"errors":0,"skipped":5,"time_ms":30000},
"gpu":{"count":1,"model":"NVIDIA L4","util_avg_pct":40,"util_p95_pct":95,"mem_max_mb":12000,"mem_total_mb":23034,"n":60},
"exec":{"execs":5000,"procs":4990,"max_depth":12,"peak_rss_mb":2100,"peak_exe":"node"},
"steps":[{"step":"__run","cpu_ms":50000,"cpu":[{"fn":"main.f","lang":"go","ms":100}],"off_ms":1000,
 "off":[{"fn":"futex","lang":"kernel","wait":"lock","ms":5}],"waits":{"lock":5},"runq_p95_us":100,"steal_pct":1,
 "blk_p95_us":4000,"blk_ops":100,"rss_max_mb":2100,"pulls":1,"pull_ms":100,"builds":1,"cached":3,"bk_steps":5,"gpu_util_pct":50}],
"url":"gs://acme-profiles-x/jobs/2026-11-26/jobvm-x64-1","errors":["gpu: no nvidia-smi"],"cut":true}`

func TestParseProfile(t *testing.T) {
	p, ok := ParseProfile(goodProfile)
	if !ok {
		t.Fatal("refused a good report")
	}
	if len(p.Parts) != 3 || p.Parts[2] != "tests" {
		t.Errorf("parts %v", p.Parts)
	}
	if p.CPU == nil || len(p.CPU.Top) != 2 || p.CPU.Langs["evil lang"] != 0 || p.CPU.Langs["go"] != 40000 {
		t.Errorf("cpu %+v", p.CPU)
	}
	if _, ok := p.OffCPU.Waits["weird"]; ok {
		t.Error("unknown wait class kept")
	}
	if p.URL == "" || p.Tests.Tests != 120 || p.GPU.Model != "NVIDIA L4" || len(p.Steps) != 1 || p.Steps[0].Off[0].Wait != "lock" {
		t.Errorf("report %+v", p)
	}
	if len(p.Pkgs) != 1 || p.Pkgs[0].Mgr != "npm" || p.Docker.Cached != 7 {
		t.Errorf("pkgs %+v docker %+v", p.Pkgs, p.Docker)
	}
}

func TestParseProfileHostile(t *testing.T) {
	for _, s := range []string{"", "{", `{"v":2}`, strings.Repeat(" ", maxProfileBytes+1) + `{"v":1}`} {
		if _, ok := ParseProfile(s); ok {
			t.Errorf("accepted %.20q", s)
		}
	}
	long := strings.Repeat("x", 170)
	frames := make([]ProfileFrame, 25)
	for i := range frames {
		frames[i] = ProfileFrame{Fn: long + "\x00\n", Mod: "/bin/" + long[:70], Lang: "go", Wait: "nope", MS: -5}
	}
	steps := make([]ProfileStep, 70)
	for i := range steps {
		steps[i] = ProfileStep{Step: "s"}
	}
	steps[0] = ProfileStep{Step: "bad\x00step", CPU: frames[:2]}
	steps[1] = ProfileStep{Step: "s1", CPU: frames[:12], CPUMS: 1 << 62, RunqP95US: 1e18, StealPct: 500}
	h := Profile{V: 1, Parts: []string{"cpu-profile"},
		CPU:    &ProfileOut{Hz: 1 << 30, Samples: 1 << 62, MS: -1, Top: frames, Symbols: 900},
		Sched:  &ProfileSched{RunqP95US: -3, StealPct: 1e9},
		Disks:  []ProfileDisk{{Dev: "../etc", Ops: 1}, {Dev: "sda", Hist: make([]uint64, 500), P95US: 1e300}},
		Pkgs:   []ProfilePkg{{Mgr: "curl|sh", N: 1}, {Mgr: "pip", N: -4, WallMS: 1 << 60}},
		GPU:    &ProfileGPU{Model: "A\x07" + long, UtilP95: 900},
		Exec:   &ProfileExec{PeakExe: "rm -rf /", MaxDepth: -1},
		Steps:  steps,
		URL:    "https://evil.example/x",
		Errors: []string{long, "a", "b", "c", "d", "e", "f", "g", "h", "i", "j"},
	}
	b, _ := json.Marshal(h)
	p, ok := ParseProfile(string(b))
	if !ok {
		t.Fatalf("refused (%d bytes)", len(b))
	}
	if len(p.CPU.Top) != 20 || len(p.CPU.Top[0].Fn) > 160 || strings.ContainsAny(p.CPU.Top[0].Fn, "\x00\n") ||
		p.CPU.Top[0].Mod != "" || p.CPU.Top[0].Wait != "" || p.CPU.Top[0].MS != 0 {
		t.Errorf("frames %d %q %q %q %d", len(p.CPU.Top), p.CPU.Top[0].Fn, p.CPU.Top[0].Mod, p.CPU.Top[0].Wait, p.CPU.Top[0].MS)
	}
	if p.CPU.MS != 0 || p.CPU.Symbols != 100 || p.CPU.Samples > maxCount || p.CPU.Hz > 10000 {
		t.Errorf("cpu %+v", p.CPU)
	}
	if p.Sched.RunqP95US != 0 || p.Sched.StealPct != 100 {
		t.Errorf("sched %+v", p.Sched)
	}
	if len(p.Disks) != 1 || len(p.Disks[0].Hist) != 64 || p.Disks[0].P95US != maxProfileUS {
		t.Errorf("disks %+v", p.Disks)
	}
	if len(p.Pkgs) != 1 || p.Pkgs[0].N != 0 || p.Pkgs[0].WallMS != MaxFactMS {
		t.Errorf("pkgs %+v", p.Pkgs)
	}
	if strings.ContainsRune(p.GPU.Model, 7) || len(p.GPU.Model) > 64 || p.GPU.UtilP95 != 100 {
		t.Errorf("gpu %+v", p.GPU)
	}
	if p.Exec.PeakExe != "" || p.Exec.MaxDepth != 0 {
		t.Errorf("exec %+v", p.Exec)
	}
	if len(p.Steps) != 60 || p.Steps[0].Step != "s1" || len(p.Steps[0].CPU) != 10 {
		t.Errorf("steps %d", len(p.Steps))
	}
	for _, st := range p.Steps {
		if st.Step == "bad\x00step" || len(st.CPU) > 10 || st.StealPct > 100 || st.RunqP95US > maxProfileUS || st.CPUMS > MaxFactMS*64 {
			t.Errorf("step %+v", st)
		}
	}
	if p.URL != "" || len(p.Errors) != 9 || len(p.Errors[0]) > 120 {
		t.Errorf("url %q errors %d", p.URL, len(p.Errors))
	}
}

func TestParseGuestProfile(t *testing.T) {
	g := ParseGuest(map[string]string{AttrProfile: goodProfile})
	if g.Profile == nil || g.Profile.Tests.Failures != 2 {
		t.Errorf("profile %+v", g.Profile)
	}
	if g := ParseGuest(map[string]string{AttrProfile: "nope"}); g.Profile != nil {
		t.Error("bad profile kept")
	}
}

// TestParseProfileCgroup: the cgroup part of a step and of the job
// (docs/ebpf.md "Cgroup of the job"), with hostile values.
func TestParseProfileCgroup(t *testing.T) {
	in := `{"v":1,"parts":["exec-trace"],
"steps":[{"step":"build","cg":{"peak_mb":14234,"peak_src":"reset","anon_mb":9000,"file_mb":4000,"kern_mb":300,"oom_kill":1,
 "refault":12,"cpu_ms":120000,"usr_ms":100000,"sys_ms":20000,"rd_b":4096,"wr_b":8192,"rd_ops":1,"wr_ops":2,
 "stall_ms":{"mem_full":1234,"evil":5}}},
 {"step":"test","cg":{"peak_mb":-5,"peak_src":"guess","anon_mb":99999999999,"cpu_ms":-1}}],
"cg":{"cgroup":"/jobvm.slice/jobvm-job.slice","reset":true,"docker":false,"usage":{"peak_mb":15000,"cpu_ms":130000,"oom_kill":1},
 "oom_victims":[{"step":"build","exe":"cc1plus","anon_mb":8000},{"step":"","exe":"bad\u0000name","anon_mb":-1},
  {"exe":"a"},{"exe":"b"},{"exe":"c"},{"exe":"d"},{"exe":"e"}],"note":"x"}}`
	p, ok := ParseProfile(in)
	if !ok {
		t.Fatal("refused")
	}
	b := p.Steps[0].Cg
	if b == nil || b.PeakMB != 14234 || b.PeakSrc != "reset" || b.OOMKill != 1 || b.StallMS["mem_full"] != 1234 || len(b.StallMS) != 1 {
		t.Errorf("build %+v", b)
	}
	c := p.Steps[1].Cg
	if c.PeakMB != 0 || c.PeakSrc != "" || c.AnonMB != 1<<24 || c.CPUMS != 0 {
		t.Errorf("test %+v", c)
	}
	j := p.Cg
	if j == nil || j.Cgroup != "/jobvm.slice/jobvm-job.slice" || !j.Reset || j.Usage.PeakMB != 15000 || len(j.Victims) != 5 ||
		j.Victims[0].Exe != "cc1plus" || j.Victims[1].Exe != "bad?name" || j.Victims[1].AnonMB != 0 {
		t.Errorf("job %+v", j)
	}
	if p, _ := ParseProfile(`{"v":1,"parts":[],"cg":{"cgroup":"/system.slice/../jobvm-job.slice","reset":false,"docker":false}}`); p.Cg.Cgroup != "" {
		t.Errorf("cgroup path kept: %q", p.Cg.Cgroup)
	}
}

// TestParseProfileVictims: the OOM victims of the tracepoint (S1) keep
// the pid, the tool and the source; hostile values are cut.
func TestParseProfileVictims(t *testing.T) {
	in := `{"v":1,"parts":["exec-trace"],"cg":{"reset":false,"docker":false,"oom_victims":[
 {"step":"build","exe":"java","anon_mb":2048,"pid":4242,"tool":"gradle","src":"bpf+kmsg"},
 {"exe":"sshd","pid":99999999,"tool":"bad tool;","outside":true,"src":"evil"}]}}`
	p, ok := ParseProfile(in)
	if !ok {
		t.Fatal("refused")
	}
	vs := p.Cg.Victims
	want := []ProfileCgVictim{
		{Step: "build", Exe: "java", AnonMB: 2048, Pid: 4242, Tool: "gradle", Src: "bpf+kmsg"},
		{Exe: "sshd", Pid: 1 << 22, Outside: true},
	}
	if len(vs) != 2 || vs[0] != want[0] || vs[1] != want[1] {
		t.Errorf("victims %+v", vs)
	}
	if v, ok := p.Cg.FirstVictim(); !ok || v.Exe != "java" {
		t.Errorf("first victim %+v", v)
	}
	out := ProfileCg{Victims: []ProfileCgVictim{{Exe: "sshd", Outside: true}}}
	if v, ok := out.FirstVictim(); !ok || v.Exe != "sshd" {
		t.Errorf("first victim outside %+v", v)
	}
	var none *ProfileCg
	if _, ok := none.FirstVictim(); ok {
		t.Error("victim without a cgroup part")
	}
}

// TestParseProfileUDPTLS: the parts "udp" and "tls-sni" (R8) keep the
// counts and the registrable domains; a raw host name or an unknown kind
// goes.
func TestParseProfileUDPTLS(t *testing.T) {
	in := `{"v":1,"parts":["udp","tls-sni","bogus"],
"udp":{"tx":100,"rx":-5,"tx_pkts":2,"rx_pkts":3,"quic_pkts":1,"lo_tx":7,"dests":3,"full":true,"top":[
 {"domain":"googlevideo.com","kind":"quic","tx":10,"rx":20,"pkts":3},{"domain":"rr1.x y","kind":"quic"},{"domain":"a.com","kind":"bogus"}]},
"tls":{"hellos":9,"no_sni":1,"names":4,"joined":8,"named_by_sni":2,"mismatch":1,"alpn":{"h2":5,"evil":1,"none":4},
 "top":[{"domain":"github.com","hellos":5},{"domain":"10.0.0.1","hellos":1}]}}`
	p, ok := ParseProfile(in)
	if !ok {
		t.Fatal("refused")
	}
	if len(p.Parts) != 2 {
		t.Errorf("parts %v", p.Parts)
	}
	u := p.UDP
	if u == nil || u.Tx != 100 || u.Rx != 0 || u.QUIC != 1 || u.LoTx != 7 || !u.Full || len(u.Top) != 1 || u.Top[0].Domain != "googlevideo.com" {
		t.Errorf("udp %+v", u)
	}
	l := p.TLS
	if l == nil || l.Hellos != 9 || l.NamedBySNI != 2 || len(l.ALPN) != 2 || l.ALPN["h2"] != 5 || len(l.Top) != 1 || l.Top[0].Domain != "github.com" {
		t.Errorf("tls %+v", l)
	}
}

// TestParseProfilePMU: the part pmu (R10) keeps the counters of the job
// and of the steps; values out of range are cut.
func TestParseProfilePMU(t *testing.T) {
	in := `{"v":1,"parts":["pmu"],"pmu":{"cycles":8000,"instr":11000,"ipc":1.375,"run_pct":180,"skip":"x\u0000y"},
"steps":[{"step":"build","pmu":{"cycles":4000,"instr":-1,"ipc":99}}]}`
	p, ok := ParseProfile(in)
	if !ok {
		t.Fatal("refused")
	}
	if m := p.PMU; m == nil || m.Cycles != 8000 || m.Instr != 11000 || m.IPC != 1.375 || m.RunPct != 100 || m.Skip != "x?y" {
		t.Errorf("pmu %+v", p.PMU)
	}
	if s := p.Steps[0].PMU; s == nil || s.Cycles != 4000 || s.Instr != 0 || s.IPC != 16 {
		t.Errorf("step %+v", s)
	}
	if !slices.Equal(p.Parts, []string{"pmu"}) {
		t.Errorf("parts %v", p.Parts)
	}
}
