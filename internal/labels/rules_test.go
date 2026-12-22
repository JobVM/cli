// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"reflect"
	"strings"
	"testing"
)

// TestValueBorders: the largest and the smallest value of each size key,
// and one step past it. A size decides the cost of the VM.
func TestValueBorders(t *testing.T) {
	name := func(n int) string { return strings.Repeat("a", n) }
	for _, c := range []struct {
		good, bad []string
	}{
		{[]string{"cpu=1", "cpu=416", "cpu=2+416"}, []string{"cpu=0", "cpu=417", "cpu=2+417", "cpu=4+2", "cpu=2+x", "cpu=x+2", "cpu=-1"}},
		{[]string{"ram=1", "ram=12288"}, []string{"ram=0", "ram=12289", "ram=8+4", "ram=8+x"}},
		{[]string{"disk=65536"}, []string{"disk=9", "disk=65537"}},
		{[]string{"max-hours=1", "max-hours=24"}, []string{"max-hours=0", "max-hours=25"}},
		{[]string{"debug=1", "debug=60", "debug=60m", "debug=0"}, []string{"debug=61", "debug=-1", "debug=x"}},
		{[]string{"gpu=t4", "gpu=t4:16"}, []string{"gpu=t4:0", "gpu=t4:17", "gpu=x"}},
		{[]string{"sticky=a", "sticky=a:10", "sticky=a:2048", "sticky=" + name(20)}, []string{"sticky=a:9", "sticky=a:2049", "sticky=" + name(21), "sticky=a_b"}},
		{[]string{"region=" + name(40)}, []string{"region=" + name(41), "region="}},
		{[]string{"env=" + name(32)}, []string{"env=" + name(33)}},
		{[]string{"smt=on", "smt=off"}, []string{"smt=x", "smt=off/cpu=auto", "smt=off/os=windows"}},
		{[]string{"tmpfs=true", "tmpfs=true/local-ssd=false"}, []string{"tmpfs=x", "tmpfs=true/local-ssd=true"}},
		{[]string{"retry=true", "retry=false"}, []string{"retry=x"}},
		{[]string{"isolation=strict", "isolation=standard", "isolation=STRICT"}, []string{"isolation=none", "isolation="}},
		{[]string{"region=us-east1/zone=us-east1-b"}, []string{"region=us-east1/zone=us-east4-b"}},
	} {
		for _, l := range c.good {
			if _, err := Parse([]string{"jobvm/" + l}); err != nil {
				t.Errorf("%s: %v", l, err)
			}
		}
		for _, l := range c.bad {
			if s, err := Parse([]string{"jobvm/" + l}); err == nil {
				t.Errorf("%s: no error: %+v", l, s)
			}
		}
	}
}

// TestLastValueWins: a later part replaces the earlier value, also with
// the default value. The catalog puts the job labels on top of a preset.
func TestLastValueWins(t *testing.T) {
	s, err := Parse([]string{"jobvm/arch=arm64/arch=x64/runtime=serverless/runtime=vm/retry=false/retry=true/tmpfs=true"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Arch != "x64" || s.Runtime != "" || s.Retry != RetryWhenInterrupted || !s.Extras.Tmpfs {
		t.Errorf("arch %q, runtime %q, retry %q, tmpfs %v", s.Arch, s.Runtime, s.Retry, s.Extras.Tmpfs)
	}
}

// TestValidatePresetRanges: a preset and a job label together can make an
// empty range or a wrong image arch. Set does not see that; Validate does.
func TestValidatePresetRanges(t *testing.T) {
	for name, c := range map[string]struct {
		f  func(*Spec)
		ok bool
	}{
		"cpu range":            {func(s *Spec) { s.CPU, s.CPUMax = 4, 8 }, true},
		"cpu range of 1 value": {func(s *Spec) { s.CPU, s.CPUMax = 4, 4 }, true},
		"open cpu range":       {func(s *Spec) { s.CPU, s.CPUMax = 4, -1 }, true},
		"empty cpu range":      {func(s *Spec) { s.CPU, s.CPUMax = 8, 4 }, false},
		"ram range of 1 value": {func(s *Spec) { s.RAMGB, s.RAMMax = 4, 4 }, true},
		"empty ram range":      {func(s *Spec) { s.RAMGB, s.RAMMax = 8, 4 }, false},
		"image of the arch":    {func(s *Spec) { s.Image, s.Arch = "ubuntu24-full-arm64", "arm64" }, true},
		"image of other arch":  {func(s *Spec) { s.Image, s.Arch = "ubuntu24-full-arm64", "x64" }, false},
	} {
		s := Defaults()
		c.f(&s)
		if err := s.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: %v; want ok %v", name, err, c.ok)
		}
	}
}

// TestSetErrors: Set gives the error of a bad value to the catalog.
func TestSetErrors(t *testing.T) {
	s := Defaults()
	if err := s.Set(" CPU ", " 8 "); err != nil || s.CPU != 8 {
		t.Errorf("cpu=8: %v, cpu %d", err, s.CPU)
	}
	if err := s.Set("cpu", "x"); err == nil {
		t.Error("cpu=x: no error")
	}
}

// TestGPUNames: each other name of a GPU gives the same GPU.
func TestGPUNames(t *testing.T) {
	for v, want := range map[string]string{"tesla-a100": "a100", "nvidia-a100-40gb": "a100", "tesla-t4": "t4", "h100-80gb": "h100"} {
		if s, err := Parse([]string{"jobvm/gpu=" + v}); err != nil || s.GPU != want || s.GPUCount != 1 {
			t.Errorf("gpu=%s: %q x%d %v; want %q", v, s.GPU, s.GPUCount, err, want)
		}
	}
}

// TestPartsBadLabels: labels with an error give no parts.
func TestPartsBadLabels(t *testing.T) {
	if got := Parts([]string{"jobvm/CPU= 4 /ssh=true"}); !reflect.DeepEqual(got, [][2]string{{"cpu", "4"}, {"ssh", "true"}}) {
		t.Errorf("parts %q", got)
	}
}
