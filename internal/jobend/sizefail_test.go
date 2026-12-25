// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import "testing"

func TestSizeFailures(t *testing.T) {
	r := Report{Failures: []ClassCount{{Class: string(OOMKill), N: 3}, {Class: string(DiskFull), N: 2}, {Class: "preempted", N: 7}}}
	if n := r.SizeFailures(); n != 5 {
		t.Errorf("%d, want 5", n)
	}
	if !OOMKill.Infra() || !DiskFull.Infra() {
		t.Error("a class of SizeFailures is not in the infrastructure rate: correct the text of the page Job timeline")
	}
}
