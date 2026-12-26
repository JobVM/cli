// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package reqwork runs work in the background of an HTTP request, and
// the request waits for that work before it answers.
//
// The controller runs on Cloud Run with request-based billing
// (cpu_idle = true in terraform/main.tf). Cloud Run can throttle the CPU
// of an instance when it has no request in progress. A goroutine that
// runs after the HTTP answer can then stop for a long time. So a handler
// must not leave work behind it.
//
// With this package, a step that is not urgent (for example the limit
// read of the quota view, internal/quotaview) runs in parallel with the
// rest of the request. The critical path of the request does not wait
// for it. The task handler (internal/server, Server.task) waits for it
// after the handler returns and before the HTTP answer.
package reqwork

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"sync"

	"github.com/jobvm/cli/internal/vendortel"
)

type key struct{}

type group struct {
	mu     sync.Mutex
	wg     sync.WaitGroup
	closed bool
}

// With returns a context that accepts background work (Go), and the wait
// function. Call wait once, before the HTTP answer. After wait starts,
// Go refuses new work.
func With(ctx context.Context) (context.Context, func()) {
	g := &group{}
	return context.WithValue(ctx, key{}, g), func() {
		g.mu.Lock()
		g.closed = true
		g.mu.Unlock()
		g.wg.Wait()
	}
}

// Go runs fn in a new goroutine that the request of ctx waits for. The
// context of fn has the values of ctx, but the end of ctx does not
// cancel it: fn sets its own time limit. Go returns false and does not
// run fn when ctx has no request (With) or when the request waits
// already. The caller then does the work itself or drops it.
//
// A panic in fn does not stop the controller process: Go logs it, and
// the work ends. Before reqwork, the same work ran in the handler, and
// net/http recovered its panic. A goroutine of its own has no such
// recover.
func Go(ctx context.Context, fn func(context.Context)) bool {
	g, _ := ctx.Value(key{}).(*group)
	if g == nil {
		return false
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return false
	}
	g.wg.Add(1)
	g.mu.Unlock()
	bg := context.WithoutCancel(ctx)
	go func() {
		defer g.wg.Done()
		defer recoverWork()
		fn(bg)
	}()
	return true
}

// recoverWork logs the panic of background work.
func recoverWork() {
	if r := recover(); r != nil {
		vendortel.ReportPanic(r)
		logPanic("reqwork: background work of a request panicked; the work ends", r)
	}
}

// Catch runs fn and returns its error, or an error for its panic. A
// goroutine that a page or a check starts needs it: the recover of
// net/http covers the goroutine of the request only, and any other panic
// stops the controller, which starts the jobs. what names the work, for
// example "the read of the webhooks". It must hold no data of an event.
func Catch(what string, fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = Panic(what, r)
		}
	}()
	return fn()
}

// Panic makes the error of the panic value r, as Catch does. A deferred
// function that must also end the callers of its goroutine calls it with
// the result of recover.
func Panic(what string, r any) error {
	vendortel.ReportPanic(r)
	kind := logPanic("a panic is an error of one read or run; the controller continues", r, "work", what)
	return fmt.Errorf("%s stopped: a fault in JobVM (panic: %s); an ERROR line in the log has the stack", what, kind)
}

// logPanic logs one ERROR line with the stack, and returns the text for
// the panic value: its type. Only a runtime error (for example a nil
// pointer) gives its message: other values can hold data of a request or
// of an event.
func logPanic(msg string, r any, args ...any) string {
	kind := fmt.Sprintf("%T", r)
	if re, ok := r.(runtime.Error); ok {
		kind = re.Error()
	}
	slog.Error(msg, append(args, "panic", kind, "stack", string(debug.Stack()))...)
	return kind
}
