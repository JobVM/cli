// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vmnames

import "testing"

func TestIter69ParseOverflow(t *testing.T) {
	n := NamesFor("jobvm")
	if _, _, ok := n.ParseJob("jobvm-99999999999999999999"); ok {
		t.Fatal("ParseJob accepted overflowing jobID")
	}
	if _, _, ok := n.ParseJob("jobvm-1-a99999999999999999999"); ok {
		t.Fatal("ParseJob accepted overflowing attempt")
	}
	if _, _, _, ok := n.ParseGitLab("jobvm-g99999999999999999999-1"); ok {
		t.Fatal("ParseGitLab accepted overflowing projectID")
	}
	if _, _, _, ok := n.ParseGitLab("jobvm-g1-99999999999999999999"); ok {
		t.Fatal("ParseGitLab accepted overflowing jobID")
	}
}
