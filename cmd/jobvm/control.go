// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/control"
	"github.com/jobvm/cli/internal/spend"
	"github.com/jobvm/cli/provider"
)

// controlTarget finds the state store and the environment of the install
// (the same target as "jobvm spend"). Tests replace it.
var controlTarget = func(ctx context.Context, c common) (provider.StateStore, string, error) {
	st, env, _, err := spendTarget(ctx, c)
	return st, env, err
}

const controlUsage = `usage: jobvm control status|set-mode --project P [--region R] [--name jobvm]

  status                  the operator mode, the reason, who set it and when,
                          the last changes, and the budget stop (--json)
  set-mode MODE --reason TEXT [--by NAME]
                          set the operator mode (writes the state object):
    active    the default, and to resume: new jobs get runners
    draining  running jobs finish; no new job VM, hedge, warm pool VM or
              pre-start VM; new jobs wait
    paused    draining, and also no free runner hand-out to a waiting job,
              and the warm pools shrink to zero

  To pause is "set-mode paused", to drain is "set-mode draining", and to
  resume is "set-mode active". The page of the console is "Pause and resume".

  Examples:
    Stop all new jobs:
      jobvm control set-mode paused --reason "upgrade" --project my-project
    Start them again (resume):
      jobvm control set-mode active --reason "done" --project my-project
`

// controlStatus is the output of "jobvm control status --json".
type controlStatus struct {
	Mode       string           `json:"mode"`
	State      control.State    `json:"state"`
	HoldsNew   bool             `json:"holds_new_work"`
	HoldsHand  bool             `json:"holds_hand_out"`
	BudgetStop bool             `json:"budget_stop_active"`
	Budget     *spend.Stop      `json:"budget,omitempty"`
	CacheTTL   string           `json:"cache_ttl"`
	History    []control.Change `json:"history,omitempty"`
	// ByChecked is always false: state.by and history[].by are the
	// names that the callers of set-mode gave (--by or $USER). Nothing
	// checks them. The record of the account that wrote the object is
	// the Data Access audit log of Cloud Storage, when it is on.
	ByChecked bool `json:"by_checked"`
}

// controlCmd is "jobvm control": the operator mode of the install
// (docs/runner-lifecycle.md, "Operator modes"). "set-mode" writes one
// state object; the controller announces the change (the log line and
// the event control.mode) at its next lost VM check (each minute) or
// janitor run (each 10 minutes).
func controlCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprint(out, controlUsage)
		if len(args) > 0 {
			if slices.Contains([]string{"-h", "-help", "--help"}, args[0]) {
				return 0, nil
			}
			return 2, errors.New("put the command before the flags: jobvm control status --project P, or jobvm control set-mode MODE --reason TEXT --project P")
		}
		return 2, nil
	}
	sub, rest := args[0], args[1:]
	if sub != "status" && sub != "set-mode" {
		fmt.Fprint(out, controlUsage)
		return 2, fmt.Errorf("unknown control command %q", sub)
	}
	mode := ""
	if sub == "set-mode" && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		mode, rest = rest[0], rest[1:]
	}
	fs := flag.NewFlagSet("control "+sub, flag.ContinueOnError)
	var c common
	c.bindInstall(fs)
	asJSON := fs.Bool("json", false, "status: print JSON")
	reason := fs.String("reason", "", "set-mode: why the mode changes (necessary; the controller log shows it)")
	by := fs.String("by", "", "set-mode: the operator name in the state (default: $USER); a claim that nothing checks")
	if err := parseFlags(fs, rest, out, controlUsage); err != nil {
		return 2, err
	}
	if sub == "set-mode" {
		// The mode can also come after the flags.
		if left := fs.Args(); mode == "" && len(left) > 0 {
			mode = left[0]
			if err := fs.Parse(left[1:]); err != nil {
				return 2, err
			}
		}
		if mode == "" {
			fmt.Fprint(out, controlUsage)
			return 2, errors.New("set-mode needs a mode: active, draining or paused")
		}
		m, err := control.ParseMode(mode)
		if err != nil {
			return 2, err
		}
		mode = m
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("unknown argument %q", fs.Arg(0))
	}
	if sub == "set-mode" && strings.TrimSpace(*reason) == "" {
		return 2, errors.New("set-mode needs --reason TEXT")
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	st, env, err := controlTarget(ctx, c)
	if err != nil {
		return 1, err
	}
	store := &control.Store{State: st, Env: env, TTL: -1}
	now := time.Now()
	if sub == "set-mode" {
		who := *by
		if who == "" {
			who = firstEnv("USER", "LOGNAME")
		}
		before, after, err := store.Set(ctx, mode, *reason, who, now)
		if errors.Is(err, control.ErrSameMode) {
			fmt.Fprintf(out, "The install is %s already. Nothing to do.\n", before.Effective())
			return 0, nil
		}
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(out, "The operator mode is %s (it was %s).\n", after.Effective(), before.Effective())
		fmt.Fprintf(out, "All controller instances use it within about %s.\n", control.DefaultCacheTTL)
		switch after.Effective() {
		case control.Active:
			fmt.Fprintln(out, "New jobs get runners. The controller relaunches up to 1,000 held jobs within about 1 minute (the lost VM check), or at the next janitor run (every 10 minutes) when that check is off; the launch skips a job that is not queued.")
		case control.Draining:
			fmt.Fprintln(out, "Running jobs finish. New jobs wait. Idle runners go away by the usual idle rules.")
		case control.Paused:
			fmt.Fprintln(out, "Running jobs finish. New jobs wait. No free runner goes to a waiting job, and the warm pools shrink to zero.")
		}
		if after.Effective() != control.Active {
			fmt.Fprintln(out, c.cmd("To go back: jobvm control set-mode active --reason TEXT"))
		}
		return 0, nil
	}
	cur, err := store.Get(ctx, now)
	if err != nil {
		return 1, err
	}
	s := controlStatus{Mode: cur.Effective(), State: cur, HoldsNew: cur.HoldsNewWork(), HoldsHand: cur.HoldsHandOut(),
		CacheTTL: control.DefaultCacheTTL.String(), History: cur.History}
	l := &spend.Ledger{Store: st, Env: env, TTL: -1}
	if stop, err := l.GetStop(ctx, now); err == nil && stop.Active(now) {
		s.BudgetStop, s.Budget = true, &stop
		s.HoldsNew = true
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(s)
	}
	writeControlStatus(out, c, s)
	return 0, nil
}

func writeControlStatus(out io.Writer, c common, s controlStatus) {
	fmt.Fprintf(out, "jobvm control: %s\n", s.Mode)
	if s.State.Seq > 0 {
		fmt.Fprintf(out, "  set %s by %s: %q\n", s.State.At.UTC().Format(time.RFC3339), changeWho(s.State.Change), s.State.Reason)
	} else {
		fmt.Fprintln(out, "  never set: the default mode")
	}
	switch s.Mode {
	case control.Draining:
		fmt.Fprintln(out, "  running jobs finish; new jobs wait (no job VM, hedge, warm pool VM or pre-start VM)")
	case control.Paused:
		fmt.Fprintln(out, "  running jobs finish; new jobs wait; no free runner hand-out; the warm pools shrink to zero")
	}
	if s.BudgetStop {
		fmt.Fprintf(out, "budget stop: ACTIVE until %s; it also holds new jobs (%s)\n", s.Budget.Until.UTC().Format(time.RFC3339), c.cmd("jobvm spend status"))
	}
	if s.HoldsNew {
		fmt.Fprintln(out, "new jobs: held")
	} else {
		fmt.Fprintln(out, "new jobs: allowed")
	}
	if s.Mode != control.Active {
		fmt.Fprintln(out, c.cmd("  run \"jobvm control set-mode active --reason TEXT\" to allow new jobs"))
	}
	if len(s.History) > 0 {
		fmt.Fprintln(out, "earlier changes:")
		for i, h := range s.History {
			if i >= 5 {
				break
			}
			fmt.Fprintf(out, "  %s %s by %s: %q\n", h.At.UTC().Format(time.RFC3339), historyMode(h.Mode), changeWho(h), h.Reason)
		}
	}
	fmt.Fprintf(out, "Each controller instance reads the mode again after %s.\n", s.CacheTTL)
}

// changeWho is control.Change.Who with the name as data (quoteOrDash).
func changeWho(c control.Change) string {
	if c.By != "" {
		c.By = quoteOrDash(c.By)
	}
	return c.Who()
}

// historyMode shows the mode of an earlier change: the mode, or the
// quoted text of an unknown mode.
func historyMode(m string) string {
	if p, err := control.ParseMode(m); err == nil && p == m {
		return m
	}
	return fmt.Sprintf("%q", m)
}

// quoteOrDash shows operator text as data: quoted, with each control
// character escaped (%q), or "-" for no text. The state object can have
// text of an older version, or text that a caller wrote with no
// "jobvm control" command.
func quoteOrDash(s string) string {
	if s == "" {
		return "-"
	}
	return fmt.Sprintf("%q", s)
}
