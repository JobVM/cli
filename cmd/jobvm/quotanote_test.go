// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"io"
	"testing"
	"time"
)

func TestNoteQuotaWait(t *testing.T) {
	defer func(w io.Writer) { stderr = w }(stderr)
	var b bytes.Buffer
	stderr = &b
	noteQuotaWait(41200 * time.Millisecond)
	if want := "Cloud Logging: too many reads in this minute. The command continues in 42 seconds.\n"; b.String() != want {
		t.Errorf("%q, want %q", b.String(), want)
	}
}
