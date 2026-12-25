// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

import (
	"github.com/jobvm/cli/internal/compact"
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/providers/gcp/machine"
)

// StandardGB is not above the memory of a standard type of the catalog.
func TestStandardGB(t *testing.T) {
	n := 0
	for _, types := range machine.TypeTable() {
		for mt := range types {
			m := predefined.FindStringSubmatch(mt)
			if m == nil || !strings.HasSuffix(m[1], "-standard") {
				continue
			}
			n++
			cpus := 0.0
			for _, c := range m[2] {
				cpus = 10*cpus + float64(c-'0')
			}
			if got := machine.UsableGB(mt) / cpus; got > 0 && got < StandardGB { // 0: a GPU type
				t.Errorf("%s: %.2f GiB for each vCPU, StandardGB is %.2f", mt, got, StandardGB)
			}
		}
	}
	if n == 0 {
		t.Fatal("the catalog has no standard type")
	}
}

func TestStandardForHighmem(t *testing.T) {
	list := map[string]float64{"n2d-highmem-8": 0.55, "n2d-highmem-4": 0.28, "n2d-standard-8": 0.40, "n2d-standard-4": 0.20, "n2d-standard-2": 0.10}
	for _, tc := range []struct {
		name          string
		mt            string
		cores, memGB  float64
		jobs          int
		no            []string // types with no price
		change, sugMT string
	}{
		{"less vCPUs and less memory", "n2d-highmem-8", 1.6, 6, 9, nil, "cpu=8 → cpu=4 with no ram=", "n2d-standard-4"},
		{"the CPU is busy", "n2d-highmem-8", 7.9, 20, 9, nil, "cpu=8 with no ram=", "n2d-standard-8"},
		{"the memory needs more vCPUs", "n2d-highmem-8", 1.6, 20, 9, nil, "cpu=8 → cpu=4", "n2d-highmem-4"},
		{"the memory does not fit", "n2d-highmem-8", 7.9, 30, 9, nil, "", ""},
		{"no price of the standard types", "n2d-highmem-8", 1.6, 6, 9, []string{"n2d-standard-4", "n2d-standard-8"}, "cpu=8 → cpu=4", "n2d-highmem-4"},
		{"few jobs", "n2d-highmem-8", 1.6, 6, 4, nil, "", ""},
		{"a standard type", "n2d-standard-8", 7.9, 6, 9, nil, "", ""},
	} {
		var js []Job
		for range tc.jobs {
			js = append(js, Job{MachineType: tc.mt, Zone: "us-central1-a", VCPUs: 8, MemTotalMB: 64 * 1024, CPUP95PM: int64(tc.cores * 125), MemMaxMB: int64(tc.memGB * 1024), JobMS: 3_600_000})
		}
		s := suggest(compact.Of(js...), memUse{max: float64(js[0].MemMaxMB)}, 1, func(_, mt string) (float64, float64) {
			if slices.Contains(tc.no, mt) {
				return 0, 0
			}
			return list[mt], 0
		})
		if s.Change() != tc.change || s.SuggestType != tc.sugMT {
			t.Errorf("%s: %q %q, want %q %q (%+v)", tc.name, s.Change(), s.SuggestType, tc.change, tc.sugMT, s)
		}
		if want := float64(tc.jobs) * (list[tc.mt] - list[tc.sugMT]); tc.sugMT != "" && (s.SaveUSDMonth < want-0.011 || s.SaveUSDMonth > want+0.011) {
			t.Errorf("%s: saves %.2f, want %.2f", tc.name, s.SaveUSDMonth, want)
		}
	}
}
