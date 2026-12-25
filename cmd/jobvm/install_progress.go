// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The progress of the apply of "jobvm install". Terraform needs 5 to 10
// minutes, and jobvm install shows its output only after a failure.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/progress"
)

// applyEvery is the time between two progress lines when the output is not
// a terminal. Tests replace it.
var applyEvery = 30 * time.Second

// applyTool is tool with progress. At a terminal the progress line of the
// CLI counts the resources. Else, for example with --json, one line comes
// each 30 seconds. The lines of the tool can hold values: only the counts
// are printed.
func (i *installer) applyTool(ctx context.Context, args ...string) (int, string, error) {
	total := 0
	if p := i.planned; p != nil {
		total = p.Add + p.Change + p.Destroy + 2*p.Replace // a replace is a destroy and a create
	}
	ctx, step := progress.Begin(ctx, "applies the plan: resources", total)
	w := &applyWriter{total: total, start: time.Now(), last: time.Now(), step: step}
	if step == nil {
		w.out = i.out
	}
	code, err := i.runIaC(ctx, w, w, args...)
	if err != nil {
		return code, w.all.String(), fmt.Errorf("%s %s: %w", i.o.IaC, args[0], err)
	}
	return code, w.all.String(), nil
}

// applyWriter keeps the output of the apply and counts the finished
// resources.
type applyWriter struct {
	all         bytes.Buffer
	line        []byte // the start of a line with no end yet
	out         io.Writer
	step        *progress.Step
	done, total int
	start, last time.Time
}

func (w *applyWriter) Write(p []byte) (int, error) {
	w.all.Write(p)
	w.line = append(w.line, p...)
	for {
		n := bytes.IndexByte(w.line, '\n')
		if n < 0 {
			break
		}
		if resourceDone(string(w.line[:n])) {
			w.done++
			w.step.Add(1)
		}
		w.line = w.line[n+1:]
	}
	if now := time.Now(); w.out != nil && now.Sub(w.last) >= applyEvery {
		w.last = now
		fmt.Fprintf(w.out, "  %d of %d resources done (%s)\n", w.done, w.total, now.Sub(w.start).Round(time.Second))
	}
	return len(p), nil
}

// resourceDone tells if a line of the apply ends one change, for example
// "module.jobvm.google_x.y: Creation complete after 3s [id=...]".
func resourceDone(line string) bool {
	for _, s := range []string{": Creation complete after ", ": Modifications complete after ", ": Destruction complete after "} {
		if strings.Contains(line, s) {
			return true
		}
	}
	return false
}
