// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package plural

import "testing"

func TestN(t *testing.T) {
	for n, want := range map[int]string{0: "0 key families", 1: "1 key family", 2: "2 key families"} {
		if got := N(n, "key family", "key families"); got != want {
			t.Errorf("N(%d) = %q, want %q", n, got, want)
		}
	}
}
