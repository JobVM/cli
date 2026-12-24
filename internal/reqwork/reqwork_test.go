// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package reqwork

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestGoWaits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ctx, wait := With(ctx)
	var done atomic.Bool
	if !Go(ctx, func(c context.Context) {
		time.Sleep(20 * time.Millisecond)
		if c.Err() != nil {
			t.Error("the end of the request context cancelled the work")
		}
		done.Store(true)
	}) {
		t.Fatal("Go refused the work")
	}
	cancel() // the handler ends; the work goes on
	wait()
	if !done.Load() {
		t.Fatal("wait returned before the work ended")
	}
	if Go(ctx, func(context.Context) {}) {
		t.Error("Go after wait: want false")
	}
}

func TestGoNoRequest(t *testing.T) {
	if Go(context.Background(), func(context.Context) { t.Error("ran") }) {
		t.Error("Go without With: want false")
	}
}

// A panic in the background work must not stop the process. Before the
// fix, a panic of a quota view read in a reqwork goroutine had no
// recover, and it stopped the controller. Before reqwork, the read ran
// in the handler, and net/http recovered its panic.
func TestGoPanicEndsWork(t *testing.T) {
	ctx, wait := With(context.Background())
	if !Go(ctx, func(context.Context) {
		var m map[string]int
		m["x"] = 1 // a runtime error: assignment to a nil map
	}) {
		t.Fatal("Go refused the work")
	}
	done := make(chan struct{})
	go func() { wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not return after a panic of the work")
	}
}
