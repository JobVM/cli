// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

import (
	"testing"
)

func TestIter54PathEscaping(t *testing.T) {
	for _, seg := range []string{".", "." + "."} {
		if got := escapePathSeg(seg); got == seg {
			t.Fatalf("escapePathSeg(%q) = %q, want percent-encoded", seg, got)
		}
	}
	if got := ProjectRef("123"); got != "123" {
		t.Fatalf("ProjectRef(123) = %q, want 123", got)
	}
	if got := ProjectRef("group/sub/repo"); got != "group%2Fsub%2Frepo" {
		t.Fatalf("ProjectRef(group/sub/repo) = %q", got)
	}
}
