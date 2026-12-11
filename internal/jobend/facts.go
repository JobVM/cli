// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// The job facts of the health report (docs/design/insights-data-2026-11.md):
// the eBPF plugin adds the timing and the resource use of each step, the
// tools and the processes with the most CPU time, the bytes of each host
// group, and the run context (the GitHub event and the pull request
// number). The controller writes them to job.timeline, and the insights
// views in BigQuery read them. A guest is not trusted: each value is
// clamped, and a name that is not a short plain name is dropped. A
// command line never gets through: a process has a hash of its redacted
// arguments only.

import (
	"path"
	"regexp"
	"unicode"
)

// The limits of the job facts.
const (
	// MaxFactMS is the largest time value (7 days) that the parser keeps.
	MaxFactMS      = 7 * 24 * 3600 * 1000
	maxHealthTools = 16
	maxHealthTop   = 20
	maxExeName     = 64
	maxPR          = 1_000_000_000
)

// StepFacts is the timing and resource use of one step.
type StepFacts struct {
	Exe     string `json:"exe,omitempty"`      // the base name of the step root process
	StartMS int64  `json:"start_ms,omitempty"` // the step start, after the plugin start
	WallMS  int64  `json:"wall_ms,omitempty"`
	CPUMS   int64  `json:"cpu_ms,omitempty"` // CPU time of all processes of the step
	Procs   int64  `json:"procs,omitempty"`  // processes (exec) of the step
	Exit    *int64 `json:"exit,omitempty"`   // the exit code of the step root
	Tx      uint64 `json:"tx,omitempty"`     // TCP bytes sent
	Rx      uint64 `json:"rx,omitempty"`     // TCP bytes received
}

// HealthRun is the run context of the job: the GitHub event
// (GITHUB_EVENT_NAME) and the pull request number (from GITHUB_REF
// refs/pull/N/merge).
type HealthRun struct {
	Event string `json:"event,omitempty"`
	PR    int64  `json:"pr,omitempty"`
}

// HealthTool is the CPU time of one tool (docs/ebpf.md "Steps and tools").
type HealthTool struct {
	Tool  string `json:"tool"`
	CPUMS int64  `json:"cpu_ms"`
	Procs int64  `json:"procs"`
}

// HealthProc is one of the processes with the most CPU time.
type HealthProc struct {
	Step   string `json:"step,omitempty"`
	Exe    string `json:"exe"`
	Tool   string `json:"tool,omitempty"`
	CPUMS  int64  `json:"cpu_ms"`
	WallMS int64  `json:"wall_ms"`
	Exit   int64  `json:"exit"`
	Read   uint64 `json:"rd,omitempty"` // disk bytes read
	Write  uint64 `json:"wr,omitempty"` // disk bytes written
	// Args is a hash of the redacted arguments (16 hex characters): the
	// same command gives the same hash, and the command is not readable.
	Args string `json:"args,omitempty"`
}

var (
	eventRE = regexp.MustCompile(`^[a-z_]{1,40}$`)
	hashRE  = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

func clampMS(v int64) int64 { return max(0, min(v, MaxFactMS)) }

// plainName returns the base name of s when it is a short name of
// printable characters without a space; else "".
func plainName(s string) string {
	s = path.Base(s)
	if s == "." || s == "/" || s == "" || len(s) > maxExeName {
		return ""
	}
	for _, r := range s {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) {
			return ""
		}
	}
	return s
}

// toolName accepts the tool names of the plugin: lower case letters,
// digits and "-".
func toolName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func (f *StepFacts) cleanStep() {
	f.Exe = plainName(f.Exe)
	f.StartMS, f.WallMS, f.CPUMS = clampMS(f.StartMS), clampMS(f.WallMS), max(0, min(f.CPUMS, MaxFactMS*64))
	f.Procs = max(0, min(f.Procs, maxFact))
	f.Tx, f.Rx = min(f.Tx, maxCount), min(f.Rx, maxCount)
	if f.Exit != nil {
		e := max(-255, min(*f.Exit, 255))
		f.Exit = &e
	}
}

// cleanFacts checks the run context, the tools and the processes.
func (h *Health) cleanFacts() {
	if r := h.Run; r != nil {
		if !eventRE.MatchString(r.Event) {
			r.Event = ""
		}
		if r.PR <= 0 || r.PR >= maxPR {
			r.PR = 0
		}
		if *r == (HealthRun{}) {
			h.Run = nil
		}
	}
	tools := h.Tools[:0]
	for _, t := range h.Tools {
		if len(tools) >= maxHealthTools || !toolName(t.Tool) {
			continue
		}
		t.CPUMS, t.Procs = max(0, min(t.CPUMS, MaxFactMS*64)), max(0, min(t.Procs, maxFact))
		tools = append(tools, t)
	}
	h.Tools = tools
	top := h.Top[:0]
	for _, p := range h.Top {
		if len(top) >= maxHealthTop {
			break
		}
		if p.Exe = plainName(p.Exe); p.Exe == "" || (p.Step != "" && !validStepID(p.Step)) {
			continue
		}
		if p.Tool != "" && !toolName(p.Tool) {
			p.Tool = ""
		}
		if !hashRE.MatchString(p.Args) {
			p.Args = ""
		}
		p.CPUMS, p.WallMS = max(0, min(p.CPUMS, MaxFactMS*64)), clampMS(p.WallMS)
		p.Exit = max(-255, min(p.Exit, 255))
		p.Read, p.Write = min(p.Read, maxCount), min(p.Write, maxCount)
		top = append(top, p)
	}
	h.Top = top
}
