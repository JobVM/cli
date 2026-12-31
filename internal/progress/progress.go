// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package progress shows one line on the terminal while a command of the
// jobvm CLI works and prints nothing: "jobvm: reads job events, 2,400 so
// far (12 s)". The line goes away before each output and at the end.
//
// The line travels in the context. Code below a command tells what it
// does with Say, Begin and Reading. Without a line in the context (the
// controller, a pipe, --json, a test) these functions do nothing.
package progress

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Defaults of Start.
const (
	After = 2 * time.Second // the silence before the line comes
	Every = time.Second     // the time between two updates
)

// Line is the progress line of one command. A nil Line does nothing.
type Line struct {
	w     io.Writer
	width func() int
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once

	mu     sync.Mutex
	start  time.Time
	output time.Time // the last output of the command, or the start
	open   bool      // the last output has no line end: a question waits
	text   string
	step   *Step
	shown  int // the characters of the line on the screen; 0: no line
	notes  map[string]bool
}

// Step is one part of the work with a count. A nil Step does nothing.
type Step struct {
	line     *Line
	text     string
	n, total int // total 0: not known
}

type (
	lineKey struct{}
	stepKey struct{}
)

// Start starts a line on w, a terminal with width() columns. Stop ends it.
func Start(w io.Writer, width func() int) *Line {
	now := time.Now()
	l := &Line{w: w, width: width, start: now, output: now, text: "works",
		stop: make(chan struct{}), done: make(chan struct{})}
	go l.run()
	return l
}

func (l *Line) run() {
	defer close(l.done)
	t := time.NewTimer(After)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			t.Reset(l.tick())
		}
	}
}

// tick shows the line when the command is silent for After. It returns
// the time to the next tick.
func (l *Line) tick() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if quiet := now.Sub(l.output); quiet < After {
		return After - quiet
	}
	if !l.open {
		l.show(now)
	}
	return Every
}

func (l *Line) show(now time.Time) {
	text := l.text
	if s := l.step; s != nil {
		text = s.text
		switch {
		case s.total > 0:
			text += fmt.Sprintf(", %s of %s done", number(s.n), number(s.total))
		case s.n > 0:
			text += ", " + number(s.n) + " so far"
		}
	}
	text = fmt.Sprintf("jobvm: %s (%d s)", text, int(now.Sub(l.start).Seconds()))
	// A line that wraps cannot be removed with a carriage return.
	if limit := l.width() - 1; limit > 0 && utf8.RuneCountInString(text) > limit {
		text = string([]rune(text)[:limit])
	}
	n := utf8.RuneCountInString(text)
	fmt.Fprint(l.w, "\r"+text+strings.Repeat(" ", max(0, l.shown-n)))
	l.shown = n
}

func (l *Line) clear() {
	if l.shown > 0 {
		fmt.Fprint(l.w, "\r"+strings.Repeat(" ", l.shown)+"\r")
		l.shown = 0
	}
}

// Stop removes the line and ends the updates.
func (l *Line) Stop() {
	if l == nil {
		return
	}
	l.once.Do(func() { close(l.stop) })
	<-l.done
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clear()
}

// Writer returns a writer for the output of the command: it removes the
// line before each write to w. After an output with no line end (a
// question) the line does not come back before the next full line.
func (l *Line) Writer(w io.Writer) io.Writer {
	if l == nil {
		return w
	}
	return lineWriter{l, w}
}

type lineWriter struct {
	l *Line
	w io.Writer
}

func (o lineWriter) Write(p []byte) (int, error) {
	o.l.mu.Lock()
	defer o.l.mu.Unlock()
	o.l.clear()
	if len(p) > 0 {
		o.l.output, o.l.open = time.Now(), p[len(p)-1] != '\n'
	}
	return o.w.Write(p)
}

// With returns a context that has the line l.
func With(ctx context.Context, l *Line) context.Context {
	if l == nil {
		return ctx
	}
	return context.WithValue(ctx, lineKey{}, l)
}

func lineOf(ctx context.Context) *Line { l, _ := ctx.Value(lineKey{}).(*Line); return l }

// Say tells what the command does now, for example "reads Cloud Run".
// Inside a step the text of the step stays.
func Say(ctx context.Context, text string) {
	l := lineOf(ctx)
	if l == nil || ctx.Value(stepKey{}) != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text, l.step = text, nil
}

// Begin starts a step. The context is for the work of the step: a Say
// below it does not replace the text. total is the count of the parts, or
// 0 when it is not known.
func Begin(ctx context.Context, text string, total int) (context.Context, *Step) {
	l := lineOf(ctx)
	if l == nil {
		return ctx, nil
	}
	s := &Step{line: l, text: text, total: total}
	l.mu.Lock()
	l.step = s
	l.mu.Unlock()
	return context.WithValue(ctx, stepKey{}, s), s
}

// Reading returns the step that counts read entries: the step of ctx, or
// a new step with this text. A step that counts its parts (total) does not
// count entries; then Reading returns nil.
func Reading(ctx context.Context, text string) (context.Context, *Step) {
	if s, _ := ctx.Value(stepKey{}).(*Step); s != nil {
		if s.total > 0 {
			return ctx, nil
		}
		return ctx, s
	}
	return Begin(ctx, text, 0)
}

// Add adds n to the count of the step.
func (s *Step) Add(n int) {
	if s == nil {
		return
	}
	s.line.mu.Lock()
	defer s.line.mu.Unlock()
	s.n += n
}

// NoteOnce prints a full line for the person at the terminal, one time for
// each key. Without a line in ctx it prints nothing.
func NoteOnce(ctx context.Context, key, text string) {
	l := lineOf(ctx)
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.notes[key] {
		return
	}
	if l.notes == nil {
		l.notes = map[string]bool{}
	}
	l.notes[key] = true
	l.clear()
	fmt.Fprintln(l.w, text)
}

// number writes n with a comma between groups of three digits.
func number(n int) string {
	s := strconv.Itoa(n)
	start := 0
	if n < 0 {
		start = 1
	}
	for i := len(s) - 3; i > start; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
