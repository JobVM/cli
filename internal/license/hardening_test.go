// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"strings"
	"testing"
)

func TestValidIDRejectsUppercase(t *testing.T) {
	if validID(strings.Repeat("A", 32)) {
		t.Fatal("expected uppercase hex ID to be rejected")
	}
	if !validID(strings.Repeat("a", 32)) {
		t.Fatal("expected lowercase hex ID to be accepted")
	}
}
