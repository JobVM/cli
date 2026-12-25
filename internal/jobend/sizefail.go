// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// SizeFailures counts the failures of a class that Class.Infra calls
// infrastructure, but that the job or the size of its VM often causes: the
// memory or the disk of the VM was full.
func (r Report) SizeFailures() int {
	n := 0
	for _, f := range r.Failures {
		if c := Class(f.Class); c == OOMKill || c == DiskFull {
			n += f.N
		}
	}
	return n
}
