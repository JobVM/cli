// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package image

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const (
	full   = "projects/p/global/images/family/jobvm-runner-ubuntu-2404-full"
	fullA  = "projects/p/global/images/family/jobvm-runner-ubuntu-2404-full-arm64"
	lite   = "projects/p/global/images/family/jobvm-runner-ubuntu-2404"
	liteA  = "projects/p/global/images/family/jobvm-runner-ubuntu-2404-arm64"
	public = "projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64"

	full26  = "projects/p/global/images/family/jobvm-runner-ubuntu-2604-full"
	full26A = "projects/p/global/images/family/jobvm-runner-ubuntu-2604-full-arm64"
	lite26  = "projects/p/global/images/family/jobvm-runner-ubuntu-2604"
	lite26A = "projects/p/global/images/family/jobvm-runner-ubuntu-2604-arm64"

	slim24  = "projects/p/global/images/family/jobvm-runner-ubuntu-2404-slim"
	slim24A = "projects/p/global/images/family/jobvm-runner-ubuntu-2404-slim-arm64"
	slim26  = "projects/p/global/images/family/jobvm-runner-ubuntu-2604-slim"
	slim26A = "projects/p/global/images/family/jobvm-runner-ubuntu-2604-slim-arm64"
)

func policy(allow ...string) Policy {
	return Policy{
		Aliases: map[string]Def{
			"full":          {Path: full, MinDiskGB: 100},
			"multi":         {X64: full, Arm64: fullA},
			"x64":           {X64: full},
			"ubuntu26-full": {X64: full26, Arm64: full26A, MinDiskGB: 100},
			"ubuntu26":      {X64: lite26, Arm64: lite26A},
			"slim":          {X64: slim24, Arm64: slim24A, MinDiskGB: 60},
			"ubuntu26-slim": {X64: slim26, Arm64: slim26A, MinDiskGB: 60},
		},
		Defaults:   map[string]string{"x64": lite, "arm64": liteA},
		AllowPaths: allow,
	}
}

func TestUnmarshal(t *testing.T) {
	var m map[string]Def
	err := json.Unmarshal([]byte(`{"a": "`+full+`", "b": {"x64": "`+full+`", "arm64": "`+fullA+`", "min_disk_gb": 90}}`), &m)
	if err != nil {
		t.Fatal(err)
	}
	if m["a"] != (Def{Path: full}) || m["b"] != (Def{X64: full, Arm64: fullA, MinDiskGB: 90}) {
		t.Errorf("got %+v", m)
	}
	if err := json.Unmarshal([]byte(`{"a": {"x86": "p/q"}}`), &m); err == nil {
		t.Error("unknown field accepted")
	}
	if err := json.Unmarshal([]byte(`{"a": 5}`), &m); err == nil {
		t.Error("a number accepted")
	}
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name, arch string
		allow      []string
		want       Choice
		err        string
	}{
		{"", "x64", nil, Choice{Path: lite}, ""},
		{"", "arm64", nil, Choice{Path: liteA}, ""},
		{"default", "arm64", nil, Choice{Path: liteA}, ""},
		{"full", "x64", nil, Choice{Path: full, Alias: "full", MinDiskGB: 100}, ""},
		{"FULL", "x64", nil, Choice{Path: full, Alias: "full", MinDiskGB: 100}, ""},
		// A path string applies to each arch; the provider checks the image arch.
		{"full", "arm64", nil, Choice{Path: full, Alias: "full", MinDiskGB: 100}, ""},
		{"multi", "arm64", nil, Choice{Path: fullA, Alias: "multi"}, ""},
		{"multi", "x64", nil, Choice{Path: full, Alias: "multi"}, ""},
		{"x64", "arm64", nil, Choice{}, "image alias x64 has no arm64 image (it has: x64); use arch=x64"},
		{"nope", "x64", nil, Choice{}, `unknown image alias "nope"; this install has: default, full, multi, slim, ubuntu26, ubuntu26-full, ubuntu26-slim, x64`},
		// RunsOn ids.
		{"ubuntu24-full-x64", "x64", nil, Choice{Path: full, Alias: "full", MinDiskGB: 100}, ""},
		{"ubuntu24-full-x64", "arm64", nil, Choice{}, "image ubuntu24-full-x64 is for arch x64, but the job asks for arch=arm64"},
		{"ubuntu24-minimal-arm64", "arm64", nil, Choice{Path: liteA}, ""},
		// The alias full is a path string (the x64 image): an arm64 RunsOn id must not get it.
		{"ubuntu24-full-arm64", "arm64", nil, Choice{}, "image ubuntu24-full-arm64 needs an arm64 image, and the alias full has none (a path string is the x64 image); add arm64 = \"projects/P/global/images/family/jobvm-runner-ubuntu-2404-full-arm64\" to the alias full"},
		// Ubuntu 26.04: the aliases ubuntu26-full and ubuntu26.
		{"ubuntu26-full-x64", "x64", nil, Choice{Path: full26, Alias: "ubuntu26-full", MinDiskGB: 100}, ""},
		{"ubuntu26-full-arm64", "arm64", nil, Choice{Path: full26A, Alias: "ubuntu26-full", MinDiskGB: 100}, ""},
		{"ubuntu26-minimal-arm64", "arm64", nil, Choice{Path: lite26A, Alias: "ubuntu26"}, ""},
		{"ubuntu26-minimal-x64", "x64", nil, Choice{Path: lite26, Alias: "ubuntu26"}, ""},
		{"ubuntu26-full-x64", "arm64", nil, Choice{}, "image ubuntu26-full-x64 is for arch x64, but the job asks for arch=arm64"},
		// The slim image: the aliases slim and ubuntu26-slim, and their ids with the arch.
		{"slim", "arm64", nil, Choice{Path: slim24A, Alias: "slim", MinDiskGB: 60}, ""},
		{"ubuntu24-slim-x64", "x64", nil, Choice{Path: slim24, Alias: "slim", MinDiskGB: 60}, ""},
		{"ubuntu24-slim-arm64", "arm64", nil, Choice{Path: slim24A, Alias: "slim", MinDiskGB: 60}, ""},
		{"ubuntu26-slim-x64", "x64", nil, Choice{Path: slim26, Alias: "ubuntu26-slim", MinDiskGB: 60}, ""},
		{"ubuntu26-slim-arm64", "arm64", nil, Choice{Path: slim26A, Alias: "ubuntu26-slim", MinDiskGB: 60}, ""},
		{"ubuntu26-slim-arm64", "x64", nil, Choice{}, "image ubuntu26-slim-arm64 is for arch arm64, but the job asks for arch=x64"},
		// Raw paths: the defaults and the alias paths are always allowed.
		{lite, "x64", nil, Choice{Path: lite}, ""},
		{"https://www.googleapis.com/compute/v1/" + full, "x64", nil, Choice{Path: "https://www.googleapis.com/compute/v1/" + full}, ""},
		{public, "x64", nil, Choice{}, "the path " + public + " is not allowed in this install"},
		{public, "x64", []string{"projects/ubuntu-os-cloud/*"}, Choice{Path: public}, ""},
		{public, "x64", []string{public}, Choice{Path: public}, ""},
		{public, "x64", []string{"projects/ubuntu-os-cloud/global/images/family/ubuntu-2204*"}, Choice{}, "not allowed"},
		{public, "x64", []string{"*"}, Choice{Path: public}, ""},
	}
	for _, tc := range tests {
		got, err := policy(tc.allow...).Resolve(tc.name, tc.arch)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) || !errors.Is(err, ErrUnknown) {
				t.Errorf("%s/%s: err %v, want %q", tc.name, tc.arch, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s/%s: got %+v, %v; want %+v", tc.name, tc.arch, got, err, tc.want)
		}
	}
	// The RunsOn id of an alias that the install does not have.
	p := policy()
	delete(p.Aliases, "full")
	if _, err := p.Resolve("ubuntu24-full-x64", "x64"); err == nil || !strings.Contains(err.Error(), `the RunsOn name of the alias "full"`) {
		t.Errorf("err %v", err)
	}
	// The alias ubuntu24-full wins over full, and an object alias serves arm64.
	p.Aliases["ubuntu24-full"] = Def{X64: full, Arm64: fullA}
	if c, err := p.Resolve("ubuntu24-full-arm64", "arm64"); err != nil || c.Path != fullA || c.Alias != "ubuntu24-full" {
		t.Errorf("ubuntu24-full alias: %+v %v", c, err)
	}
	delete(p.Aliases, "ubuntu24-full")
	// The alias ubuntu24-slim wins over slim.
	p.Aliases["ubuntu24-slim"] = Def{X64: full, Arm64: fullA}
	if c, err := p.Resolve("ubuntu24-slim-x64", "x64"); err != nil || c.Path != full || c.Alias != "ubuntu24-slim" {
		t.Errorf("ubuntu24-slim alias: %+v %v", c, err)
	}
	delete(p.Aliases, "ubuntu24-slim")
	// Without the alias slim, the slim id names it in the error.
	delete(p.Aliases, "slim")
	if _, err := p.Resolve("ubuntu24-slim-arm64", "arm64"); err == nil || !strings.Contains(err.Error(), `alias "slim"`) {
		t.Errorf("slim id without the alias: %v", err)
	}
	// An install can define a RunsOn id itself.
	p.Aliases["ubuntu24-full-x64"] = Def{Path: full}
	if c, err := p.Resolve("ubuntu24-full-x64", "x64"); err != nil || c.Alias != "ubuntu24-full-x64" {
		t.Errorf("own RunsOn alias: %+v %v", c, err)
	}
	// No default image for the arch.
	if _, err := (Policy{}).Resolve("", "arm64"); err == nil || !strings.Contains(err.Error(), "no default image for arch arm64") {
		t.Errorf("err %v", err)
	}
}

// TestResolveTrickyPaths: the allow list compares the path after
// Normalize, and the launcher sends the raw path to the cloud API. A raw
// path that the API could read in another way is refused (security
// review 2026-11-22, F-05).
func TestResolveTrickyPaths(t *testing.T) {
	p := policy("projects/my-images/global/images/*")
	for _, path := range []string{
		"projects/my-images/global/images/../../../evil/global/images/x",
		"projects/my-images/global/images/./x",
		"https://evil.example/projects/my-images/global/images/x",
		"evil/projects/my-images/global/images/x",
		"projects/my-images/global/images/x?project=evil",
		"projects/my-images/global/images/x#y",
		"projects/my-images/global/images/x%2F..%2Fy",
		"projects/my-images/global/images/x y",
		// A default path with a dot segment.
		lite + "/../../../../../evil/global/images/x",
	} {
		if c, err := p.Resolve(path, "x64"); err == nil {
			t.Errorf("%q: allowed as %+v", path, c)
		}
	}
	for _, path := range []string{
		"projects/my-images/global/images/x",
		"https://compute.googleapis.com/compute/v1/projects/my-images/global/images/x",
		"https://www.googleapis.com/compute/beta/projects/my-images/global/images/family/ci",
	} {
		if _, err := p.Resolve(path, "x64"); err != nil {
			t.Errorf("%q: %v", path, err)
		}
	}
}

func TestKnown(t *testing.T) {
	p := policy()
	for name, want := range map[string]bool{
		"": true, "default": true, "full": true, "nope": false, "a/b": true,
		"ubuntu24-full-x64": true, "ubuntu24-minimal-x64": true, "ubuntu22-full-x64": false,
		"ubuntu26-full-arm64": true, "ubuntu26-minimal-x64": true,
		"ubuntu24-slim-arm64": true, "ubuntu26-slim-x64": true, "ubuntu22-slim-x64": false,
	} {
		if got := p.Known(name); got != want {
			t.Errorf("Known(%q) = %v", name, got)
		}
	}
	if (Policy{}).Known("ubuntu24-full-arm64") {
		t.Error("RunsOn full id known without the alias full")
	}
	for _, id := range []string{"ubuntu26-full-x64", "ubuntu26-minimal-arm64", "ubuntu24-slim-x64", "ubuntu26-slim-arm64"} {
		if (Policy{}).Known(id) {
			t.Errorf("%s known without its alias", id)
		}
	}
}

func TestCheck(t *testing.T) {
	if err := (Def{Path: full}).Check("full"); err != nil {
		t.Error(err)
	}
	for _, tc := range []struct {
		name string
		d    Def
	}{
		{"Full", Def{Path: full}}, {"default", Def{Path: full}}, {"x", Def{}},
		{"x", Def{Path: full, MinDiskGB: -1}},
	} {
		if err := tc.d.Check(tc.name); err == nil {
			t.Errorf("%s %+v: no error", tc.name, tc.d)
		}
	}
}

func TestRunsOnTable(t *testing.T) {
	for id, ro := range RunsOn {
		if RunsOnArch(strings.ToUpper(id)) != ro.Arch {
			t.Errorf("%s: arch %q", id, RunsOnArch(id))
		}
		if !strings.HasSuffix(id, "-"+ro.Arch) {
			t.Errorf("%s: the id does not end in the arch %s", id, ro.Arch)
		}
		if ro.Family == "" || (ro.Arch == "arm64") != strings.HasSuffix(ro.Family, "-arm64") {
			t.Errorf("%s: family %q", id, ro.Family)
		}
		if (ro.OS == "windows") != strings.HasPrefix(id, "windows") || RunsOnOS(id) != ro.OS {
			t.Errorf("%s: os %q", id, ro.OS)
		}
		for _, a := range ro.Aliases {
			if err := (Def{Path: "p"}).Check(a); err != nil {
				t.Errorf("%s: %v", id, err)
			}
		}
	}
}
