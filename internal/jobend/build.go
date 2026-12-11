// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// The build part of the job profile (jobprof.BuildOut; D4 of
// docs/research/data-instrumentation-2026-11.md, docs/ebpf.md "Build
// records"): one row for each build tool and source, with the totals,
// the cache counts and the slowest units (targets, packages, tasks,
// Dockerfile steps). A unit name is data of the customer: it stays in the
// project of the customer (job.timeline, the insights view build_facts).
// The parser keeps only the known tools, sources, cache results and
// switches, cuts the names and clamps each number.

import (
	"regexp"
	"slices"
)

// The fixed lists of the build part.
var (
	// BuildTools are the tools of the build part.
	BuildTools = []string{"ninja", "go", "gotest", "gradle", "bazel", "turbo", "buildkit", "sccache", "ccache"}
	// buildSrcs are the sources of the build part.
	buildSrcs = []string{"ninja_log", "actiongraph", "test_json", "task_listener", "profile", "bep", "run_summary", "history", "stats"}
	// buildCaches are the cache results of a unit.
	buildCaches = []string{"hit", "miss", "up_to_date", "skipped", "uncacheable"}
	// BuildSwitches are the switches of the build records
	// (labels.BuildSwitches).
	BuildSwitches = []string{"gradle", "bazel", "turbo", "go"}
	// buildReasonRE is a reason key: a short name of the tool (sccache
	// "crate-type", ccache "called_for_link", Bazel
	// "different_action_key") or a Gradle reason text.
	buildReasonRE = regexp.MustCompile(`^[A-Za-z0-9_.:/ ()'-]{1,64}$`)
)

// The limits of the build part.
const (
	maxBuildTools   = 16
	maxBuildUnits   = 10
	maxBuildReasons = 10
)

// ProfileBuildUnit is one unit of a build tool (jobprof.BuildUnit).
type ProfileBuildUnit struct {
	Name   string `json:"name"`
	MS     int64  `json:"ms"`
	Cache  string `json:"cache,omitempty"`
	Failed bool   `json:"failed,omitempty"`
	N      int64  `json:"n,omitempty"`
}

// ProfileBuildTool is one row of the build part (jobprof.BuildTool).
type ProfileBuildTool struct {
	Tool        string             `json:"tool"`
	Src         string             `json:"src"`
	Runs        int64              `json:"runs,omitempty"`
	Units       int64              `json:"units,omitempty"`
	MS          int64              `json:"ms,omitempty"`
	WallMS      int64              `json:"wall_ms,omitempty"`
	Hits        int64              `json:"hits,omitempty"`
	Misses      int64              `json:"misses,omitempty"`
	Uncacheable int64              `json:"uncacheable,omitempty"`
	Errors      int64              `json:"errors,omitempty"`
	HitPct      float64            `json:"hit_pct,omitempty"`
	Failed      int64              `json:"failed,omitempty"`
	Reasons     map[string]int64   `json:"reasons,omitempty"`
	TopShare    float64            `json:"top_pct,omitempty"`
	Top         []ProfileBuildUnit `json:"top,omitempty"`
	Cut         bool               `json:"cut,omitempty"`
}

// ProfileBuild is the build part of the profile (jobprof.BuildOut).
type ProfileBuild struct {
	Tools    []ProfileBuildTool `json:"tools"`
	ScanMS   int64              `json:"scan_ms"`
	Switches []string           `json:"switches,omitempty"`
}

func (b *ProfileBuild) clean() {
	c := func(v int64) int64 { return max(0, min(v, int64(maxProfileCnt))) }
	tools := []ProfileBuildTool{}
	for _, t := range b.Tools {
		if len(tools) >= maxBuildTools || !slices.Contains(BuildTools, t.Tool) || !slices.Contains(buildSrcs, t.Src) {
			continue
		}
		t.Runs, t.Units, t.Hits, t.Misses = c(t.Runs), c(t.Units), c(t.Hits), c(t.Misses)
		t.Uncacheable, t.Errors, t.Failed = c(t.Uncacheable), c(t.Errors), c(t.Failed)
		t.MS, t.WallMS = clampBig(t.MS), clampBig(t.WallMS)
		t.HitPct, t.TopShare = clampPct(t.HitPct), clampPct(t.TopShare)
		var rs map[string]int64
		for k, v := range t.Reasons {
			if len(rs) >= maxBuildReasons || !buildReasonRE.MatchString(k) {
				continue
			}
			if rs == nil {
				rs = map[string]int64{}
			}
			rs[k] = c(v)
		}
		t.Reasons = rs
		top := []ProfileBuildUnit{}
		for _, u := range t.Top {
			if len(top) >= maxBuildUnits {
				break
			}
			if u.Name = printable(u.Name, maxFnLen); u.Name == "" {
				continue
			}
			if !slices.Contains(buildCaches, u.Cache) {
				u.Cache = ""
			}
			u.MS, u.N = clampBig(u.MS), c(u.N)
			top = append(top, u)
		}
		t.Top = nil
		if len(top) > 0 {
			t.Top = top
		}
		tools = append(tools, t)
	}
	b.Tools = tools
	b.ScanMS = clampMS(b.ScanMS)
	var sw []string
	for _, s := range b.Switches {
		if slices.Contains(BuildSwitches, s) && !slices.Contains(sw, s) {
			sw = append(sw, s)
		}
	}
	b.Switches = sw
}
