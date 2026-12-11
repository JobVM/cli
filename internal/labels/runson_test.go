// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	SetLogger(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// The label strings come from the RunsOn docs, read 2026-11-21:
//   - https://runs-on.com/configuration/job-labels/
//   - https://runs-on.com/runners/linux/
//   - https://runs-on.com/docs/runners/capabilities/local-storage-nvme/
//   - https://runs-on.com/docs/control-plane/environments/
//
// GitHub replaces ${{ github.run_id }} before JobVM gets the label, so the
// tests use a number.
func TestParseRunsOn(t *testing.T) {
	tests := []struct {
		name   string
		labels []string
		want   func(*Spec)
	}{
		{"runner preset", []string{"runs-on=12345/runner=2cpu-linux-x64"}, func(s *Spec) { s.Runner = "2cpu-linux-x64" }},
		{"runner preset arm64", []string{"runs-on=12345/runner=16cpu-linux-arm64"}, func(s *Spec) { s.Runner = "16cpu-linux-arm64" }},
		{"runner 1cpu", []string{"runs-on=12345/runner=1cpu-linux-x64"}, func(s *Spec) { s.Runner = "1cpu-linux-x64" }},
		{"custom runner", []string{"runs-on=12345/runner=cheap"}, func(s *Spec) { s.Runner = "cheap" }},
		{"env staging", []string{"runs-on=12345/runner=2cpu-linux-x64/env=staging"}, func(s *Spec) {
			s.Runner, s.Env = "2cpu-linux-x64", "staging"
		}},
		{"fleet form", []string{"runs-on/fleet=linux-small/env=production"}, func(s *Spec) { s.Fleet, s.Env = "linux-small", "production" }},
		{"pool without id", []string{"runs-on/pool=small-x64"}, func(s *Spec) { s.Fleet = "small-x64" }},
		{"pool ignores other keys", []string{"runs-on=12345/pool=small-x64/cpu=8/family=c7a"}, func(s *Spec) { s.Fleet = "small-x64" }},
		{"cpu ram range", []string{"runs-on=12345/cpu=4+16/ram=16+64"}, func(s *Spec) { s.CPU, s.CPUMax, s.RAMGB, s.RAMMax = 4, 16, 16, 64 }},
		{"comma separator", []string{"runs-on=12345,cpu=4,ram=16,family=m8a+m8i-flex,image=ubuntu22-full-x64"}, func(s *Spec) {
			s.CPU, s.RAMGB, s.Family, s.Image = 4, 16, "n2d+c3d+n2+n4", "ubuntu22-full-x64"
		}},
		{"array form", []string{"runs-on=12345", "cpu=4", "family=c7a"}, func(s *Spec) { s.CPU, s.Family = 4, "c3d+c4d" }},
		{"array form with other labels", []string{"self-hosted", "runs-on=12345", "ram=16"}, func(s *Spec) { s.RAMGB = 16 }},
		{"run id with suffix", []string{"runs-on=12345-2/cpu=8"}, func(s *Spec) { s.CPU = 8 }},
		{"family exact type gives cpu", []string{"runs-on=12345/family=c8a.2xlarge"}, func(s *Spec) { s.CPU, s.Family = 8, "c3d+c4d" }},
		{"family large", []string{"runs-on=12345/family=c8a.large/cpu=4"}, func(s *Spec) { s.CPU, s.Family = 4, "c3d+c4d" }},
		{"family any maker", []string{"runs-on=12345/family=c8+m8"}, func(s *Spec) { s.Family = "c3d+c3+c4d+c4+n2d+n2+n4" }},
		{"family wildcard", []string{"runs-on=12345/family=m8i.*+m8a"}, func(s *Spec) { s.Family = "n2+n4+n2d+c3d" }},
		{"family r and m", []string{"runs-on=12345/family=m7i+r7a"}, func(s *Spec) { s.Family = "n2+n4+n2d+c3d" }},
		{"family burstable", []string{"runs-on=12345/family=t8i"}, func(s *Spec) { s.Family = "e2+t2d" }},
		{"graviton sets arm64", []string{"runs-on=12345/family=m8g"}, func(s *Spec) { s.Family, s.Arch = "c4a", "arm64" }},
		{"graviton burstable", []string{"runs-on=12345/family=t4g"}, func(s *Spec) { s.Family, s.Arch = "t2a+c4a", "arm64" }},
		{"arm image chooses arm families", []string{"runs-on=12345/family=c8+m8/image=ubuntu24-full-arm64"}, func(s *Spec) {
			s.Family, s.Arch, s.Image = "c4a", "arm64", "ubuntu24-full-arm64"
		}},
		{"nvme family", []string{"runs-on=12345/family=i7ie.2xlarge/image=ubuntu24-full-x64"}, func(s *Spec) {
			s.Family, s.CPU, s.Extras.LocalSSD, s.Image = "n2+c3", 8, true, "ubuntu24-full-x64"
		}},
		{"nvme d family", []string{"runs-on=12345/family=m8id*"}, func(s *Spec) { s.Family, s.Extras.LocalSSD = "n2+n4", true }},
		{"tmpfs wins over nvme", []string{"runs-on=12345/family=m6id/extras=tmpfs"}, func(s *Spec) { s.Family, s.Extras.Tmpfs = "n2+n4", true }},
		{"gpu family", []string{"runs-on=12345/family=g6.xlarge"}, func(s *Spec) { s.GPU, s.GPUCount = "l4", 1 }},
		{"gcp family kept", []string{"runs-on=12345/family=c3d+n2d+c4*"}, func(s *Spec) { s.Family = "c3d+n2d+c4*" }},
		{"unknown family uses defaults", []string{"runs-on=12345/family=mac2/cpu=4"}, func(s *Spec) { s.CPU = 4 }},
		{"nested-virt bare", []string{"runs-on=12345/family=c8i+m8i+r8i/cpu=2+4/nested-virt/image=windows25-full-x64"}, func(s *Spec) {
			s.Family, s.CPU, s.CPUMax, s.Extras.NestedVirt, s.Image, s.OS = "c3+c4+n2+n4", 2, 4, true, "windows25-full-x64", OSWindows
		}},
		{"nested-virt false", []string{"runs-on=12345/nested-virt=false"}, func(*Spec) {}},
		{"nested-virt array", []string{"runs-on=12345", "nested-virt"}, func(s *Spec) { s.Extras.NestedVirt = true }},
		{"spot true keeps the install default", []string{"runs-on=12345/spot=true"}, func(*Spec) {}},
		{"spot false", []string{"runs-on=12345/spot=false"}, func(s *Spec) { s.SetStrategy(StrategyOnDemand) }},
		{"spot pco", []string{"runs-on=12345/spot=pco"}, func(s *Spec) { s.SetStrategy(StrategyPriceCapacity) }},
		{"spot price-capacity-optimized", []string{"runs-on=12345/spot=price-capacity-optimized"}, func(s *Spec) { s.SetStrategy(StrategyPriceCapacity) }},
		{"spot lowest-price", []string{"runs-on=12345/spot=lowest-price"}, func(s *Spec) { s.SetStrategy(StrategySpotFirst) }},
		{"spot lp", []string{"runs-on=12345/spot=lp"}, func(s *Spec) { s.SetStrategy(StrategySpotFirst) }},
		{"spot co", []string{"runs-on=12345/spot=co"}, func(s *Spec) { s.SetStrategy(StrategyPriceCapacity) }},
		{"spot cop", []string{"runs-on=12345/spot=capacity-optimized-prioritized"}, func(s *Spec) { s.SetStrategy(StrategyPriceCapacity) }},
		{"spot jobvm name", []string{"runs-on=12345/spot=spot-only"}, func(s *Spec) { s.SetStrategy(StrategySpotOnly) }},
		{"volume size", []string{"runs-on=12345/volume=80gb"}, func(s *Spec) { s.DiskGB, s.DiskSet = 80, true }},
		{"volume full", []string{"runs-on=12345/volume=80gb:gp3:125mbs:3000iops"}, func(s *Spec) { s.DiskGB, s.DiskSet = 80, true }},
		{"volume any order", []string{"runs-on=12345/volume=100gb:gp3:500mbs:4000iops"}, func(s *Spec) { s.DiskGB, s.DiskSet = 100, true }},
		{"volume without size", []string{"runs-on=12345/volume=gp3:750mbs:4000iops"}, func(*Spec) {}},
		{"volume io2", []string{"runs-on=12345/volume=200gb:io2"}, func(s *Spec) { s.DiskGB, s.DiskSet = 200, true }},
		{"disk deprecated", []string{"runs-on=12345/disk=large"}, func(*Spec) {}},
		{"ami ignored", []string{"runs-on=12345/ami=ami-0123456789abcdef0"}, func(*Spec) {}},
		{"extras", []string{"runs-on=12345/extras=s3-cache+ecr-cache+ecr-pull-through+tmpfs+efs+otel"}, func(s *Spec) {
			s.Extras = Extras{DockerCache: true, Tmpfs: true, OTel: true, Cache: true}
		}},
		{"extras new", []string{"runs-on=12345/extras=git-cache+apt-cache+diagnostics+s3-cache"}, func(s *Spec) { s.Extras.Cache = true }},
		{"extras jobvm no-git-cache", []string{"runs-on=12345/extras=no-git-cache"}, func(s *Spec) { s.Extras.NoGitCache = true }},
		{"extras jobvm no-tar-wrapper", []string{"runs-on=12345/extras=no-tar-wrapper+no-zstd-wrapper"}, func(s *Spec) { s.Extras.NoTarWrapper, s.Extras.NoZstdWrapper = true, true }},
		{"extras jobvm container-tar-wrapper", []string{"runs-on=12345/extras=container-tar-wrapper"}, func(s *Spec) { s.Extras.ContainerTarWrapper = true }},
		{"extras jobvm thp-madvise", []string{"runs-on=12345/extras=thp-madvise"}, func(s *Spec) { s.Extras.THPMadvise = true }},
		{"extras jobvm docker-nosync", []string{"runs-on=12345/extras=docker-nosync"}, func(s *Spec) { s.Extras.DockerNosync = true }},
		{"extras s3-cache", []string{"runs-on=12345/extras=s3-cache"}, func(s *Spec) { s.Extras.Cache = true }},
		{"extras jobvm no-cache", []string{"runs-on=12345/extras=no-cache"}, func(s *Spec) { s.Extras.NoCache = true }},
		{"extras jobvm unsafe-io", []string{"runs-on=12345/extras=unsafe-io"}, func(s *Spec) { s.Extras.UnsafeIO = true }},
		{"extras jobvm obi", []string{"runs-on=12345/extras=obi"}, func(s *Spec) { s.Extras.OBI = true }},
		{"ssd", []string{"runs-on=12345/ssd=true"}, func(s *Spec) { s.Extras.LocalSSD = true }},
		{"private", []string{"runs-on=12345/private=true"}, func(s *Spec) { s.Private = true }},
		{"private false", []string{"runs-on=12345/private=false"}, func(*Spec) {}},
		{"debug", []string{"runs-on=12345/debug=true"}, func(s *Spec) { s.DebugMinutes = DefaultDebugMinutes }},
		{"ssh retry", []string{"runs-on=12345/ssh=false/retry=false"}, func(s *Spec) { s.Retry = RetryFalse }},
		{"aws region ignored", []string{"runs-on=12345/region=eu-west-1"}, func(*Spec) {}},
		{"gcp region kept", []string{"runs-on=12345/region=europe-west4"}, func(s *Spec) { s.Region = "europe-west4" }},
		{"sticky", []string{"runs-on=12345/sticky=build-cache:30gb"}, func(s *Spec) { s.Sticky, s.StickyGB = "build-cache", 30 }},
		{"sticky without name", []string{"runs-on=12345/sticky=30gb"}, func(s *Spec) { s.Sticky, s.StickyGB = "default", 30 }},
		{"sticky with type", []string{"runs-on=12345/sticky=deps:100gb:gp3:250mbs"}, func(s *Spec) { s.Sticky, s.StickyGB = "deps", 100 }},
		{"jobvm key in a runs-on label", []string{"runs-on=12345/gpu=l4:2"}, func(s *Spec) { s.GPU, s.GPUCount = "l4", 2 }},
		{"upper case", []string{"Runs-On=12345/CPU=4/Family=M7A"}, func(s *Spec) { s.CPU, s.Family = 4, "n2d+c3d" }},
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
			if !IsJobVM(tc.labels) {
				t.Error("IsJobVM is false")
			}
		})
	}
}

func TestParseRunsOnErrors(t *testing.T) {
	tests := []struct {
		labels []string
		want   string
	}{
		{[]string{"runs-on=1/foo=bar"}, `unknown key "foo"`},
		{[]string{"runs-on=1/cpu=many"}, "cpu must be an integer"},
		{[]string{"runs-on=1/private=always"}, "private must be true or false"},
		{[]string{"runs-on=1/volume=80gb:fast"}, `volume part "fast"`},
		{[]string{"runs-on=1/spot=maybe"}, "spot must be"},
		{[]string{"runs-on=1/flag"}, `part "flag" has no '='`},
		{[]string{"jobvm/cpu=4", "runs-on=1/cpu=8"}, "a jobvm label and a runs-on label"},
		{[]string{"runs-on=1/ssd=true/extras=tmpfs"}, "tmpfs and local-ssd exclude each other"},
	}
	for _, tc := range tests {
		_, err := Parse(tc.labels)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: got %v, want %q", tc.labels, err, tc.want)
		}
	}
}

func TestRunsOnNotJobVM(t *testing.T) {
	// The bare label "runs-on" is not in the RunsOn docs.
	for _, l := range [][]string{{"runs-on"}, {"ubuntu-latest"}, {"runs-onx=1/cpu=4"}, {"cpu=4", "runs-on-foo"}} {
		if _, err := Parse(l); !errors.Is(err, ErrNotJobVM) {
			t.Errorf("%v: got %v", l, err)
		}
		if IsJobVM(l) {
			t.Errorf("%v: IsJobVM", l)
		}
	}
}

func TestRunsOnOptOut(t *testing.T) {
	SetRunsOn(false)
	defer SetRunsOn(true)
	for _, l := range [][]string{{"runs-on=1/runner=2cpu-linux-x64"}, {"runs-on/fleet=x"}, {"runs-on=1", "cpu=4"}} {
		if _, err := Parse(l); !errors.Is(err, ErrNotJobVM) {
			t.Errorf("%v: got %v", l, err)
		}
		if IsJobVM(l) || len(Parts(l)) != 0 {
			t.Errorf("%v: still a JobVM job", l)
		}
	}
	// JobVM labels do not change.
	if s, err := Parse([]string{"jobvm/cpu=8/spot=false"}); err != nil || s.CPU != 8 || s.Spot {
		t.Errorf("jobvm label: %+v %v", s, err)
	}
	// With RunsOn labels off, a runs-on label next to a jobvm label is a
	// separate key=value label, as before: the key runs-on is not known.
	if _, err := Parse([]string{"jobvm/cpu=8", "runs-on=1/cpu=4"}); err == nil || !strings.Contains(err.Error(), `unknown key "runs-on"`) {
		t.Errorf("jobvm and runs-on labels: %v", err)
	}
	if RunsOnEnabled() {
		t.Error("RunsOnEnabled is true")
	}
}

func TestRunsOnParts(t *testing.T) {
	got := Parts([]string{"runs-on=1/runner=4cpu-linux-x64/family=m7a/volume=120gb/spot=pco/extras=ecr-cache"})
	want := [][2]string{{"runner", "4cpu-linux-x64"}, {"family", "n2d+c3d"}, {"disk", "120"}, {"spot", "price-capacity"}, {"extras", "docker-cache"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	// JobVM parts do not change.
	got = Parts([]string{"jobvm/runner=4cpu-linux-x64/cpu=8", "ram=32"})
	want = [][2]string{{"runner", "4cpu-linux-x64"}, {"cpu", "8"}, {"ram", "32"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

func TestRunsOnNotes(t *testing.T) {
	_, notes, err := translateRunsOn(strings.Split(
		"debug=true/ami=ami-1/extras=s3-cache+efs+foo/family=mac2+m7a/volume=80gb:io2:500mbs/region=us-east-1/disk=large", "/"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, n := range notes {
		ids = append(ids, n.ID)
	}
	want := []string{"ami", "extra-efs", "extra-unknown-foo", "family-unknown-mac2",
		"volume-type-io2", "volume-perf", "region-aws", "disk-large"}
	if !slices.Equal(ids, want) {
		t.Errorf("notes %v\nwant  %v", ids, want)
	}
}

// TestJobVMLabelsUnchanged checks that the jobvm label keys keep their
// meaning: the RunsOn map applies only to runs-on labels.
func TestJobVMLabelsUnchanged(t *testing.T) {
	s, err := Parse([]string{"jobvm/family=c4/spot=true/disk=200"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Family != "c4" || s.SpotStrategy != StrategySpotFirst || s.DiskGB != 200 {
		t.Errorf("%+v", s)
	}
	for _, l := range []string{"jobvm/spot=pco", "jobvm/volume=80gb", "jobvm/extras=s3-cache"} {
		if _, err := Parse([]string{l}); err == nil {
			t.Errorf("%s: no error; RunsOn keys must not leak into jobvm labels", l)
		}
	}
}

// A runner of a repository config can have "_" and "." in its name
// (https://runs-on.com/docs/runners/labels/: runner=docker_with_ipv6).
func TestRunnerRefOfRepoConfig(t *testing.T) {
	s, err := Parse([]string{"runs-on=1/runner=Docker_With_IPv6.v2"})
	if err != nil || s.Runner != "docker_with_ipv6.v2" {
		t.Errorf("runner %q, err %v", s.Runner, err)
	}
	for _, bad := range []string{"jobvm/runner=-x", "jobvm/runner=a!b", "jobvm/fleet=a_b"} {
		if _, err := Parse([]string{bad}); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	parts, _, err := FromRunsOn([]string{"cpu=2+4", "volume=80gb:gp3", "spot=capacity-optimized", "family=n2d"})
	if err != nil || strings.Join(parts, " ") != "cpu=2+4 disk=80 spot=price-capacity family=n2d" {
		t.Errorf("FromRunsOn %v %v", parts, err)
	}
}
