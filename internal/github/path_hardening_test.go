// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import "testing"

func TestEscapeSegmentsDotSegments(t *testing.T) {
	if got, want := escapeSegments("../a/./b"), "%2E%2E/a/%2E/b"; got != want {
		t.Fatalf("escapeSegments = %q, want %q", got, want)
	}
}
