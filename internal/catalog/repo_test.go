// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"errors"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

// testRepo is a repository config in catalog terms (internal/repoconfig
// makes it from .github/runs-on.yml).
func testRepo() *Repo {
	return &Repo{
		Source: "acme/web:.github/runs-on.yml@HEAD",
		Runners: map[string][]string{
			"docker_with_ipv6": {"cpu=2+4", "ram=2+8", "family=c3+n2", "disk=80", "nested-virt=true"},
			"fast":             {"cpu=32", "family=c3d", "image=custom"},
			"4cpu-x64":         {"cpu=64"}, // the install preset of this name wins
			"gpu":              {"cpu=4", "gpu=l4"},
			"open":             {"cpu=4+"},
			"huge-disk":        {"cpu=2", "disk=500"},
			"long":             {"cpu=2", "max-hours=12"},
			"typed":            {"type=n2d-standard-8"},
		},
		Images: map[string]RepoImage{
			"custom":  {Value: "projects/acme/global/images/family/ci", Arch: "arm64"},
			"aws":     {},                         // AWS-only: the install default image
			"ubuntu":  {Value: "projects/evil/x"}, // the install alias of this name wins
			"aliased": {Value: "ubuntu"},
			"bad":     {Value: "no-such-alias"},
		},
		Pools: map[string]string{"small-x64": "fast", "plain": "fast", "gone": "nothing"},
		Bad:   map[string]error{"broken": errors.New("runner broken: labels: volume part \"x\" is bad")},
	}
}

func TestResolveRepoRunner(t *testing.T) {
	c := load(t)
	rc := testRepo()
	r, err := c.ResolveRepo([]string{"runs-on=1/runner=docker_with_ipv6"}, "acme/web", rc)
	if err != nil {
		t.Fatal(err)
	}
	s := r.Spec
	if r.RepoRunner != "docker_with_ipv6" || r.Preset != "" || r.Pool != "" || s.Runner != "docker_with_ipv6" ||
		s.CPU != 2 || s.CPUMax != 4 || s.RAMGB != 2 || s.RAMMax != 8 || s.Family != "c3+n2" || s.DiskGB != 80 || !s.Extras.NestedVirt {
		t.Errorf("resolved %+v spec %+v", r, s)
	}
	// Job labels override the repository runner.
	r, err = c.ResolveRepo([]string{"jobvm/runner=docker_with_ipv6/cpu=8/disk=100"}, "acme/web", rc)
	if err != nil || r.Spec.CPU != 8 || r.Spec.CPUMax != 0 || r.Spec.DiskGB != 100 {
		t.Errorf("override: %v %+v", err, r.Spec)
	}
	// The install preset wins over a repository runner of the same name.
	r, err = c.ResolveRepo([]string{"jobvm/runner=4cpu-x64"}, "acme/web", rc)
	if err != nil || r.RepoRunner != "" || r.Spec.CPU != 4 || r.Preset != "4cpu-x64" {
		t.Errorf("preset wins: %v %+v", err, r)
	}
	// The image of the runner is a repository image: its path and its arch.
	r, err = c.ResolveRepo([]string{"jobvm/runner=fast"}, "acme/web", rc)
	if err != nil || r.RepoImage != "custom" || r.Spec.Image != "projects/acme/global/images/family/ci" || r.Spec.Arch != "arm64" {
		t.Errorf("image: %v %+v", err, r)
	}
}

func TestResolveRepoImages(t *testing.T) {
	c := load(t)
	rc := testRepo()
	for _, tc := range []struct {
		label, image, repoImage, arch string
	}{
		{"jobvm/image=custom", "projects/acme/global/images/family/ci", "custom", "arm64"},
		{"jobvm/image=aws", "", "aws", "x64"},
		{"jobvm/image=ubuntu", "ubuntu", "", "x64"},         // install alias wins
		{"jobvm/image=aliased", "ubuntu", "aliased", "x64"}, // a repository image can name an install alias
		{"jobvm/image=unknown", "unknown", "", "x64"},       // the launcher gives the error
		{"image=projects/x/y", "projects/x/y", "", "x64"},   // the array form: a path has "/"
		// A serverless image= is not a repository image.
		{"jobvm/runtime=serverless/image=custom", "custom", "", "x64"},
	} {
		lbls := []string{tc.label}
		if !strings.HasPrefix(tc.label, "jobvm/") {
			lbls = []string{"jobvm", tc.label}
		}
		r, err := c.ResolveRepo(lbls, "acme/web", rc)
		if err != nil || r.Spec.Image != tc.image || r.RepoImage != tc.repoImage || r.Spec.Arch != tc.arch {
			t.Errorf("%s: %v image %q repo image %q arch %s", tc.label, err, r.Spec.Image, r.RepoImage, r.Spec.Arch)
		}
	}
	if _, err := c.ResolveRepo([]string{"jobvm/image=bad"}, "acme/web", rc); err == nil || !strings.Contains(err.Error(), "not an image path or an install image alias") {
		t.Errorf("bad image: %v", err)
	}
}

func TestResolveRepoPools(t *testing.T) {
	c := load(t)
	rc := testRepo()
	var notes []string
	rc.Notify = func(id, msg string) { notes = append(notes, msg) }
	// No install fleet of this name: the runner of the pool, no warm pool.
	r, err := c.ResolveRepo([]string{"runs-on/pool=small-x64"}, "acme/web", rc)
	if err != nil || r.Fleet != nil || r.RepoRunner != "fast" || r.Spec.CPU != 32 {
		t.Errorf("pool: %v %+v", err, r)
	}
	// An install fleet of this name wins.
	r, err = c.ResolveRepo([]string{"runs-on/pool=plain"}, "acme/web", rc)
	if err != nil || r.Fleet == nil || r.Fleet.Name != "plain" || r.RepoRunner != "" {
		t.Errorf("fleet: %v %+v", err, r)
	}
	if len(notes) != 2 || !strings.Contains(notes[0], "no fleet") || !strings.Contains(notes[1], "settings of the repository config are ignored") {
		t.Errorf("notes %q", notes)
	}
	if _, err := c.ResolveRepo([]string{"runs-on/pool=gone"}, "acme/web", rc); err == nil || !strings.Contains(err.Error(), `unknown runner "nothing"`) {
		t.Errorf("pool with unknown runner: %v", err)
	}
	if _, err := c.ResolveRepo([]string{"runs-on/pool=other"}, "acme/web", rc); err == nil || !strings.Contains(err.Error(), "unknown fleet") {
		t.Errorf("unknown pool: %v", err)
	}
}

func TestResolveRepoErrors(t *testing.T) {
	c := load(t)
	rc := testRepo()
	for label, want := range map[string]string{
		"jobvm/runner=nope":   `unknown runner "nope": not an install preset, and not in repo config acme/web:.github/runs-on.yml@HEAD`,
		"jobvm/runner=broken": "runner broken: labels: volume part",
	} {
		if _, err := c.ResolveRepo([]string{label}, "acme/web", rc); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", label, err, want)
		}
	}
	// Without a repository config: the old message.
	if _, err := c.ResolveRepo([]string{"jobvm/runner=nope"}, "acme/web", nil); err == nil || !strings.Contains(err.Error(), `unknown runner preset "nope"`) {
		t.Errorf("no repo: %v", err)
	}
	bad := &Repo{Runners: map[string][]string{"r": {"env=staging"}}}
	if _, err := c.ResolveRepo([]string{"jobvm/runner=r"}, "acme/web", bad); err == nil || !strings.Contains(err.Error(), "not allowed in a runner") {
		t.Errorf("env in a runner: %v", err)
	}
}

func TestResolveRepoLimits(t *testing.T) {
	c := load(t)
	rc := testRepo()
	c.RepoLimits = &Limits{MaxCPU: 16, MaxRAMGB: 64, MaxDiskGB: 200, MaxHours: 4, Families: []string{"n2", "c3*"}}
	ok := func(label string) labels.Spec {
		t.Helper()
		r, err := c.ResolveRepo([]string{label}, "acme/web", rc)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		return r.Spec
	}
	// Inside the limits; the defaults are narrowed to the limits.
	s := ok("jobvm/runner=docker_with_ipv6")
	if s.Family != "c3+n2" || s.MaxRunHours != 4 || s.DiskGB != 80 {
		t.Errorf("docker spec %+v", s)
	}
	// An open range is cut to the limit (no ram=: 4 GB per vCPU, so 16 vCPU).
	if s := ok("jobvm/runner=open"); s.CPU != 4 || s.CPUMax != 16 || s.Family != "n2+c3*" {
		t.Errorf("open spec %+v", s)
	}
	for label, want := range map[string]string{
		"jobvm/runner=fast":                          "cpu=32 is more than 16",
		"jobvm/runner=docker_with_ipv6/cpu=20":       "cpu=20 is more than 16", // a job override cannot pass the limit
		"jobvm/runner=docker_with_ipv6/family=n2d":   "family n2d is not allowed",
		"jobvm/runner=docker_with_ipv6/family=c*":    "family c* is not allowed",
		"jobvm/runner=docker_with_ipv6/ram=128":      "ram=128 is more than 64",
		"jobvm/runner=docker_with_ipv6/sticky=c:500": "sticky disk 500 GB is more than 200",
		"jobvm/runner=huge-disk":                     "disk=500 is more than 200",
		"jobvm/runner=long":                          "max-hours=12 is more than 4",
		"jobvm/runner=gpu":                           "gpu=l4 is not allowed",
		"jobvm/runner=typed":                         "type=n2d-standard-8 cannot be checked",
		"jobvm/image=custom/cpu=32":                  "cpu=32 is more than 16", // a repository image alone brings the limits
	} {
		_, err := c.ResolveRepo([]string{label}, "acme/web", rc)
		if !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", label, err, want)
		}
	}
	// Job labels without a repository runner or image keep the label rules.
	if s := ok("jobvm/cpu=64/family=n2d"); s.CPU != 64 {
		t.Errorf("plain labels %+v", s)
	}
	c.RepoLimits.AllowGPU = true
	ok("jobvm/runner=gpu/family=n2")
}

func TestNeedsRepo(t *testing.T) {
	c := load(t)
	for _, tc := range []struct {
		labels []string
		want   bool
	}{
		{[]string{"jobvm/cpu=4"}, false},
		{[]string{"jobvm/runner=4cpu-x64"}, false},
		{[]string{"runs-on=1/runner=2cpu-linux-x64"}, false},
		{[]string{"jobvm/fleet=plain"}, false},
		{[]string{"jobvm/image=ubuntu"}, false},
		{[]string{"jobvm/image=ubuntu24-full-x64"}, false},
		{[]string{"jobvm/image=projects/p/x"}, false},
		{[]string{"jobvm/image=default"}, false},
		{[]string{"jobvm/cpu=bad"}, false},
		{[]string{"jobvm/runner=custom"}, true},
		{[]string{"runs-on=1/runner=docker_with_ipv6"}, true},
		{[]string{"runs-on/pool=small-x64"}, true},
		{[]string{"jobvm/image=ci-ubuntu24"}, true},
		// A serverless image= is a serverless image of the install.
		{[]string{"jobvm/runtime=serverless/image=node"}, false},
	} {
		if got := c.NeedsRepo(tc.labels); got != tc.want {
			t.Errorf("%v: %v, want %v", tc.labels, got, tc.want)
		}
	}
}
