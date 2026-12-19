// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/machine"
)

const testCatalog = `{
  "scale_set_url": "https://github.com/acme",
  "images": {"ubuntu": "projects/p/global/images/family/jobvm-runner-ubuntu-2404"},
  "presets": {
    "4cpu-x64": {"labels": "cpu=4/ram=16/family=n2d/image=ubuntu", "locked": ["family"]},
    "big":      {"labels": "type=c3d-standard-30/disk=200", "locked": ["*"]},
    "small":    {"labels": "cpu=2", "pool": {"size": 1}},
    "sticky":   {"labels": "cpu=2/sticky=deps"},
    "sticky-a": {"labels": "cpu=2/sticky=deps/sticky-save=always", "locked": ["sticky"]}
  },
  "fleets": {
    "linux-small": {
      "runner": "4cpu-x64", "labels": "spot=false", "locked": ["spot"],
      "max_vms": 5, "scale_set": true, "runner_group": "ci",
      "allowed_repos": ["acme/*", "other/one"],
      "pool": {"size": 2, "timezone": "Europe/Kyiv",
               "schedule": [{"cron": "0 8 * * 1-5", "size": 4}, {"cron": "0 19 * * 1-5", "size": 0}]}
    },
    "plain": {}
  }
}`

func load(t *testing.T) *Catalog {
	t.Helper()
	c, err := Parse([]byte(testCatalog))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestResolve(t *testing.T) {
	c := load(t)
	img := "ubuntu" // the alias stays; the launcher resolves it
	tests := []struct {
		name   string
		labels []string
		repo   string
		want   func(*labels.Spec)
		pool   string
	}{
		{"ad hoc spec", []string{"jobvm/cpu=8"}, "acme/web", func(s *labels.Spec) { s.CPU = 8 }, ""},
		{"ad hoc image name", []string{"jobvm/image=ubuntu"}, "acme/web", func(s *labels.Spec) { s.Image = img }, ""},
		{"builtin preset", []string{"jobvm/runner=8cpu-linux-arm64"}, "x/y", func(s *labels.Spec) {
			s.CPU, s.Arch, s.Runner = 8, "arm64", "8cpu-linux-arm64"
		}, ""},
		{"preset", []string{"jobvm/runner=4cpu-x64"}, "x/y", func(s *labels.Spec) {
			s.CPU, s.RAMGB, s.Family, s.Image, s.Runner = 4, 16, "n2d", img, "4cpu-x64"
		}, ""},
		{"preset with override", []string{"jobvm/runner=4cpu-x64/disk=300"}, "x/y", func(s *labels.Spec) {
			s.CPU, s.RAMGB, s.Family, s.Image, s.Runner, s.DiskGB = 4, 16, "n2d", img, "4cpu-x64", 300
			s.DiskSet = true
		}, ""},
		{"split labels", []string{"jobvm", "runner=small"}, "x/y", func(s *labels.Spec) { s.Runner = "small" }, "runner-small"},
		{"preset pool lost by override", []string{"jobvm/runner=small/disk=100"}, "x/y", func(s *labels.Spec) {
			s.Runner, s.DiskGB, s.DiskSet = "small", 100, true
		}, ""},
		{"fleet", []string{"jobvm/fleet=linux-small"}, "acme/web", func(s *labels.Spec) {
			s.CPU, s.RAMGB, s.Family, s.Image, s.Runner, s.Fleet, s.Spot = 4, 16, "n2d", img, "4cpu-x64", "linux-small", false
			s.SpotStrategy = labels.StrategyOnDemand
		}, "fleet-linux-small"},
		{"fleet override", []string{"jobvm/fleet=linux-small/disk=90"}, "other/one", func(s *labels.Spec) {
			s.CPU, s.RAMGB, s.Family, s.Image, s.Runner, s.Fleet, s.Spot, s.DiskGB = 4, 16, "n2d", img, "4cpu-x64", "linux-small", false, 90
			s.DiskSet = true
			s.SpotStrategy = labels.StrategyOnDemand
		}, ""},
		{"empty fleet", []string{"jobvm/fleet=plain"}, "x/y", func(s *labels.Spec) { s.Fleet = "plain" }, ""},
		{"sticky preset with sticky-save=always", []string{"jobvm/runner=sticky/sticky-save=always"}, "x/y", func(s *labels.Spec) {
			s.Runner, s.Sticky, s.StickyGB, s.StickySave = "sticky", "deps", labels.DefaultStickyGB, labels.StickySaveAlways
		}, ""},
		{"sticky-save=always preset overridden to success", []string{"jobvm/runner=sticky-a/sticky-save=success"}, "x/y", func(s *labels.Spec) {
			s.Runner, s.Sticky, s.StickyGB = "sticky-a", "deps", labels.DefaultStickyGB
		}, ""},
		// env= is not an override: the pool stays.
		{"fleet with env", []string{"jobvm/fleet=linux-small/env=production"}, "acme/web", func(s *labels.Spec) {
			s.CPU, s.RAMGB, s.Family, s.Image, s.Runner, s.Fleet, s.Spot, s.Env = 4, 16, "n2d", img, "4cpu-x64", "linux-small", false, "production"
			s.SpotStrategy = labels.StrategyOnDemand
		}, "fleet-linux-small"},
		// RunsOn labels (https://runs-on.com/configuration/job-labels/).
		{"runs-on builtin preset", []string{"runs-on=12345/runner=8cpu-linux-arm64"}, "x/y", func(s *labels.Spec) {
			s.CPU, s.Arch, s.Runner = 8, "arm64", "8cpu-linux-arm64"
		}, ""},
		{"runs-on preset with RunsOn overrides", []string{"runs-on=12345/runner=small/family=m7a/volume=120gb:gp3/spot=pco"}, "x/y", func(s *labels.Spec) {
			s.Runner, s.Family, s.DiskGB, s.DiskSet = "small", "n2d+c3d", 120, true
			s.SetStrategy(labels.StrategyPriceCapacity)
		}, ""},
		{"runs-on fleet form", []string{"runs-on/fleet=linux-small/env=production"}, "acme/web", func(s *labels.Spec) {
			s.CPU, s.RAMGB, s.Family, s.Image, s.Runner, s.Fleet, s.Spot, s.Env = 4, 16, "n2d", img, "4cpu-x64", "linux-small", false, "production"
			s.SpotStrategy = labels.StrategyOnDemand
		}, "fleet-linux-small"},
		{"runs-on pool", []string{"runs-on=12345/pool=linux-small/cpu=64"}, "acme/web", func(s *labels.Spec) {
			s.CPU, s.RAMGB, s.Family, s.Image, s.Runner, s.Fleet, s.Spot = 4, 16, "n2d", img, "4cpu-x64", "linux-small", false
			s.SpotStrategy = labels.StrategyOnDemand
		}, "fleet-linux-small"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, err := c.Resolve(tc.labels, tc.repo)
			if err != nil {
				t.Fatal(err)
			}
			want := labels.Defaults()
			tc.want(&want)
			if r.Spec != want {
				t.Errorf("spec\n got %+v\nwant %+v", r.Spec, want)
			}
			if r.Pool != tc.pool {
				t.Errorf("pool = %q, want %q", r.Pool, tc.pool)
			}
		})
	}
}

func TestResolveErrors(t *testing.T) {
	c := load(t)
	tests := []struct {
		labels []string
		repo   string
		msg    string
	}{
		{[]string{"jobvm/runner=nope"}, "a/b", "unknown runner preset"},
		{[]string{"jobvm/fleet=nope"}, "a/b", "unknown fleet"},
		{[]string{"jobvm/runner=4cpu-x64/family=c3d"}, "a/b", "locked"},
		{[]string{"jobvm/runner=big/disk=10"}, "a/b", "locked"},
		{[]string{"jobvm/fleet=linux-small/spot=true"}, "acme/x", "locked"},
		{[]string{"jobvm/fleet=linux-small/family=c3d"}, "acme/x", "locked"}, // lock from the preset
		{[]string{"jobvm/fleet=linux-small"}, "evil/x", "may not use"},
		{[]string{"jobvm/fleet=plain/runner=small"}, "a/b", "not both"},
		{[]string{"jobvm/runner=Bad!Name"}, "a/b", "must match"},
		{[]string{"jobvm/fleet=bad_name"}, "a/b", "must match"},
		{[]string{"jobvm/runner=4cpu-x64/sticky-save=always"}, "a/b", "sticky-save=always needs sticky=NAME"},
	}
	for _, tc := range tests {
		_, err := c.Resolve(tc.labels, tc.repo)
		if err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%v: err = %v, want %q", tc.labels, err, tc.msg)
		}
	}
	if _, err := c.Resolve([]string{"jobvm/fleet=linux-small"}, "/"); err != nil {
		t.Errorf("top-up launch without a repository: %v", err)
	}
	if _, err := c.Resolve([]string{"jobvm/fleet=linux-small"}, "evil/x"); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("err = %v, want ErrNotAllowed", err)
	}
}

func TestParseErrors(t *testing.T) {
	tests := map[string]string{
		`{"presets": {"x": {"labels": "cpu=3"}}}`:                                 "cpu must be 1 or an even number",
		`{"presets": {"x": {"labels": "family=zz9"}}}`:                            "unknown family",
		`{"presets": {"x": {"labels": "fleet=y"}}}`:                               "cannot refer",
		`{"presets": {"x": {"labels": "cpu=2", "locked": ["colour"]}}}`:           "not a label key",
		`{"presets": {"x": {"labels": "cpu=2/sticky-save=always"}}}`:              "sticky-save=always needs sticky=NAME",
		`{"fleets": {"f": {"runner": "none"}}}`:                                   "unknown preset",
		`{"fleets": {"f": {"scale_set": true}}}`:                                  "needs scale_set_url",
		`{"fleets": {"f": {"max_vms": 1, "pool": {"size": 2}}}}`:                  "above max_vms",
		`{"fleets": {"f": {"pool": {"size": 1, "mode": "warm"}}}}`:                "mode",
		`{"fleets": {"f": {"pool": {"size": 1, "timezone": "Mars/Base"}}}}`:       "timezone",
		`{"fleets": {"f": {"pool": {"size": 1, "schedule": [{"cron": "* *"}]}}}}`: "5 fields",
		`{"fleets": {"F_1": {}}}`:                                                 "fleet name",
		`{"fleets": {"f": {"allowed_repos": ["acme"]}}}`:                          "owner/repo",
		`{"fleet": {}}`: "unknown field",
	}
	for in, msg := range tests {
		_, err := ParseSized([]byte(in), machine.Sizer{})
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: err = %v, want %q", in, err, msg)
		}
	}
}

// TestBuiltinRunsOnPresets checks that each RunsOn preset name
// (https://runs-on.com/runners/linux/) is a built-in preset and that the
// GCP sizer finds a machine for it.
func TestBuiltinRunsOnPresets(t *testing.T) {
	c, err := Load("", "", machine.Sizer{})
	if err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"x64", "arm64"} {
		for _, n := range []int{1, 2, 4, 8, 16, 32, 48, 64} {
			name := fmt.Sprintf("%dcpu-linux-%s", n, arch)
			r, err := c.Resolve([]string{"runs-on=1/runner=" + name}, "a/b")
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if _, _, err := provider.Resolve(machine.Sizer{}, r.Spec); err != nil {
				t.Errorf("%s: no machine: %v", name, err)
			}
		}
	}
}

func TestEmptyAndBuiltin(t *testing.T) {
	c, err := Load("", "", machine.Sizer{})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Presets) != 16 || c.Presets["2cpu-linux-x64"] == nil {
		t.Fatalf("builtin presets: %d", len(c.Presets))
	}
	if len(c.Pools()) != 0 || len(c.ScaleSetFleets()) != 0 {
		t.Fatal("empty catalog has pools or scale sets")
	}
}

func TestPoolsAndScaleSets(t *testing.T) {
	c := load(t)
	pools := c.Pools()
	if len(pools) != 2 || pools[0].Name != "fleet-linux-small" || pools[1].Name != "runner-small" {
		t.Fatalf("pools: %+v", pools)
	}
	if pools[0].Spec.Fleet != "linux-small" || pools[0].Spec.Spot {
		t.Errorf("fleet pool spec: %+v", pools[0].Spec)
	}
	// The pool spec must equal the spec of a job without overrides.
	r, _ := c.Resolve([]string{"jobvm/fleet=linux-small"}, "acme/a")
	if r.Spec != pools[0].Spec {
		t.Errorf("pool spec %+v != job spec %+v", pools[0].Spec, r.Spec)
	}
	r, _ = c.Resolve([]string{"jobvm/runner=small"}, "acme/a")
	if r.Spec != pools[1].Spec {
		t.Errorf("pool spec %+v != job spec %+v", pools[1].Spec, r.Spec)
	}
	ss := c.ScaleSetFleets()
	if len(ss) != 1 || ss[0].Name != "linux-small" || ss[0].RegistrationURL(c) != "https://github.com/acme" {
		t.Fatalf("scale sets: %+v", ss)
	}
}

func TestCron(t *testing.T) {
	c, err := ParseCron("*/15 8-18 * * 1-5")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		tm, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	if !c.Match(at("2026-11-23T08:30:00Z")) { // Monday
		t.Error("Monday 08:30 must match")
	}
	if c.Match(at("2026-11-23T08:31:00Z")) || c.Match(at("2026-11-22T08:30:00Z")) || c.Match(at("2026-11-23T19:00:00Z")) {
		t.Error("unexpected match")
	}
	sun, _ := ParseCron("0 0 * * 7")
	if !sun.Match(at("2026-11-22T00:00:00Z")) {
		t.Error("7 must be Sunday")
	}
	either, _ := ParseCron("0 0 1 * 1") // the 1st or a Monday
	if !either.Match(at("2026-12-01T00:00:00Z")) || !either.Match(at("2026-11-23T00:00:00Z")) || either.Match(at("2026-11-24T00:00:00Z")) {
		t.Error("day of month OR day of week")
	}
	for _, bad := range []string{"60 * * * *", "* 24 * * *", "* * 0 * *", "*/0 * * * *", "a * * * *", "5-1 * * * *"} {
		if _, err := ParseCron(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestSizeAt(t *testing.T) {
	p := Pool{Size: 1, Timezone: "Europe/Kyiv", Schedule: []Schedule{
		{Cron: "0 8 * * 1-5", Size: 4},
		{Cron: "0 19 * * 1-5", Size: 0},
	}}
	kyiv, _ := time.LoadLocation("Europe/Kyiv")
	tests := []struct {
		at   time.Time
		want int
	}{
		{time.Date(2026, 11, 23, 9, 0, 0, 0, kyiv), 4},      // Monday morning
		{time.Date(2026, 11, 23, 7, 59, 0, 0, kyiv), 0},     // before Monday 08:00: Friday 19:00 applies
		{time.Date(2026, 11, 22, 12, 0, 0, 0, kyiv), 0},     // Sunday
		{time.Date(2026, 11, 23, 19, 0, 0, 0, kyiv), 0},     // Monday 19:00
		{time.Date(2026, 11, 23, 6, 30, 0, 0, time.UTC), 4}, // 08:30 in Kyiv (UTC+2)
	}
	for _, tc := range tests {
		if got := p.SizeAt(tc.at); got != tc.want {
			t.Errorf("SizeAt(%v) = %d, want %d", tc.at, got, tc.want)
		}
	}
	if got := (Pool{Size: 3}).SizeAt(time.Now()); got != 3 {
		t.Errorf("no schedule: %d", got)
	}
	if got := (Pool{Size: 3, Schedule: []Schedule{{Cron: "0 0 30 2 *", Size: 9}}}).SizeAt(time.Now()); got != 3 {
		t.Errorf("no match in 8 days: %d", got)
	}
}

func TestImages(t *testing.T) {
	c, err := Parse([]byte(`{"images": {
	  "full": {"x64": "projects/p/global/images/family/full", "min_disk_gb": 100},
	  "lite": "projects/p/global/images/family/lite"},
	  "presets": {"full4": {"labels": "cpu=4/image=full"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if d := c.Images["full"]; d.X64 != "projects/p/global/images/family/full" || d.MinDiskGB != 100 || d.Path != "" {
		t.Errorf("full = %+v", d)
	}
	if d := c.Images["lite"]; d.Path != "projects/p/global/images/family/lite" {
		t.Errorf("lite = %+v", d)
	}
	r, err := c.Resolve([]string{"jobvm/runner=full4"}, "a/b")
	if err != nil || r.Spec.Image != "full" {
		t.Errorf("resolve: %v, image %q", err, r.Spec.Image)
	}
	for _, tc := range []struct{ js, msg string }{
		{`{"presets": {"x": {"labels": "image=nope"}}}`, `unknown image alias "nope"`},
		{`{"images": {"Bad_Name": "projects/p/global/images/x"}}`, "use a-z"},
		{`{"images": {"default": "projects/p/global/images/x"}}`, "reserved"},
		{`{"images": {"x": {"x64": "projects/p/global/images/x", "disk": 9}}}`, "unknown field"},
		{`{"images": {"x": {"min_disk_gb": 100}}}`, "no image path"},
	} {
		if _, err := Parse([]byte(tc.js)); err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err %v, want %q", tc.js, err, tc.msg)
		}
	}
	// A RunsOn id is known when the install has the alias that it maps to.
	if _, err := Parse([]byte(`{"images": {"full": "projects/p/global/images/family/full"},
	  "presets": {"r": {"labels": "image=ubuntu24-full-x64"}, "m": {"labels": "image=ubuntu24-minimal-arm64"}}}`)); err != nil {
		t.Error(err)
	}
	if _, err := Parse([]byte(`{"presets": {"r": {"labels": "image=ubuntu24-full-x64"}}}`)); err == nil {
		t.Error("RunsOn id without the alias full: no error")
	}
}

// Decision B9: with no mode, a spot pool stops and an on-demand pool
// suspends. A set mode always wins.
func TestPoolEffectiveMode(t *testing.T) {
	for _, c := range []struct {
		p    Pool
		want string
	}{
		{Pool{}, "suspend"},
		{Pool{Spot: true}, "stop"},
		{Pool{Spot: true, Mode: "suspend"}, "suspend"},
		{Pool{Spot: true, Mode: "hot"}, "hot"},
		{Pool{Mode: "stop"}, "stop"},
	} {
		if got := c.p.EffectiveMode(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.p, got, c.want)
		}
	}
}
