// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// "jobvm install --json": one JSON object on stdout after the run, and the
// text on stderr. The names follow "jobvm doctor --json" (core.Doc).

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	scrubpkg "github.com/jobvm/cli/internal/scrub"
	"github.com/jobvm/cli/provider"
)

// installStderr gets the text of "jobvm install --json". Tests replace it.
var installStderr io.Writer = os.Stderr

// installDoc is the JSON output of "jobvm install --json".
type installDoc struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
	// Settings are the settings of main.tf, or the planned settings when
	// main.tf is not written. Absent when a flag is wrong or differs from
	// main.tf.
	Settings    *installSettings `json:"settings,omitempty"`
	OK          bool             `json:"ok"`     // the exit code is 0
	Status      string           `json:"status"` // done, stopped, error or approval_required
	ExitCode    int              `json:"exit_code"`
	ExitMeaning string           `json:"exit_meaning"`
	Step        installStep      `json:"step"` // the last step that started
	Reason      string           `json:"reason"`
	// Details has the end of a failed tool output, or the commands of the
	// step that the user must do.
	Details []string `json:"details,omitempty"`
	Next    string   `json:"next_step"`
	// NextCommand is the command after the actions of next_step. It is
	// absent with approval_required: a script that runs next_command in a
	// loop must not approve a plan. It is also absent after a refusal
	// (errRefused): the same command stops again.
	NextCommand string `json:"next_command,omitempty"`
	// ApproveCommand is there only with approval_required. A caller runs
	// it only after the user approved the plan.
	ApproveCommand string        `json:"approve_command,omitempty"`
	Plan           *installPlan  `json:"plan,omitempty"` // only with approval_required
	Checks         []core.Report `json:"checks"`         // the doctor results that are not PASS
}

// installStep is a step of jobvm install. Number 0 (ID "start") is the
// time before step 1: the flags and the install folder.
type installStep struct {
	Number int    `json:"number"`
	Total  int    `json:"total"`
	ID     string `json:"id"`
	Title  string `json:"title"`
}

// installPlan is the saved plan that needs the approval of the user.
type installPlan struct {
	// File is the absolute path. Absent for jobvm apply, which deletes its
	// plan at each end.
	File string `json:"file,omitempty"`
	// Fingerprint is the value for --approve-apply of jobvm apply. Absent
	// for jobvm install.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Summary has the keys add, change, destroy and replace. A replaced
	// resource counts in replace only. It is never null.
	Summary map[string]int `json:"summary"`
	// Cautions are the resources that the plan destroys or replaces, the
	// resources with an action that is in no count (forget), and a changed
	// env of the controller.
	Cautions []string `json:"cautions"`
}

var (
	installStatuses = map[int]string{0: "done", 1: "stopped", 2: "error", exitApproval: "approval_required"}
	exitMeanings    = map[int]string{
		0:            "done: the controller is ready; the GitHub App steps are for the user",
		1:            "a stop with a FAIL or a step for the user",
		2:            "an error",
		exitApproval: "the stop before the apply: the plan needs the approval of the user; this is not a FAIL",
	}
)

// wantsJSON tells if the arguments have --json. It reads the arguments
// itself: an error of the flag parser must be JSON too.
func wantsJSON(args []string) bool {
	on := false
	for _, a := range args {
		if a == "--" {
			break
		}
		name, val, hasVal := strings.Cut(a, "=")
		if name != "--json" && name != "-json" {
			continue
		}
		b, err := strconv.ParseBool(val)
		on = !hasVal || err != nil || b
	}
	return on
}

// scrubWriter puts each write through the secret scrub. The installer
// writes a full text with each call.
type scrubWriter struct{ w io.Writer }

func (s scrubWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(s.w, scrubpkg.Text(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// installJSON runs jobvm install with the text on stderr, and then prints
// one JSON object on out. An error is in the JSON; it also goes back to
// main, which prints it on stderr. A panic is an error too.
func installJSON(ctx context.Context, args []string, out io.Writer) (int, error) {
	return jsonRun(ctx, &installer{o: &initOpts{}, out: scrubWriter{installStderr}, json: true}, args, out)
}

func jsonRun(ctx context.Context, i *installer, args []string, out io.Writer) (int, error) {
	code, err := i.mainRecover(ctx, args)
	if errors.Is(err, flag.ErrHelp) {
		return 0, nil
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if werr := enc.Encode(scrubInstallDoc(i.doc(code, err))); werr != nil {
		return 2, werr
	}
	if err != nil {
		err = errors.New(scrubpkg.Text(err.Error()))
	}
	return code, err
}

// mainRecover is main with a panic as an error. The stack goes to the
// text output.
func (i *installer) mainRecover(ctx context.Context, args []string) (code int, err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(i.out, "\npanic: %v\n%s", r, debug.Stack())
			code, err = 2, fmt.Errorf("internal error: %v", r)
		}
	}()
	if i.ap != nil {
		return i.applyMain(ctx, args)
	}
	return i.main(ctx, args)
}

// jsonText changes the words that point to lines of the text output.
var jsonText = strings.NewReplacer(
	"the FAIL lines above", "the FAIL results in checks",
	"the step above", "the step in details",
	"the summary above", "plan.summary and plan.cautions",
	"the error above", "the error in details",
	"then answer yes, or give --approve-apply", "and ask the user to approve it",
	"then give --approve-apply again", "and ask the user to approve it",
	"then answer yes at a terminal, or give --approve-apply=FINGERPRINT", "and ask the user to approve it",
)

// doc makes the JSON object of a run. err is the error of main; for a
// stop, i.end has the reason.
func (i *installer) doc(code int, err error) installDoc {
	o := i.o
	d := installDoc{Provider: "gcp", Name: o.Name, OK: code == 0, Status: installStatuses[code],
		ExitCode: code, ExitMeaning: exitMeanings[code], Details: i.details, Checks: i.checks,
		Step: installStep{Number: i.n, Total: i.total(), ID: i.stepID, Title: i.stepName}}
	if i.settled {
		s := o.settings()
		d.Settings = &s
	}
	if i.ap != nil && code == 0 {
		d.ExitMeaning = "done: the plan is applied and the controller is ready, or the plan has no changes"
	}
	if i.n == 0 {
		d.Step.ID, d.Step.Title = "start", "read the flags and the install folder"
	}
	if d.Checks == nil {
		d.Checks = []core.Report{}
	}
	if i.end != nil {
		err = i.end // without the "step N/8" prefix
	}
	if err != nil {
		d.Reason = jsonText.Replace(err.Error())
	}
	switch code {
	case 0:
		if i.ap != nil {
			d.Reason = "the plan is applied and the controller is ready"
			if i.planned == nil {
				d.Reason = "nothing to do: the plan has no changes"
			}
			d.Next = "nothing"
			break
		}
		d.Reason = "JobVM is installed and the controller is ready"
		var steps []string
		for n, s := range i.nextSteps() {
			steps = append(steps, fmt.Sprintf("%d. %s", n+1, s))
		}
		d.Next = "For the user: " + strings.Join(steps, " ")
		d.NextCommand = o.doctorCmd("github", "--repo", o.Owner+"/REPO", "--json")
	case exitApproval:
		d.Plan = i.planDoc()
		d.Next = "show the user plan.summary, plan.cautions and the full plan (" + i.showPlanCmd() +
			"). Only after a clear yes of the user, run approve_command. It plans again, and it stops again when the plan is not the same"
		d.ApproveCommand = i.command(true, true)
	default:
		// Before step 1, the cause is a flag, a tool or a folder of another
		// install. The same command gives the same error.
		if !i.ready || i.n == 0 {
			d.Next, d.NextCommand = "fix the flags or the tools (reason), then run "+i.cmdName()+" again. next_command prints the flags", i.cmdName()+" -h"
			break
		}
		if next, ok := isRefused(err); ok {
			d.Next = next
			break
		}
		d.Next = "fix the cause (reason, details, checks), then run next_command. It skips the done steps"
		if code == 1 && !i.o.Yes && i.ap == nil {
			d.Next += ". With --json, jobvm install asks no question. To answer yes to each change except the apply, add --yes (ask the user first)"
		}
		// The flag applies only a plan that an earlier run showed.
		d.NextCommand = i.command(i.approve, true)
	}
	if c := d.NextCommand + d.ApproveCommand; scrubpkg.Text(c) != c {
		d.Next += ". The command had a secret value: replace " + scrubpkg.Redacted + " with the value before you run it"
	}
	return d
}

func (i *installer) planDoc() *installPlan {
	file := ""
	if i.ap == nil {
		file = filepath.Join(i.o.Dir, i.planFile())
		if abs, err := filepath.Abs(file); err == nil {
			file = abs
		}
	}
	p := &installPlan{File: file, Summary: map[string]int{}, Cautions: []string{}}
	if i.ap != nil {
		p.Fingerprint = i.planSum
	}
	if s := i.planned; s != nil {
		p.Summary = map[string]int{"add": s.Add, "change": s.Change, "destroy": s.Destroy, "replace": s.Replace}
		p.Cautions = slices.Concat(p.Cautions, s.Gone, s.Other, s.Notes)
	}
	return p
}

// command is the jobvm install command of this run, with the values that
// can come from the environment as flags. approve adds --approve-apply,
// and asJSON adds --json.
func (i *installer) command(approve, asJSON bool) string {
	o := i.o
	if i.ap != nil {
		return i.applyCommand(approve, asJSON)
	}
	a := []string{"jobvm install"}
	for _, f := range [][2]string{{"project", o.Project}, {"region", o.Region}, {"owner", o.Owner}, {"dir", o.Dir}} {
		a = append(a, "--"+f[0], core.ShellQuote(f[1]))
	}
	i.flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "project", "region", "owner", "dir", "approve-apply", "json":
			return
		}
		v := f.Value.String()
		if f.Name == "max-vms" {
			// --fit-quotas changed o.MaxVMs; the user gave this value.
			v = strconv.Itoa(o.maxVMsFlag)
		}
		b, isBool := f.Value.(interface{ IsBoolFlag() bool })
		switch {
		case !isBool || !b.IsBoolFlag():
			a = append(a, "--"+f.Name, core.ShellQuote(v))
		case v == "true":
			a = append(a, "--"+f.Name)
		case v != "false" || f.Name == "fit-quotas": // jobvm install fits by default
			a = append(a, "--"+f.Name+"="+core.ShellQuote(v))
		}
	})
	if asJSON {
		a = append(a, "--json")
	}
	if approve {
		a = append(a, "--approve-apply")
	}
	return strings.Join(a, " ")
}

// scrubInstallDoc puts each text field through the secret scrub, as
// scrubDoc does for the doctor. The source of a text can be a tool, an
// API error or a flag.
func scrubInstallDoc(d installDoc) installDoc {
	s := scrubpkg.Text
	list := func(in []string) []string {
		if in == nil {
			return nil
		}
		out := make([]string, len(in))
		for i, l := range in {
			out[i] = s(l)
		}
		return out
	}
	d.Name, d.Reason, d.Next = s(d.Name), s(d.Reason), s(d.Next)
	d.NextCommand, d.ApproveCommand = s(d.NextCommand), s(d.ApproveCommand)
	d.Details = list(d.Details)
	d.Checks = scrubDoc(core.Doc{Checks: d.Checks}).Checks
	if d.Plan != nil {
		p := *d.Plan
		p.File, p.Cautions = s(p.File), list(p.Cautions)
		d.Plan = &p
	}
	return d
}

// keepChecks keeps the results that are not PASS for the JSON.
func (i *installer) keepChecks(d core.Doc) {
	for _, r := range d.Checks {
		if r.Status != provider.Pass {
			i.checks = append(i.checks, r)
		}
	}
}

// toolFailed prints the end of the output of a failed tool and keeps it
// for the JSON. The scrub comes before the cut: a cut private key has no
// BEGIN line, and the scrub does not know it.
func (i *installer) toolFailed(s string) {
	s = scrubpkg.Text(s)
	t := tail(s, 30)
	fmt.Fprintln(i.out, t)
	for _, l := range strings.Split(t, "\n") {
		i.details = append(i.details, strings.TrimPrefix(l, "    "))
	}
}

// userStep prints a step that the user must do and keeps it for the JSON.
func (i *installer) userStep(s string) {
	i.say("%s", s)
	i.details = append(i.details, s)
}
