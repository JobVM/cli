// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jsonguard

import (
	"errors"
	"testing"
)

func TestIter49NegativeDepth(t *testing.T) {
	err := Check("}}}}{{{{", Limits{MaxDepth: 2})
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("Check unmatched closing braces: want ErrLimit, got %v", err)
	}
}
