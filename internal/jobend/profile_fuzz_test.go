// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import "testing"

// FuzzParseProfile: ParseProfile reads a report that a job can write.
// It never panics, and it refuses an empty or too large report.
func FuzzParseProfile(f *testing.F) {
	f.Add(`{}`)
	f.Add(`{"version":1,"steps":[{"name":"a","seconds":1.5}]}`)
	f.Add(`[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[`)
	f.Add(`{"a":`)
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		_, ok := ParseProfile(s)
		if ok && (s == "" || len(s) > maxProfileBytes) {
			t.Fatalf("accepted a report of %d bytes", len(s))
		}
	})
}

// FuzzParseGuest: ParseGuest never panics on any attribute values, and
// the numbers of a guest stay inside their bounds.
func FuzzParseGuest(f *testing.F) {
	f.Add("kernel=1000 agent=2000 runner=3000 watch=1 clock_offset_us=-5 clock_sync=1 jobvm_units=2 jobvm_cpu_ms=5 jobvm_mem_mb=6", "oom=1 enospc=2 net=3 ghfail=4 disk_free_mb=100")
	f.Add("", "")
	f.Add("kernel=-1 jobvm_units=999 clock_offset_us=99999999999999999999", "disk_free_mb=-5 oom=x")
	f.Fuzz(func(t *testing.T, timeline, facts string) {
		g := ParseGuest(map[string]string{AttrTimeline: timeline, AttrFacts: facts})
		if g.DiskFreeMB < -1 || g.DiskFreeMB > 1<<40 {
			t.Fatalf("disk free out of bounds: %d", g.DiskFreeMB)
		}
		if g.ClockKnown && (g.ClockOffsetUS < -MaxClockOffsetUS || g.ClockOffsetUS > MaxClockOffsetUS) {
			t.Fatalf("clock offset out of bounds: %d", g.ClockOffsetUS)
		}
		if g.Overhead.Known && (g.Overhead.Units < 1 || g.Overhead.Units > 64 || g.Overhead.CPUMS < 0 || g.Overhead.CPUMS > maxOverhead || g.Overhead.MemMB < 0 || g.Overhead.MemMB > maxOverhead) {
			t.Fatalf("overhead out of bounds: %+v", g.Overhead)
		}
	})
}
