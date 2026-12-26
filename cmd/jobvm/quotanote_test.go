// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
)

func TestNoteQuotaWait(t *testing.T) {
	defer func(w io.Writer) { stderr = w }(stderr)
	var b bytes.Buffer
	stderr = &b
	h := &hint{}
	ctx := context.WithValue(t.Context(), hintKey{}, h)
	h.noteQuotaWait(41200 * time.Millisecond)
	if want := "Cloud Logging: too many reads in this minute. The command continues in 42 seconds.\n"; b.String() != want {
		t.Errorf("%q, want %q", b.String(), want)
	}
	// The fast command comes one time: at the first wait, or with the error.
	setFaster(ctx, "Faster: x")
	b.Reset()
	h.noteQuotaWait(time.Second)
	h.noteQuotaWait(time.Second)
	if n := strings.Count(b.String(), "Faster: x\n"); n != 1 {
		t.Errorf("%d times:\n%s", n, b.String())
	}
	setFaster(ctx, "Faster: y")
	if err := quotaHint(ctx, errors.New("z")); err.Error() != "z" {
		t.Error(err)
	}
	if err := quotaHint(ctx, core.ErrReadQuota); !errors.Is(err, core.ErrReadQuota) || !strings.HasSuffix(err.Error(), ". Faster: y") {
		t.Error(err)
	}
}

// TestHintOfOneCommand: a command never shows the hint of another command of
// the same process.
func TestHintOfOneCommand(t *testing.T) {
	defer func(w io.Writer) { stderr = w }(stderr)
	var b bytes.Buffer
	stderr = &b
	one, two := withQuotaNote(t.Context()), withQuotaNote(t.Context())
	setFaster(one, "Faster: one")
	core.NotePause(two, 5*time.Second)
	if err := quotaHint(two, core.ErrReadQuota); strings.Contains(b.String()+err.Error(), "Faster") {
		t.Errorf("the hint of another command: %q, %v", b.String(), err)
	}
	setFaster(t.Context(), "Faster: no command") // a caller without run
	core.NotePause(one, 5*time.Second)
	if n := strings.Count(b.String(), "Faster: one\n"); n != 1 || strings.Contains(b.String(), "no command") {
		t.Errorf("the own hint %d times:\n%s", n, b.String())
	}
}

// TestToolCallsOwnWaitLimit: a tool call of "jobvm mcp", or a read of its event
// streams, that uses all its wait time takes none from the next one.
func TestToolCallsOwnWaitLimit(t *testing.T) {
	defer func(w io.Writer) { stderr = w }(stderr)
	stderr = io.Discard
	synctest.Test(t, func(t *testing.T) {
		waits := func(ctx context.Context) (n int) {
			for core.QuotaWait(ctx, 25*time.Second) {
				n++
			}
			return n
		}
		var got []int
		s := &mcpServer{Call: func(ctx context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
			got = append(got, waits(ctx))
			return json.RawMessage("{}"), nil
		}}
		e := &eventServer{Read: func(ctx context.Context, _ time.Time, _ string, _ int) ([]events.Record, error) {
			got = append(got, waits(ctx))
			return nil, nil
		}}
		ctx := withQuotaNote(t.Context()) // of the command "jobvm mcp"
		s.base = ctx
		m := rpcMsg{Method: "tools/call", Params: json.RawMessage(`{"name":"doctor"}`)}
		for range 2 {
			if _, err := s.handle(ctx, mcpRequest{}, m); err != nil {
				t.Fatal(err)
			}
		}
		for _, names := range []string{"a", "b"} {
			if _, _, err := e.read(ctx, time.Now(), names); err != nil {
				t.Fatal(err)
			}
		}
		// A client with tasks does not wait for the call: it has more time.
		tm := rpcMsg{Method: "tools/call", Params: json.RawMessage(`{"name":"get_overview"}`)}
		mr := mcpRequest{Modern: true, Version: mcpModern, Exts: map[string]json.RawMessage{extTasks: nil}}
		s.Ext = &mcpExt{}
		if res, err := s.handle(ctx, mr, tm); err != nil || res["resultType"] != "task" {
			t.Fatal(res, err)
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait() // the task wrote its number
		// A tool call has 45 s: one wait. An event read has one minute: two.
		if want := []int{1, 1, 2, 2, 3}; !slices.Equal(got, want) {
			t.Errorf("waits of 25 s: %v, want %v", got, want)
		}
	})
}

func TestCostReportFor(t *testing.T) {
	day := 24 * time.Hour
	for _, c := range []struct {
		d              time.Duration
		by, repo, want string
	}{
		{7 * day, "repo", "", "jobvm cost report --since 7d"},
		{30 * day, "workflow", "acme/web", "jobvm cost report --since 30d --by workflow --repo acme/web"},
	} {
		if got := costReportFor(c.d, c.by, c.repo); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}
