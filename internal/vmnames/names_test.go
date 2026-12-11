// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vmnames

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestNamesDefaultInstallKeepsOldNames(t *testing.T) {
	for _, n := range []Names{{}, NamesFor(""), NamesFor("jobvm"), NamesFor(" JobVM ")} {
		if n.Install() != "jobvm" || n.Prefix() != "jobvm-" {
			t.Errorf("install %q prefix %q", n.Install(), n.Prefix())
		}
		if got := n.Job(55); got != "jobvm-55" {
			t.Errorf("job %s", got)
		}
		if got := n.Attempt(55, 2); got != "jobvm-55-a2" {
			t.Errorf("attempt %s", got)
		}
		if got := n.Attempt(55, 1); got != "jobvm-55" {
			t.Errorf("attempt 1 %s", got)
		}
		if got := n.Fail(55); got != "jobvm-55-f" {
			t.Errorf("fail %s", got)
		}
		if got := n.StickyDisk(55, 0); got != "jobvm-55-sticky-a1" {
			t.Errorf("sticky %s", got)
		}
		if got := n.ScaleSet(3, 9); got != "jobvm-s3-9" {
			t.Errorf("scale set %s", got)
		}
		if got := n.ScaleSetTopUp(3, 100, 2); got != "jobvm-s3-t100-2" {
			t.Errorf("top up %s", got)
		}
		if got := n.Pool("small"); !strings.HasPrefix(got, "jobvm-p-small-") || len(got) != len("jobvm-p-small-")+6 {
			t.Errorf("pool %s", got)
		}
	}
}

func TestNamesOtherInstall(t *testing.T) {
	byo := NamesFor("jobvm-byo")
	if got := byo.Job(55); got != "jobvm-byo-55" {
		t.Errorf("job %s", got)
	}
	if got := byo.Attempt(55, 3); got != "jobvm-byo-55-a3" {
		t.Errorf("attempt %s", got)
	}
	if got := byo.Fail(55); got != "jobvm-byo-55-f" {
		t.Errorf("fail %s", got)
	}
	if got := byo.ScaleSet(3, 9); got != "jobvm-byo-s3-9" {
		t.Errorf("scale set %s", got)
	}
	def := Names{}
	for _, c := range []struct {
		name     string
		defMine  bool
		byoMine  bool
		byoJob   int64
		byoTry   int
		byoFail  bool
		defFail  bool
		defJobOK bool
	}{
		{"jobvm-55", true, false, 0, 0, false, false, true},
		{"jobvm-55-a2", true, false, 0, 0, false, false, true},
		{"jobvm-55-f", true, false, 0, 0, false, true, false},
		{"jobvm-p-small-a1b2c3", true, false, 0, 0, false, false, false},
		{"jobvm-s3-9", true, false, 0, 0, false, false, false},
		{"jobvm-s3-t100-2", true, false, 0, 0, false, false, false},
		{"jobvm-byo-55", false, true, 55, 1, false, false, false},
		{"jobvm-byo-55-a2", false, true, 55, 2, false, false, false},
		{"jobvm-byo-55-f", false, true, 0, 0, true, false, false},
		{"jobvm-byo-p-small-a1b2c3", false, true, 0, 0, false, false, false},
		{"jobvm-byo-s3-9", false, true, 0, 0, false, false, false},
		{"jobvm-fleet-x-1", false, false, 0, 0, false, false, false},
		{"other", false, false, 0, 0, false, false, false},
		{"github-hosted-1", false, false, 0, 0, false, false, false},
	} {
		if got := def.Mine(c.name); got != c.defMine {
			t.Errorf("default Mine(%s) = %v", c.name, got)
		}
		if got := byo.Mine(c.name); got != c.byoMine {
			t.Errorf("byo Mine(%s) = %v", c.name, got)
		}
		if id, a, ok := byo.ParseJob(c.name); id != c.byoJob || a != c.byoTry || ok != (c.byoJob != 0) {
			t.Errorf("byo ParseJob(%s) = %d %d %v", c.name, id, a, ok)
		}
		if _, _, ok := def.ParseJob(c.name); ok != c.defJobOK {
			t.Errorf("default ParseJob(%s) = %v", c.name, ok)
		}
		if got := byo.IsFail(c.name); got != c.byoFail {
			t.Errorf("byo IsFail(%s) = %v", c.name, got)
		}
		if got := def.IsFail(c.name); got != c.defFail {
			t.Errorf("default IsFail(%s) = %v", c.name, got)
		}
	}
}

// GCE names have 63 characters at most. The longest install ID has
// provider.InstallMaxLen characters; a job ID has 19 digits at most.
func TestNamesFitGCELimit(t *testing.T) {
	n := NamesFor(strings.Repeat("a", 40))
	if len(n.Install()) != provider.InstallMaxLen {
		t.Fatalf("install %q", n.Install())
	}
	const maxJob = int64(9223372036854775807)
	for _, s := range []string{n.Job(maxJob), n.Attempt(maxJob, 9), n.Fail(maxJob), n.StickyDisk(maxJob, 9),
		n.Pool(strings.Repeat("p", 63)), n.ScaleSet(2147483647, maxJob), n.ScaleSetTopUp(2147483647, 9999999999, 999)} {
		if len(s) > 63 {
			t.Errorf("%s: %d characters", s, len(s))
		}
		if !n.Mine(s) && !strings.Contains(s, "sticky") {
			t.Errorf("%s is not Mine", s)
		}
	}
}

// The prefixes of two installs can overlap (review 2026-12-04). Exact is
// false for a name that a longer install ID can also make.
func TestNamesExact(t *testing.T) {
	n := NamesFor("jobvm")
	for name, want := range map[string]bool{
		"jobvm-41234567890":         true,  // a job VM
		"jobvm-41234567890-a2":      true,  // attempt 2
		"jobvm-41234567890-a2-h":    true,  // a hedge VM
		"jobvm-41234567890-f":       true,  // a fail runner
		"jobvm-p-small-a1b2c3":      true,  // a warm pool VM
		"jobvm-r2-41234567890":      false, // also job 41234567890 of "jobvm-r2"
		"jobvm-s2-41234567890":      false, // also a job VM of "jobvm-s2"
		"jobvm-s2-t1700000000-3":    true,  // "jobvm-s2-t1700000000" is too long for an install ID
		"jobvm-g2-41234567890":      false, // also a job VM of "jobvm-g2"
		"jobvm-p-ci-p-small-a1b2c3": false, // also a pool VM of "jobvm-p-ci"
		"jobvm-byo-77":              false, // not a name of "jobvm"
	} {
		if got := n.Exact(name); got != want {
			t.Errorf("Exact(%q) = %v; want %v", name, got, want)
		}
	}
	// The longer install ID must fit provider.InstallMaxLen (19):
	// "jobvm-0123456789a-r5" has 20 characters.
	long := NamesFor("jobvm-0123456789a")
	if name := long.Prestart(5, 1); !long.Exact(name) {
		t.Errorf("Exact(%q) = false; want true", name)
	}
	// The other install sees its own job VM as exact.
	if !NamesFor("jobvm-r2").Exact("jobvm-r2-41234567890") {
		t.Error(`"jobvm-r2": Exact("jobvm-r2-41234567890") = false; want true`)
	}
}

func TestNamesIsScaleSet(t *testing.T) {
	n := NamesFor("jobvm-byo")
	for name, want := range map[string]bool{
		n.ScaleSet(3, 77):         true,
		n.ScaleSetTopUp(3, 17, 2): true,
		n.Job(77):                 false,
		n.Prestart(3, 77):         false,
		n.Pool("ci"):              false,
		"jobvm-s3-77":             false, // the default install
	} {
		if got := n.IsScaleSet(name); got != want {
			t.Errorf("IsScaleSet(%q) = %v; want %v", name, got, want)
		}
	}
}
