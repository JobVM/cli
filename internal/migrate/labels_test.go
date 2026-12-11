// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package migrate

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

func TestMapLabels(t *testing.T) {
	tests := []struct {
		in     []string
		opt    Options
		want   string // the new label; "" when not mapped
		source string
		reason string // a part of the reason when not mapped
		note   string // a part of the notes when mapped
	}{
		// GitHub-hosted.
		{in: []string{"ubuntu-latest"}, want: "jobvm/cpu=2", source: SourceGitHub, note: "--standard-cpu"},
		{in: []string{"Ubuntu-Latest"}, want: "jobvm/cpu=2", source: SourceGitHub},
		{in: []string{"ubuntu-24.04"}, opt: Options{StandardCPU: 4}, want: "jobvm/cpu=4", source: SourceGitHub},
		{in: []string{"ubuntu-22.04"}, want: "jobvm/cpu=2", source: SourceGitHub, note: "24.04"},
		{in: []string{"ubuntu-24.04-arm"}, want: "jobvm/arch=arm64/cpu=2", source: SourceGitHub},
		{in: []string{"ubuntu-22.04-arm"}, want: "jobvm/arch=arm64/cpu=2", source: SourceGitHub, note: "24.04"},
		{in: []string{"ubuntu-latest"}, opt: Options{FullImage: true}, want: "jobvm/image=full/cpu=2", source: SourceGitHub},
		{in: []string{"ubuntu-latest-4-cores"}, want: "jobvm/cpu=4", source: SourceGitHub, note: "larger runner"},
		{in: []string{"ubuntu-24.04-8core"}, want: "jobvm/cpu=8", source: SourceGitHub},
		{in: []string{"ubuntu-latest-16-cores"}, want: "jobvm/cpu=16", source: SourceGitHub},
		{in: []string{"ubuntu-24.04-arm-4-core"}, want: "jobvm/arch=arm64/cpu=4", source: SourceGitHub},
		{in: []string{"windows-latest"}, reason: "Windows"},
		{in: []string{"windows-8-cores"}, reason: "Windows"},
		{in: []string{"macos-14"}, reason: "macOS"},
		{in: []string{"macos-latest-xlarge"}, reason: "macOS"},

		// RunsOn.
		{in: []string{"runs-on=${{ github.run_id }}/runner=2cpu-linux-x64"}, want: "jobvm/runner=2cpu-linux-x64", source: SourceRunsOn, note: "optional"},
		{in: []string{"runs-on=${{ github.run_id }},cpu=4,ram=16"}, want: "jobvm/cpu=4/ram=16", source: SourceRunsOn},
		{in: []string{"runs-on=${{ github.run_id }}", "cpu=4"}, want: "jobvm/cpu=4", source: SourceRunsOn},
		{in: []string{"runs-on=${{ github.run_id }}/cpu=${{ matrix.cpu }}"}, reason: "expression"},
		{in: []string{"runs-on=${{ github.run_id }}", "my-label"}, reason: "my-label"},

		// Blacksmith.
		{in: []string{"blacksmith-2vcpu-ubuntu-2404"}, want: "jobvm/cpu=2", source: SourceBlacksmith},
		{in: []string{"blacksmith-4vcpu-ubuntu-2204"}, want: "jobvm/cpu=4", source: SourceBlacksmith, note: "24.04"},
		{in: []string{"blacksmith-32vcpu-ubuntu-2404-arm"}, want: "jobvm/arch=arm64/cpu=32", source: SourceBlacksmith},
		{in: []string{"blacksmith-4vcpu-windows-2025"}, reason: "Blacksmith"},

		// WarpBuild.
		{in: []string{"warp-ubuntu-latest-x64-2x"}, want: "jobvm/cpu=2", source: SourceWarpBuild},
		{in: []string{"warp-ubuntu-2404-x64-4x"}, want: "jobvm/cpu=4", source: SourceWarpBuild},
		{in: []string{"warp-ubuntu-latest-arm64-8x"}, want: "jobvm/arch=arm64/cpu=8", source: SourceWarpBuild},
		{in: []string{"warp-macos-14-arm64-6x"}, reason: "WarpBuild"},

		// Namespace.
		{in: []string{"nscloud-ubuntu-22.04-amd64-4x16"}, want: "jobvm/cpu=4/ram=16", source: SourceNamespace, note: "24.04"},
		{in: []string{"nscloud-ubuntu-24.04-arm64-8x32"}, want: "jobvm/arch=arm64/cpu=8/ram=32", source: SourceNamespace},
		{in: []string{"namespace-profile-linux"}, reason: "profile"},

		// Ubicloud.
		{in: []string{"ubicloud"}, want: "jobvm/cpu=2", source: SourceUbicloud},
		{in: []string{"ubicloud-standard-2"}, want: "jobvm/cpu=2", source: SourceUbicloud},
		{in: []string{"ubicloud-standard-4-arm"}, want: "jobvm/arch=arm64/cpu=4", source: SourceUbicloud},
		{in: []string{"ubicloud-standard-8-ubuntu-2404"}, want: "jobvm/cpu=8", source: SourceUbicloud},
		{in: []string{"ubicloud-standard-8-ubuntu-2204"}, want: "jobvm/cpu=8", source: SourceUbicloud, note: "24.04"},
		{in: []string{"ubicloud-arm"}, want: "jobvm/arch=arm64/cpu=2", source: SourceUbicloud},
		{in: []string{"ubicloud-standard-16-arm-ubuntu-2604"}, want: "jobvm/arch=arm64/cpu=16", source: SourceUbicloud, note: "26.04"},
		{in: []string{"ubicloud-gpu"}, reason: "Ubicloud"},

		// Depot.
		{in: []string{"depot-ubuntu-latest"}, want: "jobvm/cpu=2", source: SourceDepot},
		{in: []string{"depot-ubuntu-24.04"}, want: "jobvm/cpu=2", source: SourceDepot},
		{in: []string{"depot-ubuntu-24.04-4"}, want: "jobvm/cpu=4", source: SourceDepot},
		{in: []string{"depot-ubuntu-24.04-arm-8"}, want: "jobvm/arch=arm64/cpu=8", source: SourceDepot},
		{in: []string{"depot-ubuntu-22.04-8"}, want: "jobvm/cpu=8", source: SourceDepot, note: "24.04"},
		{in: []string{"depot-macos-latest"}, reason: "Depot"},

		// BuildJet (docs/migrate/buildjet.md).
		{in: []string{"buildjet-4vcpu-ubuntu-2204"}, want: "jobvm/cpu=4", source: SourceBuildJet},
		{in: []string{"buildjet-32vcpu-ubuntu-2204"}, want: "jobvm/cpu=32/ram=64", source: SourceBuildJet},
		{in: []string{"buildjet-4vcpu-ubuntu-2204-arm"}, want: "jobvm/arch=arm64/cpu=4", source: SourceBuildJet},

		// Backmesh.
		{in: []string{"backmesh-ubuntu-2404-4vcpu"}, want: "jobvm/cpu=4", source: SourceBackmesh},
		{in: []string{"backmesh-ubuntu-2404-kvm-4vcpu"}, reason: "Backmesh"},

		// Cirrus Runners (docs/migrate/cirrus.md).
		{in: []string{"ghcr.io/cirruslabs/ubuntu-runner-amd64:24.04-md"}, want: "jobvm/cpu=8/ram=24+", source: SourceCirrus},
		{in: []string{"ghcr.io/cirruslabs/ubuntu-runner-arm64:24.04-sm"}, want: "jobvm/arch=arm64/cpu=2/ram=6+", source: SourceCirrus},
		{in: []string{"ghcr.io/cirruslabs/macos-runner:tahoe"}, reason: "macOS"},

		// gcrunner (docs/migrate/gcrunner.md).
		{in: []string{"gcrunner=${{ github.run_id }}"}, want: "jobvm/cpu=2", source: SourceGCRunner},
		{in: []string{"gcrunner=${{ github.run_id }}/machine=c3-standard-8/disk=200gb"}, want: "jobvm/type=c3-standard-8/disk=200", source: SourceGCRunner},
		{in: []string{"gcrunner=${{ github.run_id }}/zone=x"}, reason: "zone"},

		// Several labels.
		{in: []string{"self-hosted", "linux", "x64", "blacksmith-4vcpu-ubuntu-2404"}, want: "jobvm/cpu=4", source: SourceBlacksmith},
		{in: []string{"self-hosted", "linux"}, reason: "no known"},
		{in: []string{"self-hosted", "gpu", "blacksmith-4vcpu-ubuntu-2404"}, reason: "gpu"},
		{in: []string{"ubuntu-latest", "depot-ubuntu-24.04"}, reason: "more than one"},

		// Not mapped and unchanged.
		{in: []string{"${{ matrix.os }}"}, reason: "expression"},
		{in: []string{"my-runner"}, reason: "not known"},

		// --from filters the sources.
		{in: []string{"ubuntu-latest"}, opt: Options{From: map[string]bool{SourceDepot: true}}},
	}
	for _, tc := range tests {
		name := strings.Join(tc.in, ",")
		r := MapLabels(tc.in, tc.opt)
		switch {
		case tc.want != "":
			if r.Status != Mapped || r.Label != tc.want || r.Source != tc.source {
				t.Errorf("%s: got %+v, want %s from %s", name, r, tc.want, tc.source)
				continue
			}
			if tc.note != "" && !strings.Contains(strings.Join(r.Notes, " "), tc.note) {
				t.Errorf("%s: notes %q do not contain %q", name, r.Notes, tc.note)
			}
		case tc.reason != "":
			if r.Status != NotMapped || !strings.Contains(r.Reason, tc.reason) {
				t.Errorf("%s: got %+v, want not mapped with %q", name, r, tc.reason)
			}
		default:
			if r.Status != Unchanged {
				t.Errorf("%s: got %+v, want unchanged", name, r)
			}
		}
	}
}

func TestMapLabelsAlreadyJobVM(t *testing.T) {
	for _, in := range [][]string{{"jobvm/cpu=4"}, {"jobvm", "cpu=4"}, {"JobVM/cpu=2"}} {
		if r := MapLabels(in, Options{}); r.Status != Unchanged {
			t.Errorf("%q: got %+v", in, r)
		}
	}
}

// TestMappedLabelsParse checks that each label of the table is a valid
// JobVM label for the controller parser.
func TestMappedLabelsParse(t *testing.T) {
	for _, l := range []string{
		"ubuntu-latest", "ubuntu-24.04-arm", "buildjet-32vcpu-ubuntu-2204",
		"nscloud-ubuntu-24.04-arm64-8x32", "ghcr.io/cirruslabs/ubuntu-runner-amd64:24.04-xl",
		"depot-ubuntu-24.04-arm-64",
	} {
		r := MapLabels([]string{l}, Options{})
		if r.Status != Mapped {
			t.Fatalf("%s: %+v", l, r)
		}
		if _, err := labels.Parse([]string{r.Label}); err != nil {
			t.Errorf("%s -> %s: %v", l, r.Label, err)
		}
	}
}

func TestParseFrom(t *testing.T) {
	m, err := ParseFrom("github, blacksmith")
	if err != nil || !m[SourceGitHub] || !m[SourceBlacksmith] || len(m) != 2 {
		t.Errorf("got %v, %v", m, err)
	}
	if m, err := ParseFrom(""); err != nil || m != nil {
		t.Errorf("empty: %v, %v", m, err)
	}
	if _, err := ParseFrom("github,travis"); err == nil {
		t.Error("want an error for an unknown source")
	}
}
