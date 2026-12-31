// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package progress

import "testing"

func TestIter69NegativeNumberFormat(t *testing.T) {
	if got := number(-100); got != "-100" {
		t.Fatalf("number(-100) = %q, want -100", got)
	}
	if got := number(-1000); got != "-1,000" {
		t.Fatalf("number(-1000) = %q, want -1,000", got)
	}
}
