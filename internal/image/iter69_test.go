// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package image

import "testing"

func TestIter69CleanPathRejectsControls(t *testing.T) {
	for _, bad := range []string{"projects/p/global/images/a\x00b", "projects/p/global/images/a\x1fb", "projects/p/global/images/a\x7fb"} {
		if cleanPath(bad) {
			t.Errorf("cleanPath(%q) = true, want false", bad)
		}
	}
}
