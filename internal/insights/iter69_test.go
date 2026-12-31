// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package insights

import (
	"strings"
	"testing"
)

func TestIter69CleanTextStripsC1AndBidi(t *testing.T) {
	got := CleanText("a\u009b[31m\u202eb")
	if strings.ContainsRune(got, '\u009b') || strings.ContainsRune(got, '\u202e') {
		t.Fatalf("CleanText leaked control/bidi rune: %q", got)
	}
}
