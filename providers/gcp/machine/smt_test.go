// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

func parse(t *testing.T, l string) labels.Spec {
	t.Helper()
	s, err := labels.Parse([]string{l})
	if err != nil {
		t.Fatalf("%s: %v", l, err)
	}
	return s
}

// TestSMTOffSizer: smt=off with cpu=N takes the 2N vCPU type of a family
// with 2 threads per core and sets ThreadsPerCore 1. CPU and the prices
// are those of the 2N type (the billed vCPUs). A family with 1 thread per
// core gets the N vCPU type without a change.
func TestSMTOffSizer(t *testing.T) {
	for _, c := range []struct {
		label, mt string
		cpu, tpc  int
	}{
		{"jobvm/cpu=4/family=c4d/smt=off", "c4d-standard-8", 8, 1},
		{"jobvm/cpu=4/family=c3d/smt=off", "c3d-standard-8", 8, 1},
		{"jobvm/cpu=8/family=n2d/smt=off", "n2d-standard-16", 16, 1},
		{"jobvm/cpu=1/family=n2/smt=off", "n2-standard-2", 2, 1},
		{"jobvm/cpu=4/family=c3d/smt=off/ram=32", "c3d-standard-8", 8, 1},
		{"jobvm/cpu=4/family=c4d/smt=off/disk=fast", "c4d-standard-8-lssd", 8, 1},
		{"jobvm/cpu=4/family=t2d/smt=off", "t2d-standard-4", 4, 0},
		{"jobvm/cpu=4/arch=arm64/family=c4a/smt=off", "c4a-standard-4", 4, 0},
		{"jobvm/cpu=4/arch=arm64/smt=off", "n4a-standard-4", 4, 0},
		{"jobvm/type=c4d-standard-8/smt=off", "c4d-standard-8", 8, 1},
		{"jobvm/type=t2d-standard-8/smt=off", "t2d-standard-8", 8, 0},
		{"jobvm/cpu=4/family=c4d", "c4d-standard-4", 4, 0},
	} {
		s := parse(t, c.label)
		cs, err := Candidates(s, "us-central1")
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		got := cs[0]
		if got.MachineType != c.mt || got.CPU != c.cpu || got.ThreadsPerCore != c.tpc {
			t.Errorf("%s: %s cpu %d threads %d, want %s %d %d", c.label, got.MachineType, got.CPU, got.ThreadsPerCore, c.mt, c.cpu, c.tpc)
		}
		for _, x := range cs {
			if s.SMTOff && families[x.Family].ThreadsPerCore == 2 && x.ThreadsPerCore != 1 {
				t.Errorf("%s: %s has threads %d", c.label, x.MachineType, x.ThreadsPerCore)
			}
		}
		// The price is the price of the billed type.
		od, spot := TypePrice("us-central1", got.MachineType)
		if !strings.HasSuffix(got.MachineType, "-lssd") && (od == 0 || got.Price != od || got.SpotPrice != spot) {
			t.Errorf("%s: price %v %v, type price %v %v", c.label, got.Price, got.SpotPrice, od, spot)
		}
	}
}

// TestSMTOffPrice: smt=off cpu=4 costs the same as cpu=8 on c4d.
func TestSMTOffPrice(t *testing.T) {
	off, err := Candidates(parse(t, "jobvm/cpu=4/family=c4d/smt=off"), "us-central1")
	if err != nil {
		t.Fatal(err)
	}
	full, err := Candidates(parse(t, "jobvm/cpu=8/family=c4d"), "us-central1")
	if err != nil {
		t.Fatal(err)
	}
	if off[0].MachineType != full[0].MachineType || off[0].Price != full[0].Price || off[0].SpotPrice != full[0].SpotPrice ||
		WorkPrice(off[0], true) != WorkPrice(full[0], true) || off[0].CPU != 8 {
		t.Errorf("smt=off %+v, cpu=8 %+v", off[0], full[0])
	}
}

// TestSMTOffDefaults: a job without family= gets the 2N types of the
// default families with SMT, and the N types of t2d. All candidates of a
// family with SMT have ThreadsPerCore 1.
func TestSMTOffDefaults(t *testing.T) {
	cs, err := Candidates(parse(t, "jobvm/cpu=4/smt=off"), "us-central1")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		f := families[c.Family]
		want := 8
		if f.ThreadsPerCore == 1 {
			want = 4
		}
		if c.CPU != want || (f.ThreadsPerCore == 2) != (c.ThreadsPerCore == 1) {
			t.Errorf("%s: cpu %d threads %d", c.MachineType, c.CPU, c.ThreadsPerCore)
		}
	}
	// Fallback off: the first default family with the 2N shape.
	cs, err = Sizer{Fallback: FallbackOff}.Candidates(parse(t, "jobvm/cpu=2/smt=off"), "us-central1")
	if err != nil || cs[0].MachineType != "c4d-standard-4" || cs[0].ThreadsPerCore != 1 {
		t.Errorf("fallback off: %+v %v", cs, err)
	}
	// c3d has no 4 vCPU shape at cpu=2 smt=off, but has 4: the 2N type.
	cs, err = Sizer{Fallback: FallbackOff, FamiliesX64: []string{"c3d"}}.Candidates(parse(t, "jobvm/cpu=2/smt=off"), "")
	if err != nil || cs[0].MachineType != "c3d-standard-4" {
		t.Errorf("c3d: %+v %v", cs, err)
	}
}

// TestSMTOffErrors: e2, an unknown family and a type with fewer than 2
// vCPUs refuse smt=off. A family without the 2N shape gives an error.
func TestSMTOffErrors(t *testing.T) {
	for _, c := range []struct{ label, want string }{
		{"jobvm/cpu=4/family=e2/smt=off", "family e2 does not support smt=off"},
		{"jobvm/type=e2-standard-8/smt=off", "family e2 does not support smt=off"},
		{"jobvm/type=zz-standard-8/smt=off", "family zz does not support smt=off"},
		{"jobvm/type=n1-standard-1/smt=off", "fewer than 2 vCPUs"},
		{"jobvm/cpu=96/family=c3d/smt=off", "smt=off"},
	} {
		_, err := Candidates(parse(t, c.label), "us-central1")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.label, err, c.want)
		}
	}
}
