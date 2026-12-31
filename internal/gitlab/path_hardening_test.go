// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

import "testing"

func TestProjectRefDotSegments(t *testing.T) {
	if got, want := ProjectRef("."), "%2E"; got != want {
		t.Fatalf("ProjectRef(\".\") = %q, want %q", got, want)
	}
	if got, want := ProjectRef("."+"."), "%2E%2E"; got != want {
		t.Fatalf("ProjectRef(dotdot) = %q, want %q", got, want)
	}
}
