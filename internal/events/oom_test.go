// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import "testing"

// TestOOMCause: the rule of an OOM kill. The counts of the rows with a name of
// Docker and of the row "8 processes" are from real kills on CI VMs.
func TestOOMCause(t *testing.T) {
	for name, c := range map[string]struct {
		o    OOM
		want OOMCause
	}{
		"log: docker run -m 64m":                       {OOM{Log: true, Kills: 1, Limits: 2, UsedMB: 891, TotalMB: 7911}, OOMLimit},
		"log: a limit, 95 percent in use":              {OOM{Log: true, Kills: 1, Limits: 1, UsedMB: 7550, TotalMB: 7950}, OOMLimit},
		"log: a limit, no other data":                  {OOM{Log: true}, OOMLimit},
		"log: a full VM":                               {OOM{Log: true, Full: 1, Kills: 1, UsedMB: 6812, TotalMB: 6926}, OOMVMFull},
		"log: docker 1/2, then a full VM, 95 percent":  {OOM{Log: true, Full: 1, Kills: 2, Limits: 2, UsedMB: 7550, TotalMB: 7950}, OOMVMFull},
		"log: docker 1/3, then a fast full VM":         {OOM{Log: true, Full: 1, Kills: 2, Limits: 3, UsedMB: 1200, TotalMB: 7950}, OOMVMFull},
		"log: 8 processes, then a fast full VM":        {OOM{Log: true, Full: 1, Kills: 9, Limits: 75, UsedMB: 1200, TotalMB: 7950}, OOMVMFull},
		"log not complete, but with a full VM":         {OOM{Full: 1, UsedMB: 1200, TotalMB: 7950}, OOMVMFull},
		"no log: docker 1/1":                           {OOM{Kills: 1, Limits: 1, UsedMB: 891, TotalMB: 7911}, OOMLikelyLimit},
		"no log: docker 1/2, then full, 95 percent":    {OOM{Kills: 2, Limits: 2, UsedMB: 7550, TotalMB: 7950}, OOMVMFull},
		"no log: docker 1/3, then full, fast":          {OOM{Kills: 2, Limits: 3, UsedMB: 1200, TotalMB: 7950}, OOMLikelyLimit},
		"no log: no limit event, full between samples": {OOM{Kills: 1, UsedMB: 1200, TotalMB: 7950}, OOMVMFull},
		"no log: no limit event, no samples":           {OOM{Kills: 1}, OOMVMFull},
		"no log: a limit, no samples":                  {OOM{Kills: 1, Limits: 1}, OOMUnknown},
		"samples only, free memory":                    {OOM{UsedMB: 1200, TotalMB: 7950}, OOMLikelyLimit},
		"samples only, at 80 percent":                  {OOM{UsedMB: 800, TotalMB: 1000}, OOMVMFull},
		"samples only, below 80 percent":               {OOM{UsedMB: 799, TotalMB: 1000}, OOMLikelyLimit},
		"no data":                                      {OOM{}, OOMUnknown},
	} {
		if got := c.o.Cause(); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}
