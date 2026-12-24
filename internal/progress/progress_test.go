// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package progress

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// terminal keeps what the line and the test write. The lock is for the race
// detector: the line writes from its own goroutine.
type terminal struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (t *terminal) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.Write(p)
}

func (t *terminal) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.String()
}

func start(w io.Writer, width int) (*Line, context.Context) {
	l := Start(w, func() int { return width })
	return l, With(context.Background(), l)
}

// at waits d and lets the line do its work of that moment.
func at(d time.Duration) { time.Sleep(d); synctest.Wait() }

// screen is the last row of a terminal that got s.
func screen(s string) string {
	row, col := []rune{}, 0
	for _, r := range s {
		switch r {
		case '\n':
			row, col = nil, 0
		case '\r':
			col = 0
		default:
			if col == len(row) {
				row = append(row, r)
			} else {
				row[col] = r
			}
			col++
		}
	}
	return strings.TrimRight(string(row), " ")
}

// A command that ends in less than 2 s shows no line at all.
func TestQuickCommandHasNoLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b terminal
		l, _ := start(&b, 80)
		at(1900 * time.Millisecond)
		l.Stop()
		if b.String() != "" {
			t.Errorf("wrote %q", b.String())
		}
	})
}

// The line comes after 2 s, tells what the command does and the count,
// and is gone at the end.
func TestLineComesAndGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b terminal
		l, ctx := start(&b, 80)
		Say(ctx, "reads Cloud Run")
		at(2 * time.Second)
		if s := screen(b.String()); s != "jobvm: reads Cloud Run (2 s)" {
			t.Errorf("line %q", s)
		}
		sctx, s := Reading(ctx, "reads job events")
		s.Add(1400)
		_, again := Reading(sctx, "reads log lines") // the inner reader keeps the text
		again.Add(1000)
		Say(sctx, "reads Cloud Logging")
		at(time.Second)
		if s := screen(b.String()); s != "jobvm: reads job events, 2,400 so far (3 s)" {
			t.Errorf("line %q", s)
		}
		cctx, c := Begin(ctx, "runs the checks", 40)
		c.Add(12)
		_, none := Reading(cctx, "reads log lines") // log lines are not checks
		none.Add(500)
		at(time.Second)
		if s := screen(b.String()); s != "jobvm: runs the checks, 12 of 40 done (4 s)" {
			t.Errorf("line %q", s)
		}
		l.Stop()
		l.Stop()
		if s := screen(b.String()); s != "" {
			t.Errorf("after the end: %q", s)
		}
	})
}

// An output removes the line, and the line comes back after 2 s with no
// output. It does not come back while a question waits for its answer.
func TestLineAndOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b terminal // stdout and stderr are the same terminal
		l, _ := start(&b, 80)
		out := l.Writer(&b)
		at(3 * time.Second)
		_, _ = io.WriteString(out, "row\n")
		if s := b.String(); !strings.HasSuffix(s, "\rrow\n") {
			t.Errorf("output %q", s)
		}
		at(1500 * time.Millisecond)
		if s := screen(b.String()); s != "" {
			t.Errorf("1.5 s after the output: %q", s)
		}
		at(1500 * time.Millisecond)
		if s := screen(b.String()); s == "" {
			t.Error("no line 3 s after the output")
		}
		_, _ = io.WriteString(out, "Continue? [y/N] ")
		at(time.Minute)
		if s := screen(b.String()); s != "Continue? [y/N]" {
			t.Errorf("the question is %q", s)
		}
		l.Stop()
	})
}

// A phone has about 45 columns. A line that wraps stays on the screen.
func TestLineFitsTheTerminal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b terminal
		l, ctx := start(&b, 30)
		Say(ctx, strings.Repeat("long ", 20))
		at(5 * time.Second)
		l.Stop()
		for _, p := range strings.Split(b.String(), "\r") {
			if len(p) > 29 {
				t.Errorf("%d characters: %q", len(p), p)
			}
		}
	})
}

// Without a line all functions do nothing.
func TestNoLine(t *testing.T) {
	var l *Line
	ctx := With(context.Background(), l)
	Say(ctx, "x")
	_, s := Begin(ctx, "x", 3)
	s.Add(1)
	_, s = Reading(ctx, "x")
	s.Add(1)
	l.Stop()
	if w := l.Writer(io.Discard); w != io.Discard {
		t.Error("another writer")
	}
}

// A note is a full line. It comes one time, also after the progress line.
func TestNote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b terminal
		l, ctx := start(&b, 80)
		at(3 * time.Second)
		NoteOnce(ctx, "k", "Note: x")
		NoteOnce(ctx, "k", "Note: x")
		l.Stop()
		if s := b.String(); !strings.HasSuffix(s, "\rNote: x\n") || strings.Count(s, "Note: x") != 1 {
			t.Errorf("output %q", s)
		}
		NoteOnce(context.Background(), "k", "Note: y") // no line: no note
	})
}
