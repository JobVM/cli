// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"errors"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name   string
		labels []string
		want   func(*Spec)
	}{
		{"bare", []string{"jobvm"}, func(*Spec) {}},
		{"one label", []string{"jobvm/cpu=8/ram=32/spot=false"}, func(s *Spec) { s.CPU, s.RAMGB, s.Spot, s.SpotStrategy = 8, 32, false, StrategyOnDemand }},
		{"split labels", []string{"jobvm", "cpu=4", "family=c4a", "arch=arm64"}, func(s *Spec) { s.CPU, s.Family, s.Arch = 4, "c4a", "arm64" }},
		{"case and spaces", []string{" JobVM/CPU=16 /Disk=200"}, func(s *Spec) { s.CPU, s.DiskGB, s.DiskSet = 16, 200, true }},
		{"type", []string{"jobvm/type=n2d-highmem-16"}, func(s *Spec) { s.MachineType = "n2d-highmem-16" }},
		{"isolation", []string{"jobvm/isolation=Strict"}, func(s *Spec) { s.Isolation = "strict" }},
		{"worker pool", []string{"jobvm/worker-pool=GCE-test"}, func(s *Spec) { s.WorkerPool = "gce-test" }},
		{"worker pools", []string{"jobvm", "worker-pool=p1+cloud"}, func(s *Spec) { s.WorkerPool = "p1+cloud" }},
		{"not worker pools", []string{"jobvm/worker-pool=!p1+!p2"}, func(s *Spec) { s.WorkerPool = "!p1+!p2" }},
		{"other labels ignored", []string{"self-hosted", "linux", "jobvm/cpu=2"}, func(*Spec) {}},
		{"cpu range", []string{"jobvm/cpu=4+8/ram=16+"}, func(s *Spec) { s.CPU, s.CPUMax, s.RAMGB, s.RAMMax = 4, 8, 16, -1 }},
		{"cpu open range", []string{"jobvm/cpu=3+"}, func(s *Spec) { s.CPU, s.CPUMax = 3, -1 }},
		{"degenerate range", []string{"jobvm/cpu=4+4"}, func(s *Spec) { s.CPU = 4 }},
		{"families", []string{"jobvm/family=C3D+n2d+c4*+n2d"}, func(s *Spec) { s.Family = "c3d+n2d+c4*" }},
		{"extras", []string{"jobvm/extras=tmpfs+nested-virt+docker-cache+ebpf+otel"}, func(s *Spec) {
			s.Extras = Extras{Tmpfs: true, NestedVirt: true, DockerCache: true, EBPF: true, OTel: true}
		}},
		{"build cache extras", []string{"jobvm/extras=no-build-cache+go-cache+ccache"}, func(s *Spec) {
			s.Extras = Extras{NoBuildCache: true, GoCache: true, CCache: true}
		}},
		{"no checkout mirror", []string{"jobvm/extras=no-git-cache"}, func(s *Spec) { s.Extras.NoGitCache = true }},
		{"no action archive cache", []string{"jobvm/extras=no-action-cache"}, func(s *Spec) { s.Extras.NoActionCache = true }},
		{"no tar wrapper", []string{"jobvm/extras=no-tar-wrapper"}, func(s *Spec) { s.Extras.NoTarWrapper = true }},
		{"no zstd wrapper", []string{"jobvm/extras=no-zstd-wrapper"}, func(s *Spec) { s.Extras.NoZstdWrapper = true }},
		{"no cache wrappers", []string{"jobvm/extras=no-tar-wrapper+no-zstd-wrapper"}, func(s *Spec) { s.Extras.NoTarWrapper, s.Extras.NoZstdWrapper = true, true }},
		{"container tar wrapper", []string{"jobvm/extras=container-tar-wrapper"}, func(s *Spec) { s.Extras.ContainerTarWrapper = true }},
		{"thp madvise", []string{"jobvm/extras=thp-madvise"}, func(s *Spec) { s.Extras.THPMadvise = true }},
		{"docker nosync", []string{"jobvm/extras=docker-nosync"}, func(s *Spec) { s.Extras.DockerNosync = true }},
		{"no cache", []string{"jobvm/extras=no-cache"}, func(s *Spec) { s.Extras.NoCache = true }},
		{"unsafe io", []string{"jobvm/extras=unsafe-io"}, func(s *Spec) { s.Extras.UnsafeIO = true }},
		{"no unsafe io", []string{"jobvm/extras=no-unsafe-io"}, func(s *Spec) { s.Extras.NoUnsafeIO = true }},
		{"obi", []string{"jobvm/extras=obi"}, func(s *Spec) { s.Extras.OBI = true }},
		{"no obi", []string{"jobvm/extras=no-obi"}, func(s *Spec) { s.Extras.NoOBI = true }},
		{"no job summary", []string{"jobvm/extras=no-summary"}, func(s *Spec) { s.Extras.NoSummary = true }},
		{"private job summary", []string{"jobvm/extras=summary-private"}, func(s *Spec) { s.Extras.SummaryPrivate = true }},
		{"cache opt in", []string{"jobvm/extras=cache"}, func(s *Spec) { s.Extras.Cache = true }},
		{"extras keys", []string{"jobvm", "local-ssd=true", "nested-virt=yes"}, func(s *Spec) { s.Extras.LocalSSD, s.Extras.NestedVirt = true, true }},
		{"ssh", []string{"jobvm/ssh=true"}, func(s *Spec) { s.SSH = true }},
		{"private", []string{"jobvm/private=true"}, func(s *Spec) { s.Private = true }},
		{"private key", []string{"jobvm", "private=yes"}, func(s *Spec) { s.Private = true }},
		{"gpu", []string{"jobvm/gpu=L4"}, func(s *Spec) { s.GPU, s.GPUCount = "l4", 1 }},
		{"gpu count", []string{"jobvm/gpu=nvidia-tesla-t4:2"}, func(s *Spec) { s.GPU, s.GPUCount = "t4", 2 }},
		{"sticky", []string{"jobvm/sticky=node-modules"}, func(s *Spec) { s.Sticky, s.StickyGB = "node-modules", DefaultStickyGB }},
		{"sticky size", []string{"jobvm/sticky=docker:200gb"}, func(s *Spec) { s.Sticky, s.StickyGB = "docker", 200 }},
		{"sticky save always", []string{"jobvm/sticky=deps/sticky-save=always"}, func(s *Spec) {
			s.Sticky, s.StickyGB, s.StickySave = "deps", DefaultStickyGB, StickySaveAlways
		}},
		{"sticky save success", []string{"jobvm/sticky=deps/sticky-save=success"}, func(s *Spec) {
			s.Sticky, s.StickyGB = "deps", DefaultStickyGB
		}},
		{"sticky save on-success", []string{"jobvm/sticky=deps/sticky-save=on-success"}, func(s *Spec) {
			s.Sticky, s.StickyGB = "deps", DefaultStickyGB
		}},
		{"sticky save with preset ref", []string{"jobvm/runner=my-sticky/sticky-save=always"}, func(s *Spec) {
			s.Runner, s.StickySave = "my-sticky", StickySaveAlways
		}},
		{"retry", []string{"jobvm/retry=false"}, func(s *Spec) { s.Retry = RetryFalse }},
		{"region env", []string{"jobvm/region=europe-west4/env=Staging/zone=europe-west4-b"}, func(s *Spec) {
			s.Region, s.Env, s.Zone = "europe-west4", "staging", "europe-west4-b"
		}},
		{"image alias", []string{"jobvm/image=Full"}, func(s *Spec) { s.Image = "full" }},
		{"image path", []string{"jobvm", "image=projects/P/global/images/family/F"}, func(s *Spec) {
			s.Image = "projects/P/global/images/family/F"
		}},
		{"RunsOn image id sets the arch", []string{"jobvm/image=ubuntu24-full-arm64"}, func(s *Spec) {
			s.Image, s.Arch = "ubuntu24-full-arm64", "arm64"
		}},
		{"RunsOn image id and the same arch", []string{"jobvm/arch=x64/image=ubuntu24-full-x64"}, func(s *Spec) {
			s.Image = "ubuntu24-full-x64"
		}},
		{"slim image id sets the arch", []string{"jobvm/image=ubuntu26-slim-arm64"}, func(s *Spec) {
			s.Image, s.Arch = "ubuntu26-slim-arm64", "arm64"
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.labels)
			if err != nil {
				t.Fatal(err)
			}
			want := Defaults()
			tc.want(&want)
			if got != want {
				t.Errorf("got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	if _, err := Parse([]string{"ubuntu-latest"}); !errors.Is(err, ErrNotJobVM) {
		t.Errorf("want ErrNotJobVM, got %v", err)
	}
	if _, err := Parse([]string{"cpu=8"}); !errors.Is(err, ErrNotJobVM) {
		t.Errorf("key=value alone must not match, got %v", err)
	}
	for _, l := range []string{"jobvm/cpu=x", "jobvm/nope=1", "jobvm/spot=maybe", "jobvm/cpu", "jobvm/arch=mips", "jobvm/disk=5", "jobvm/isolation=none",
		"jobvm/cpu=8+4", "jobvm/cpu=+4", "jobvm/ram=x+", "jobvm/family=c4**", "jobvm/family=", "jobvm/family=n2d+",
		"jobvm/extras=gpu", "jobvm/extras=tmpfs+local-ssd", "jobvm/gpu=k80", "jobvm/gpu=l4:0", "jobvm/gpu=l4:x",
		"jobvm/sticky=Bad_Name", "jobvm/sticky=a:5", "jobvm/sticky-save=always", "jobvm/sticky=deps/sticky-save=never",
		"jobvm/sticky=deps/sticky-save=", "jobvm/sticky=deps/sticky-save=true", "jobvm/retry=maybe", "jobvm/region=us central",
		"jobvm/region=us-east1/zone=us-central1-a", "jobvm/env=" + strings.Repeat("e", 33),
		"jobvm/worker-pool=", "jobvm/worker-pool=p1+!p2", "jobvm/worker-pool=Bad_Name", "jobvm/worker-pool=p1+",
		"jobvm/image=", "jobvm/arch=arm64/image=ubuntu24-full-x64", "jobvm/image=ubuntu24-full-x64/arch=arm64"} {
		if _, err := Parse([]string{l}); err == nil {
			t.Errorf("%s: want error", l)
		}
	}
}

func TestRAMDefault(t *testing.T) {
	s := Defaults()
	s.CPU = 8
	if s.RAM() != 32 {
		t.Errorf("RAM() = %d", s.RAM())
	}
}

func TestRanges(t *testing.T) {
	s, _ := Parse([]string{"jobvm/cpu=4+8"})
	if lo, hi := s.CPURange(); lo != 4 || hi != 8 {
		t.Errorf("CPURange %d %d", lo, hi)
	}
	if lo, hi := s.RAMRange(8); lo != 32 || hi != 32 {
		t.Errorf("RAMRange default %d %d", lo, hi)
	}
	s, _ = Parse([]string{"jobvm/ram=16+"})
	if lo, hi := s.RAMRange(2); lo != 16 || hi != -1 {
		t.Errorf("RAMRange open %d %d", lo, hi)
	}
	s, _ = Parse([]string{"jobvm/ram=16+64"})
	if lo, hi := s.RAMRange(2); lo != 16 || hi != 64 {
		t.Errorf("RAMRange %d %d", lo, hi)
	}
	if got := s.Families(); got != nil {
		t.Errorf("Families %v", got)
	}
	s, _ = Parse([]string{"jobvm/family=c3d+c4*"})
	if got := strings.Join(s.Families(), ","); got != "c3d,c4*" {
		t.Errorf("Families %v", got)
	}
	if !s.RetryOnInterruption() {
		t.Error("default retry")
	}
}

func TestOddCPUInRange(t *testing.T) {
	// A range can start at an odd count; the catalog picks a valid shape.
	if _, err := Parse([]string{"jobvm/cpu=3+8"}); err != nil {
		t.Error(err)
	}
}

// ram=auto: the controller picks the memory from the job history
// (launcher/autoram.go). A bad value is a parse error.
func TestRAMAuto(t *testing.T) {
	for _, tc := range []struct {
		ls      []string
		ram     int
		auto    bool
		wantErr string
	}{
		{[]string{"jobvm/ram=auto"}, 0, true, ""},
		{[]string{"jobvm/ram=AUTO"}, 0, true, ""},
		{[]string{"jobvm/memory=auto"}, 0, true, ""},
		{[]string{"jobvm", "ram=auto"}, 0, true, ""},
		{[]string{"jobvm/cpu=4/ram=auto"}, 0, true, ""},
		{[]string{"jobvm/cpu=auto/ram=auto"}, 0, true, ""},
		// A later ram= with a number wins, and the other way round.
		{[]string{"jobvm/ram=auto/ram=16"}, 16, false, ""},
		{[]string{"jobvm/ram=16/ram=auto"}, 0, true, ""},
		// Bad values.
		{[]string{"jobvm/ram=autox"}, 0, false, "or auto (ram=auto)"},
		{[]string{"jobvm/ram=auto+8"}, 0, false, "or auto (ram=auto)"},
		{[]string{"jobvm/ram=lots"}, 0, false, "ram must be an integer"},
		{[]string{"jobvm/ram="}, 0, false, "or auto"},
		{[]string{"jobvm/ram=auto/type=n2d-standard-4"}, 0, false, "ram=auto does not work with type="},
		{[]string{"jobvm/ram=auto/runtime=serverless"}, 0, false, "does not support ram=auto"},
	} {
		s, err := Parse(tc.ls)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%v: error %v, want %q", tc.ls, err, tc.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: %v", tc.ls, err)
			continue
		}
		if s.RAMGB != tc.ram || s.RAMMax != 0 || s.RAMAuto != tc.auto {
			t.Errorf("%v: ram %d max %d auto %v, want %d 0 %v", tc.ls, s.RAMGB, s.RAMMax, s.RAMAuto, tc.ram, tc.auto)
		}
	}
}

// cpu=auto: the controller picks the vCPU count from the job history
// (launcher/autocpu.go). The CPU value stays the fallback.
func TestCPUAuto(t *testing.T) {
	for _, tc := range []struct {
		ls      []string
		cpu     int
		cpuMax  int
		auto    bool
		wantErr bool
	}{
		{[]string{"jobvm/cpu=auto"}, 2, -1, true, false},
		{[]string{"jobvm/cpu=AUTO"}, 2, -1, true, false},
		{[]string{"jobvm/cpu=4/cpu=auto"}, 4, -1, true, false},
		{[]string{"jobvm/cpu=2+8/cpu=auto"}, 2, 8, true, false},
		{[]string{"jobvm", "cpu=auto"}, 2, -1, true, false},
		// A later cpu= with a number wins.
		{[]string{"jobvm/cpu=auto/cpu=8"}, 8, 0, false, false},
		{[]string{"jobvm/cpu=auto/type=n2d-standard-4"}, 0, 0, false, true},
	} {
		s, err := Parse(tc.ls)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%v: no error", tc.ls)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: %v", tc.ls, err)
			continue
		}
		if s.CPU != tc.cpu || s.CPUMax != tc.cpuMax || s.CPUAuto != tc.auto {
			t.Errorf("%v: cpu %d max %d auto %v, want %d %d %v", tc.ls, s.CPU, s.CPUMax, s.CPUAuto, tc.cpu, tc.cpuMax, tc.auto)
		}
	}
}

func TestEnvOf(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"jobvm/cpu=2/env=Test"}, "test"},
		{[]string{"jobvm", "env=test"}, "test"},
		{[]string{"jobvm/cpus=4/env=test"}, "test"}, // another part is wrong
		{[]string{"jobvm/nokey/env=test"}, "test"},
		{[]string{"jobvm/cpu=2"}, ""},
		{[]string{"jobvm/env=te$t"}, ""},
		{[]string{"jobvm/env=a/env=b"}, "b"},
		{[]string{"ubuntu-latest", "env=test"}, ""},
	} {
		if got := EnvOf(c.in); got != c.want {
			t.Errorf("EnvOf(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNearMiss(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"self-hosted", "JobVM-cpu=2"}, "JobVM-cpu=2"},
		{[]string{"jobvm:cpu=2"}, "jobvm:cpu=2"},
		{[]string{"jobvm/cpu=2", "jobvm-x"}, ""},
		{[]string{"ubuntu-latest"}, ""},
	} {
		if got := NearMiss(c.in); got != c.want {
			t.Errorf("NearMiss(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// EnvOf agrees with Parse on each label set that Parse takes. An error of
// another part does not hide the env=.
func TestEnvOfAgreesWithParse(t *testing.T) {
	for _, l := range [][]string{
		{"jobvm"}, {"jobvm/env=a"}, {"jobvm/ENV = B "}, {"jobvm", "env=c"}, {"JobVM/cpu=2/Env=d", "env=e"},
		{"runs-on=1/cpu=2/env=f"}, {"runs-on=1", "env=g"}, {"runs-on=1/pool=x/env=h"}, {"jobvm/env=a/env=b"}, {"jobvm", "envs=x"},
	} {
		s, err := Parse(l)
		if err != nil {
			if !strings.Contains(strings.Join(l, " "), "envs=") {
				t.Errorf("Parse(%q): %v", l, err)
			}
			continue
		}
		if got := EnvOf(l); got != s.Env {
			t.Errorf("EnvOf(%q) = %q, Parse gives %q", l, got, s.Env)
		}
	}
	for _, l := range [][]string{
		{"runs-on=1/nokey/env=test"},          // the RunsOn reader stops at the bad part
		{"jobvm/env=test", "runs-on=1/cpu=2"}, // two kinds of labels
		{"jobvm/cpu=x/env=test"}, {"jobvm/=/env=test"},
	} {
		if got := EnvOf(l); got != "test" {
			t.Errorf("EnvOf(%q) = %q, want test", l, got)
		}
	}
}
