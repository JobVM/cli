// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"math"
	"testing"
	"time"
)

func TestOOMCauseNoOverflow(t *testing.T) {
	o := OOM{UsedMB: math.MaxInt64 / 2, TotalMB: math.MaxInt64 / 2}
	if got := o.Cause(); got != OOMVMFull {
		t.Fatalf("Cause() = %q, want %q", got, OOMVMFull)
	}
}

func TestFromFieldsRejectsNaN(t *testing.T) {
	if _, ok := FromFields(time.Time{}, map[string]any{"jobvm_event": math.NaN()}); ok {
		t.Fatal("expected NaN jobvm_event to be rejected")
	}
}
