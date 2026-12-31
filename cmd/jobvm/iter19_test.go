// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestDayRangesNilMap(t *testing.T) {
	got := dayRanges(nil, "days", 7, 7, 14)
	if len(got) != 2 || got[0].Args["days"] != 7 || got[1].Args["days"] != 14 {
		t.Fatalf("unexpected dayRanges: %+v", got)
	}
}

func TestTaskStoreViewEnforcesTTL(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ts := &taskStore{m: map[string]*mcpTask{
		"old": {
			ID:      "old",
			Status:  "completed",
			Created: time.Now().Add(-(taskTTLms + 1000) * time.Millisecond),
			Updated: time.Now(),
			cancel:  cancel,
			done:    make(chan struct{}),
		},
	}}
	if _, ok := ts.view("old"); ok {
		t.Fatal("expected expired task to be hidden by view()")
	}
	if ctx.Err() == nil {
		t.Fatal("expected expired task context to be canceled")
	}
}

func TestRewriteMainTFClosingBraceComment(t *testing.T) {
	src := "module \"jobvm\" {\n  source = \"git::https://github.com/JobVM/terraform-google-jobvm.git?ref=v1.0.0\"\n} # end\n"
	out, changes, notes := rewriteMainTF(src, "1.4.1", "")
	if len(changes) == 0 || !strings.Contains(out, "ref=v1.4.1") {
		t.Fatalf("expected ref update, got out=%q changes=%v notes=%v", out, changes, notes)
	}
}
