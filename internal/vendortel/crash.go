// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

// Opt-in crash reports (Terraform vendor_crash_reports = true, env
// JOBVM_VENDOR_CRASH_REPORTS=true; default false). A recover site calls
// ReportPanic. With the opt-in, the aggregator keeps the stack of the
// panic: the function name, the file path and the line of each frame. It
// never keeps the panic value, an argument, a variable or a message.
// Without the opt-in, ReportPanic does nothing.

import (
	"net/http"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
)

var crashSink atomic.Pointer[Aggregator]

// EnableCrashReports makes ReportPanic keep the stacks in a. Nil turns
// the crash reports off.
func EnableCrashReports(a *Aggregator) { crashSink.Store(a) }

// CrashReportsOn tells if ReportPanic keeps the stacks.
func CrashReportsOn() bool { return crashSink.Load() != nil }

// ReportPanic records the stack of a recovered panic. Call it in the
// deferred function that called recover, with the value of recover. A nil
// value records nothing. It reads the value only to know that a panic
// occurred: the value is never kept.
func ReportPanic(r any) {
	if r == nil {
		return
	}
	a := crashSink.Load()
	if a == nil {
		return
	}
	defer func() { _ = recover() }() // a crash report never fails the caller
	if fr := PanicFrames(2); len(fr) > 0 {
		a.Crash(fr)
	}
}

// PanicFrames returns the frames of the current panic, from the panic
// site up, as "<function> <file>:<line>". Call it from a deferred
// function: the frames of the recover site and of the runtime panic code
// are not in the result. Outside a panic it returns the frames of the
// caller. skip is as for runtime.Callers.
func PanicFrames(skip int) []string {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(skip+1, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var all []runtime.Frame
	for {
		f, more := frames.Next()
		all = append(all, f)
		if !more {
			break
		}
	}
	// The frames after runtime.gopanic and the runtime frames right after
	// it (for example runtime.panicmem and runtime.sigpanic).
	start := 0
	for i, f := range all {
		if f.Function == "runtime.gopanic" {
			start = i + 1
			for start < len(all) && strings.HasPrefix(all[start].Function, "runtime.") {
				start++
			}
			break
		}
	}
	var out []string
	for _, f := range all[start:] {
		if len(out) >= MaxFrames {
			break
		}
		if f.Function == "runtime.goexit" || f.Function == "" {
			continue
		}
		s := f.Function + " " + cleanFile(f.File) + ":" + strconv.Itoa(f.Line)
		if frameRE.MatchString(s) {
			out = append(out, s)
		}
	}
	return out
}

// sourcePrefix is the start of the file part of a frame in this module:
// the folder of the module in the JobVM source repository. The jobvm/cli
// mirror has the same packages at the root of its module, and it uses the
// same prefix. So a crash in a package gives the same frame from both
// trees, for example "controller/internal/vendortel/crash.go".
const sourcePrefix = "controller/"

// moduleRoots are the prefixes of a source path of this module: the
// module path (a -trimpath build, for example "github.com/jobvm/cli"), and
// the module folder of the build machine (a build without -trimpath, also
// a "go install" build in the module cache). Each prefix has no "/" at
// the end.
var moduleRoots = func() []string {
	mod := strings.TrimSuffix(reflect.TypeFor[Aggregator]().PkgPath(), "/internal/vendortel")
	roots := []string{mod}
	if _, file, _, ok := runtime.Caller(0); ok {
		file = strings.ReplaceAll(file, "\\", "/")
		if dir, found := strings.CutSuffix(file, "/internal/vendortel/crash.go"); found && dir != mod && dir != "" {
			roots = append(roots, dir)
		}
	}
	return roots
}()

// cleanFile cuts a source path to a path without the build machine
// folders: sourcePrefix and the path in the module for this module
// ("controller/internal/server/jobend.go", the same in the source
// repository and in the jobvm/cli mirror), the module path for a
// dependency ("golang.org/x/net@v0.1.0/http2/server.go"), the package path
// for the standard library ("net/http/server.go", the part after
// "/src/"), else the last two parts.
func cleanFile(file string) string {
	file = strings.ReplaceAll(file, "\\", "/")
	for _, r := range moduleRoots {
		if rest, ok := strings.CutPrefix(file, r+"/"); ok {
			return sourcePrefix + rest
		}
	}
	if i := strings.LastIndex(file, "/pkg/mod/"); i >= 0 {
		return file[i+len("/pkg/mod/"):]
	}
	if i := strings.Index(file, "/"+sourcePrefix); i >= 0 {
		return file[i+1:]
	}
	if strings.HasPrefix(file, sourcePrefix) {
		return file
	}
	if i := strings.Index(file, "/src/"); i >= 0 && !strings.Contains(file[i+5:], "/src/") {
		return file[i+5:]
	}
	parts := strings.Split(file, "/")
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Join(parts, "/")
}

// PanicHandler wraps an HTTP handler: a panic of a request goes to
// ReportPanic, and then the panic goes on to net/http as before (the
// server logs it and closes the connection). http.ErrAbortHandler is not
// a crash.
func PanicHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				if p != http.ErrAbortHandler {
					ReportPanic(p)
				}
				panic(p)
			}
		}()
		h.ServeHTTP(w, r)
	})
}

// Crash adds one stack to the counts of the current day (memory only, as
// Observe). The janitor writes it to the state store.
func (a *Aggregator) Crash(frames []string) {
	if a == nil || len(frames) == 0 {
		return
	}
	day := DayOf(a.now())
	a.mu.Lock()
	defer a.mu.Unlock()
	d := a.dayLocked(day)
	d.Crashes = mergeCrash(d.Crashes, Crash{Count: 1, Frames: frames})
}
