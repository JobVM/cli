// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/control"
	"github.com/jobvm/cli/internal/spend"
	"github.com/jobvm/cli/provider"
)

func fakeControlTarget(t *testing.T, st provider.StateStore) {
	t.Helper()
	old := controlTarget
	controlTarget = func(context.Context, common) (provider.StateStore, string, error) { return st, "production", nil }
	t.Cleanup(func() { controlTarget = old })
}

func TestControlStatusAndSetMode(t *testing.T) {
	st := &provider.MemState{}
	fakeControlTarget(t, st)
	ctx := context.Background()
	runOut := func(args ...string) (int, string, error) {
		var out bytes.Buffer
		code, err := run(ctx, args, &out)
		return code, out.String(), err
	}

	code, out, err := runOut("control", "status", "--project", "proj-p1")
	if err != nil || code != 0 || !strings.Contains(out, "jobvm control: active") || !strings.Contains(out, "never set") ||
		!strings.Contains(out, "new jobs: allowed") {
		t.Fatalf("status: %d %v\n%s", code, err, out)
	}

	// A reason is necessary, and the mode must be known.
	if code, _, err := runOut("control", "set-mode", "draining", "--project", "proj-p1"); code != 2 || err == nil {
		t.Errorf("no reason: %d %v", code, err)
	}
	if code, _, err := runOut("control", "set-mode", "stopped", "--reason", "x", "--project", "proj-p1"); code != 2 || err == nil {
		t.Errorf("bad mode: %d %v", code, err)
	}
	if code, _, _ := runOut("control", "bogus"); code != 2 {
		t.Errorf("bad command: %d", code)
	}

	// The flags come first: an error tells the order.
	for _, c := range []struct {
		want string
		args []string
	}{
		{"put the command before the flags", []string{"control", "--project", "proj-p1", "set-mode", "draining", "--reason", "x"}},
		{"set-mode needs a mode", []string{"control", "set-mode", "--project", "proj-p1", "--reason", "x"}},
		{`unknown argument "now"`, []string{"control", "set-mode", "draining", "--project", "proj-p1", "--reason", "x", "now"}},
	} {
		if code, _, err := runOut(c.args...); code != 2 || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %d %v, want %q", c.args, code, err, c.want)
		}
	}

	// The mode can come after the flags.
	code, out, err = runOut("control", "set-mode", "--project", "proj-p1", "--by", "ops", "draining", "--reason", "image upgrade")
	if err != nil || code != 0 || !strings.Contains(out, "The operator mode is draining (it was active).") || !strings.Contains(out, "within about 30s") ||
		!strings.Contains(out, "To go back: jobvm control set-mode active") {
		t.Fatalf("set-mode: %d %v\n%s", code, err, out)
	}
	s := &control.Store{State: st, Env: "production", TTL: -1}
	got, _ := s.Get(ctx, time.Now())
	if got.Effective() != control.Draining || got.By != "ops" || got.Reason != "image upgrade" || got.Seq != 1 {
		t.Fatalf("state %+v", got)
	}
	// The same mode again: nothing to do.
	if code, out, err := runOut("control", "set-mode", "draining", "--reason", "again", "--project", "proj-p1"); err != nil || code != 0 ||
		!strings.Contains(out, "Nothing to do") {
		t.Fatalf("same mode: %d %v %s", code, err, out)
	}

	_, out, _ = runOut("control", "status", "--project", "proj-p1")
	for _, want := range []string{"jobvm control: draining", `by "ops" (claimed): "image upgrade"`, "new jobs: held", "jobvm control set-mode active"} {
		if !strings.Contains(out, want) {
			t.Errorf("status has no %q:\n%s", want, out)
		}
	}

	// The budget stop shows in the status too: one gate.
	now := time.Now()
	l := &spend.Ledger{Store: st, Env: "production", TTL: -1}
	n := spend.Notification{BudgetDisplayName: "b", CostAmount: 120, BudgetAmount: 100, CurrencyCode: "USD",
		CostIntervalStart: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)}
	if _, _, err := l.ApplyBudget(ctx, n, 1, now); err != nil {
		t.Fatal(err)
	}
	if code, out, _ = runOut("control", "set-mode", "active", "--reason", "done", "--project", "proj-p1"); code != 0 {
		t.Fatal(code, out)
	}
	// The way back to active is no next step after a change to active.
	if strings.Contains(out, "To go back") {
		t.Errorf("set-mode active prints the way back to active:\n%s", out)
	}
	code, out, _ = runOut("control", "status", "--project", "proj-p1", "--json")
	var js controlStatus
	if err := json.Unmarshal([]byte(out), &js); err != nil || code != 0 {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if js.ByChecked || !strings.Contains(out, `"by_checked": false`) {
		t.Errorf("json status must say that by is not checked:\n%s", out)
	}
	if js.Mode != control.Active || !js.BudgetStop || !js.HoldsNew || js.HoldsHand || len(js.History) != 1 || js.History[0].Mode != control.Draining {
		t.Errorf("json status %+v", js)
	}
}

// Operator text is data: set-mode removes the control characters, and
// status shows the reason and the name quoted, also for an object that
// an older version or another writer left with control characters.
func TestControlStatusQuotesOperatorText(t *testing.T) {
	st := &provider.MemState{}
	fakeControlTarget(t, st)
	ctx := context.Background()
	var out bytes.Buffer
	if code, err := run(ctx, []string{"control", "set-mode", "paused", "--reason", "fix\n\x1b[31mok", "--by", "a\rb", "--project", "proj-p1"}, &out); err != nil || code != 0 {
		t.Fatalf("set-mode: %d %v\n%s", code, err, out.String())
	}
	s := &control.Store{State: st, Env: "production", TTL: -1}
	got, _ := s.Get(ctx, time.Now())
	if got.Reason != "fix  [31mok" || got.By != "a b" {
		t.Fatalf("stored reason %q, by %q", got.Reason, got.By)
	}
	// An object with control characters, written with no CLI.
	bad := got
	bad.Reason, bad.By = "x\n\x1b[2Jy", "evil\nfake: line"
	bad.History = []control.Change{{Mode: "pa\x1bused", Reason: "r\n", By: "b\x07", At: time.Now()}}
	b, _ := json.Marshal(bad)
	_, ver, _ := st.Get(ctx, s.Key())
	if err := st.Put(ctx, s.Key(), b, ver); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code, err := run(ctx, []string{"control", "status", "--project", "proj-p1"}, &out); err != nil || code != 0 {
		t.Fatalf("status: %d %v", code, err)
	}
	text := out.String()
	for _, c := range text {
		if c < 0x20 && c != '\n' || c == 0x7f {
			t.Fatalf("status has the control character %q:\n%s", c, text)
		}
	}
	for _, want := range []string{`by "evil\nfake: line" (claimed): "x\n\x1b[2Jy"`, `"pa\x1bused" by "b\a" (claimed): "r\n"`} {
		if !strings.Contains(text, want) {
			t.Errorf("status has no %s:\n%s", want, text)
		}
	}
}
