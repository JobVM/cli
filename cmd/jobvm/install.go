// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// "jobvm install": the one-command install path for Google Cloud
// (docs/ai/gcp.md, docs/research/setup-review-2026-11.md part 4). It
// reuses the steps of jobvm init (the APIs, the quota pre-check, main.tf)
// and the doctor stages, and it runs Terraform or OpenTofu.
//
// Each change asks one time; --yes answers yes, except for the apply.
// The apply always asks, unless --approve-apply is given (AGENTS.md: ask
// before an apply). A second run reads the state and skips the done
// steps, so a stop is never a dead end.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// cmdRunner runs the Terraform or OpenTofu binary in a folder. It returns
// the exit code. The error is for a binary that does not start. env has
// more "NAME=VALUE" entries for the child process only.
type cmdRunner interface {
	Run(ctx context.Context, dir string, env []string, stdout, stderr io.Writer, name string, args ...string) (int, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, dir string, env []string, stdout, stderr io.Writer, name string, args ...string) (int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Env = append(append(os.Environ(), "TF_IN_AUTOMATION=1"), env...)
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// Tests replace these.
var (
	installRunner cmdRunner = execRunner{}
	installDoctor           = doctor
	// installPolls and installPoll: the wait for the controller, 10 minutes.
	installPolls = 30
	installPoll  = 20 * time.Second
)

const installSteps = 8

const installUsage = `jobvm install: install JobVM in a Google Cloud project with one command

  jobvm install --project P --owner ORG [--region R] [--dir D] [--yes]
                [--approve-apply] [--state-bucket B] [--fit-quotas]
                [--production]

--production writes the recommended production settings in main.tf
(examples/production of the module), not only the required values.

The steps: 1. turn on the APIs, 2. preflight, 3. quota pre-check (it
prints the requests and sends none), 4. write main.tf, 5. init and plan,
6. apply, 7. wait for the controller, 8. the GitHub App steps.

Each change asks one time. --yes answers yes, except for the apply: the
apply always asks, unless --approve-apply is given. Run the same command
again after a stop: it skips the done steps.

Flags:
`

func installCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(out)
	o := &initOpts{Provider: "gcp", Auth: "app", MaxVMs: defaultMaxVMs}
	fs.StringVar(&o.Project, "project", firstEnv("JOBVM_PROJECT"), "the Google Cloud project ID")
	fs.StringVar(&o.Region, "region", firstEnv("JOBVM_REGION"), "the region (default us-central1)")
	fs.StringVar(&o.Owner, "owner", "", "the GitHub organization or user that uses the runners")
	fs.StringVar(&o.Dir, "dir", "jobvm-install", "the folder for main.tf and the state")
	fs.StringVar(&o.Name, "name", "jobvm", "the install name (prefix of all resources)")
	fs.BoolVar(&o.Yes, "yes", false, "answer yes to each change, except the apply (for CI and AI agents)")
	approve := fs.Bool("approve-apply", false, "apply the plan without a question (read the plan of an earlier run first)")
	fs.StringVar(&o.StateBucket, "state-bucket", "", "keep the Terraform state in this GCS bucket; jobvm install creates it after a yes when it does not exist")
	fs.StringVar(&o.StateProject, "state-project", "", "the project that owns the --state-bucket bucket, when it is not --project")
	fs.Var(fitQuotasFlag{o}, "fit-quotas", "set max_vms and disk_default_gb to values that fit the quotas of the project (see jobvm init -h)")
	fs.StringVar(&o.ModuleSource, "module-source", "", "the Terraform module source (default: the JobVM git repository at this version)")
	fs.StringVar(&o.ControllerImage, "controller-image", "", "the controller image (a release CLI: the public image ghcr.io/jobvm/controller, pinned by digest in the module; a dev CLI: REGION-docker.pkg.dev/PROJECT/jobvm/controller:latest)")
	fs.StringVar(&o.IaC, "iac", "", "terraform or tofu (OpenTofu) (default: the first on PATH, terraform first)")
	fs.BoolVar(&o.Production, "production", false, strings.TrimPrefix(productionUsage, "gcp: "))
	fs.Usage = func() { fmt.Fprint(out, installUsage); fs.PrintDefaults() }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if o.IaC == "" {
		b, err := installIaC()
		if err != nil {
			return 2, err
		}
		o.IaC = b
	}
	if err := o.complete(); err != nil {
		return 2, err
	}
	o.CreateStateBucket = o.StateBucket != ""
	o.in = bufio.NewReader(stdin)
	i := &installer{o: o, out: out, approve: *approve, run: installRunner}
	return i.install(ctx)
}

// installIaC is the binary of jobvm install: terraform when it is on
// PATH, else tofu (decision B18 in docs/decisions-2026-11-29.md). The
// order is the order of defaultIaC. --iac selects the tool.
func installIaC() (string, error) {
	if b, ok := iacOnPath(); ok {
		return b, nil
	}
	return "", errors.New("no terraform or tofu on PATH: install Terraform >= 1.9 (https://developer.hashicorp.com/terraform/install) or OpenTofu >= 1.9 (https://opentofu.org/docs/intro/install/), then run jobvm install again")
}

type installer struct {
	o       *initOpts
	out     io.Writer
	approve bool
	run     cmdRunner
	n       int      // the current step
	creds   iacCreds // the credential route of the binary (install_creds.go)
	// The fingerprints of the plan of this run and of the last run that
	// showed a plan (the file planSumFile). "": not known.
	planSum, lastSum string
}

// planSumFile keeps the fingerprint of the last plan that jobvm install
// showed: a SHA-256 of the actions, the addresses and the values
// (planSummary.Sum). With --approve-apply, a plan that differs from it is
// not applied, and with no such file nothing is applied.
const planSumFile = ".jobvm-plan"

// errStop is a stop for an action of the user. The exit code is 1.
type errStop struct{ msg string }

func (e errStop) Error() string { return e.msg }

func (i *installer) step(name string) {
	i.n++
	fmt.Fprintf(i.out, "\nStep %d/%d: %s\n", i.n, installSteps, name)
}

func (i *installer) say(format string, a ...any) { fmt.Fprintf(i.out, "  "+format+"\n", a...) }

// confirm asks a yes/no question. --yes answers yes.
func (i *installer) confirm(q string) bool {
	if i.o.Yes {
		return true
	}
	fmt.Fprintf(i.out, "  %s [y/N]: ", q)
	line, _ := i.o.in.ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes"
}

func (i *installer) install(ctx context.Context) (int, error) {
	o := i.o
	fmt.Fprintf(i.out, "jobvm install (%s): %s in %s/%s for the GitHub owner %s, folder %s, tool %s\n",
		version, o.Name, o.Project, o.Region, o.Owner, o.Dir, o.IaC)
	err := i.steps(ctx)
	var stop errStop
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &stop):
		fmt.Fprintf(i.out, "\nStopped at step %d/%d: %s\nThen run jobvm install again with the same flags. It skips the done steps.\n", i.n, installSteps, stop.msg)
		return 1, nil
	}
	return 2, fmt.Errorf("step %d/%d: %w", i.n, installSteps, err)
}

func (i *installer) steps(ctx context.Context) error {
	o := i.o
	mainPath := filepath.Join(o.Dir, "main.tf")
	written := false
	if b, err := os.ReadFile(mainPath); err == nil {
		if err := sameInstall(string(b), o.Project, o.Owner); err != nil {
			return fmt.Errorf("%s: %w. Use another --dir, or fix main.tf", mainPath, err)
		}
		written = true
	}
	i.creds = i.resolveCreds(ctx)
	resources := 0
	if written && isDir(filepath.Join(o.Dir, ".terraform")) {
		resources = i.stateCount(ctx)
	}
	applied := resources > 0
	if written {
		fmt.Fprintf(i.out, "Resume: %s exists", mainPath)
		if applied {
			fmt.Fprintf(i.out, ", and the state has %d resources", resources)
		}
		fmt.Fprintln(i.out, ".")
	}

	// 1. The APIs.
	i.step("turn on the APIs")
	if !written {
		if err := o.checkModuleSource(ctx, i.out); err != nil {
			return err
		}
	}
	api, err := initAPI(ctx, o.Project)
	if err != nil {
		return fmt.Errorf("cannot call the Google APIs: %v. Fix: gcloud auth application-default login", err)
	}
	if err := i.apis(ctx, api); err != nil {
		return err
	}

	// 2. The preflight.
	i.step("preflight (read-only)")
	if applied {
		i.say("done: the state has %d resources (the preflight is for a new install)", resources)
	} else if err := i.preflight(ctx); err != nil {
		return err
	}

	// 3. The quotas.
	i.step("quota pre-check (read-only; it sends no request)")
	if written {
		i.say("done: main.tf exists. For the numbers: %s", strings.Replace(o.quotaCmd(), "quota request", "quota plan", 1))
	} else if err := o.quotaPrecheck(ctx, api, i.out); err != nil {
		return err
	}

	// 4. main.tf.
	i.step("write main.tf")
	if written {
		i.say("done: %s exists; jobvm install keeps it and your changes", mainPath)
	} else if err := i.writeMain(ctx, api); err != nil {
		return err
	}

	// 5. init and plan.
	i.step(o.IaC + " init and plan")
	changes, err := i.plan(ctx)
	if err != nil {
		return err
	}

	// 6. The apply.
	i.step(o.IaC + " apply")
	if !changes {
		i.say("done: the plan has no changes")
	} else if err := i.apply(ctx); err != nil {
		return err
	}

	// 7. The controller.
	i.step("wait for the controller (doctor --stage deployed)")
	if err := i.wait(ctx); err != nil {
		return err
	}

	// 8. The GitHub App.
	i.step("the GitHub App (in your browser)")
	i.next()
	return nil
}

// sameInstall checks that a main.tf is for this project and owner.
func sameInstall(mainTF, project, owner string) error {
	if !regexp.MustCompile(`(?m)^\s*project_id\s*=\s*"` + regexp.QuoteMeta(project) + `"`).MatchString(mainTF) {
		return errors.New("it is for another install (no project_id = \"" + project + "\")")
	}
	if !regexp.MustCompile(`(?m)^\s*allowed_owners\s*=\s*\[[^\]]*"` + regexp.QuoteMeta(owner) + `"`).MatchString(mainTF) {
		return errors.New("it is for another install (allowed_owners has no \"" + owner + "\")")
	}
	return nil
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// stateCount is the number of resources in the state. An error is 0.
func (i *installer) stateCount(ctx context.Context) int {
	var stdout bytes.Buffer
	code, err := i.runIaC(ctx, &stdout, io.Discard, "state", "list")
	if err != nil || code != 0 {
		return 0
	}
	n := 0
	for _, l := range strings.Split(stdout.String(), "\n") {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	return n
}

// apis turns on the APIs of the install after a yes.
func (i *installer) apis(ctx context.Context, api gcpdoctor.API) error {
	o := i.o
	e := &gcpdoctor.APIEnabler{API: api, Project: o.Project, Sleep: initSleep}
	all := gcpdoctor.EnableCommand(o.Project, gcpdoctor.InitAPIs)
	off, err := e.OffWait(ctx, gcpdoctor.InitAPIs, func(d time.Duration) { i.say("%s", newProjectWait(d)) })
	if err != nil {
		if gcpdoctor.IsProjectNotReady(err) {
			return errStop{newProjectStop(o.Project, err, "jobvm install", all)}
		}
		return errStop{fmt.Sprintf("cannot list the APIs of %s (%s). Turn them on: %s", o.Project, core.Trunc(err.Error(), 120), all)}
	}
	if len(off) == 0 {
		i.say("done: all %d APIs of the install are on", len(gcpdoctor.InitAPIs))
		return nil
	}
	cmd := gcpdoctor.EnableCommand(o.Project, off)
	i.say("%s off: %s", apiCount(len(off)), strings.Join(off, " "))
	if !i.confirm(fmt.Sprintf("Turn on %s in %s? This is free and takes up to 3 minutes.", apiCount(len(off)), o.Project)) {
		return errStop{"the APIs are off. Turn them on: " + cmd}
	}
	done, err := e.Enable(ctx, off)
	if err != nil {
		return errStop{fmt.Sprintf("the APIs are not on (%s). Turn them on: %s", core.Trunc(err.Error(), 160), cmd)}
	}
	i.say("turned on %s", apiCount(len(done)))
	return nil
}

// newProjectWait is the line for one wait of APIEnabler.OffWait.
func newProjectWait(d time.Duration) string {
	return fmt.Sprintf("the project can be new; Google Cloud can need some minutes before it accepts calls; trying again in %s (HTTP 403)", d)
}

// newProjectStop is the stop message when the HTTP 403 of
// gcpdoctor.IsProjectNotReady stays after all tries of OffWait.
func newProjectStop(project string, err error, cmd, enable string) string {
	return fmt.Sprintf("cannot use project %s yet (%s). The project can be new: wait some minutes, then run %s again. "+
		"If the error stays, check the roles: ask for roles/serviceusage.serviceUsageConsumer on %s, or turn the APIs on: %s",
		project, core.Trunc(err.Error(), 120), cmd, project, enable)
}

// doctorDoc runs one doctor stage with --json and decodes the result.
func (i *installer) doctorDoc(ctx context.Context, stage string, extra ...string) (core.Doc, error) {
	var b bytes.Buffer
	args := append(i.o.doctorArgs(stage), extra...)
	args = append(args, "--json", "--dir", i.o.Dir)
	_, err := installDoctor(ctx, args, &b)
	if err != nil {
		return core.Doc{}, err
	}
	var d core.Doc
	if err := json.Unmarshal(b.Bytes(), &d); err != nil {
		return core.Doc{}, fmt.Errorf("doctor --stage %s: cannot read the JSON: %v", stage, err)
	}
	return d, nil
}

// printDoc prints the counts and the checks that did not pass.
func (i *installer) printDoc(d core.Doc) {
	i.say("%d pass, %d warn, %d fail, %d skip", d.Summary["pass"], d.Summary["warn"], d.Summary["fail"], d.Summary["skip"])
	for _, r := range d.Checks {
		if r.Status == provider.Pass || r.Status == provider.Skip {
			continue
		}
		line := fmt.Sprintf("%s %s: %s", r.Status, r.ID, r.Reason)
		if r.Fix != "" {
			line += ". Fix: " + r.Fix
		}
		i.say("%s", line)
	}
}

func failed(d core.Doc, id string) bool {
	for _, r := range d.Checks {
		if r.ID == id {
			return r.Status != provider.Pass
		}
	}
	return false
}

func passed(d core.Doc, id string) bool {
	for _, r := range d.Checks {
		if r.ID == id {
			return r.Status == provider.Pass
		}
	}
	return false
}

func (i *installer) preflight(ctx context.Context) error {
	d, err := i.doctorDoc(ctx, "preflight")
	if err != nil {
		return err
	}
	i.printDoc(d)
	if d.OK {
		return nil
	}
	// A dev CLI has no public image: the image must be in the project
	// before the apply.
	if i.o.ControllerImage != "" && failed(d, "pre.gcp.controller-image") {
		for _, r := range d.Checks {
			if r.ID == "pre.gcp.controller-image" {
				i.o.image = imageStateOf(r.Status, r.Fix)
			}
		}
		i.say("%s", i.o.imageStep())
		return errStop{"build and push the controller image (the step above)"}
	}
	return errStop{"fix the FAIL lines above"}
}

// writeMain writes main.tf and .gitignore after a yes. It also checks
// the state bucket (and creates it after a yes).
func (i *installer) writeMain(ctx context.Context, api gcpdoctor.API) error {
	o := i.o
	if o.StateBucket != "" {
		if err := o.stateBucket(ctx, api, i.out); err != nil {
			return err
		}
		if !o.stateOK {
			return errStop{"the state bucket gs://" + o.StateBucket + " is not there. Create it: " + o.stateBucketCreateCmd()}
		}
	}
	files, err := o.render()
	if err != nil {
		return err
	}
	var names []string
	for _, f := range files {
		names = append(names, filepath.Join(o.Dir, f.Name))
	}
	i.say("%s", telemetryNotice("gcp"))
	if s := licenseNotice(licenseEnforced); s != "" {
		i.say("%s", s)
	}
	if !i.confirm("Write " + strings.Join(names, " and ") + "?") {
		return errStop{"main.tf is not written"}
	}
	if err := writeFiles(o.Dir, files, false); err != nil {
		return err
	}
	i.say("wrote %s", strings.Join(names, ", "))
	return nil
}

// tail returns the last n lines of a tool output.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return "    " + strings.Join(lines, "\n    ")
}

// tool runs the binary and keeps its output. A failure prints the end of
// the output.
func (i *installer) tool(ctx context.Context, args ...string) (int, string, error) {
	var b bytes.Buffer
	code, err := i.runIaC(ctx, &b, &b, args...)
	if err != nil {
		return code, b.String(), fmt.Errorf("%s %s: %w", i.o.IaC, args[0], err)
	}
	return code, b.String(), nil
}

// plan runs init and plan. It returns true when the plan has changes.
//
// init runs on each run of jobvm install. A .terraform folder is not a
// sign of a complete init: a failed init can leave one. A changed module
// source in main.tf also needs a new init. "init -input=false" is
// idempotent: it keeps the installed modules and the providers of the
// lock file, so a second init is fast.
func (i *installer) plan(ctx context.Context) (bool, error) {
	o := i.o
	i.say("running %s init (downloads the module and the providers when they are not there)", o.IaC)
	code, s, err := i.tool(ctx, "init", "-input=false", "-no-color")
	if err != nil {
		return false, err
	}
	if code != 0 {
		fmt.Fprintln(i.out, tail(s, 30))
		msg := fmt.Sprintf("%s init failed (exit %d). Fix the error above", o.IaC, code)
		if i.creds == credsNone {
			msg += ". If it is a credentials error: " + adcFix
		}
		return false, errors.New(msg)
	}
	i.say("running %s plan", o.IaC)
	code, s, err = i.tool(ctx, "plan", "-input=false", "-no-color", "-detailed-exitcode", "-out=tfplan")
	if err != nil {
		return false, err
	}
	switch code {
	case 0:
		return false, nil
	case 2:
	default:
		fmt.Fprintln(i.out, tail(s, 30))
		return false, fmt.Errorf("%s plan failed (exit %d). Fix the error above", o.IaC, code)
	}
	// The plan JSON can hold secret values. It stays in memory; only the
	// addresses and the actions are printed.
	var js bytes.Buffer
	code, err = i.runIaC(ctx, &js, io.Discard, "show", "-json", "tfplan")
	if err != nil {
		return false, err
	}
	p, perr := parsePlan(js.Bytes())
	sumPath := filepath.Join(o.Dir, planSumFile)
	if b, err := os.ReadFile(sumPath); err == nil {
		i.lastSum = strings.TrimSpace(string(b))
	}
	if code != 0 || perr != nil {
		i.say("plan: changes (cannot read the summary)")
		_ = os.Remove(sumPath)
	} else {
		i.planSum = p.Sum()
		if err := os.WriteFile(sumPath, []byte(i.planSum+"\n"), 0o600); err != nil {
			return false, err
		}
		i.say("%s", p.String())
		for _, g := range p.Gone {
			i.say("  CAUTION: %s", g)
		}
	}
	i.say("the full plan: %s -chdir=%s show tfplan", o.IaC, core.ShellQuote(o.Dir))
	return true, nil
}

// planSummary counts the changes of a plan.
type planSummary struct {
	Add, Change, Destroy, Replace int
	Gone                          []string // the resources that the plan deletes or replaces
	Lines                         []string // "ACTIONS ADDRESS" of each change, sorted
	// Values has one line for each change, in the order of Lines:
	// "ACTIONS ADDRESS JSON". JSON holds before, after, after_unknown and
	// the sensitive masks, with sorted keys. A sensitive value is
	// "sensitive:SHA256" of its JSON. Values stays in memory; only the
	// Sum goes into a file.
	Values []string
}

// Sum is the fingerprint of the changes and their values (F-04 of
// docs/research/security-review-2026-11-27.md): a changed value with the
// same addresses and actions gives another Sum.
func (p planSummary) Sum() string {
	h := sha256.New()
	for _, l := range p.Values {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (p planSummary) String() string {
	s := fmt.Sprintf("Plan: %d to add, %d to change, %d to destroy", p.Add, p.Change, p.Destroy)
	if p.Replace > 0 {
		s += fmt.Sprintf(", %d to replace", p.Replace)
	}
	return s + "."
}

// maskSensitive replaces each value that the mask marks true with
// "sensitive:" and the SHA-256 of its JSON. The mask has the shape of the
// value (the before_sensitive and after_sensitive of a plan).
func maskSensitive(v, mask any) any {
	switch m := mask.(type) {
	case bool:
		if !m {
			return v
		}
		b, _ := json.Marshal(v)
		h := sha256.Sum256(b)
		return "sensitive:" + hex.EncodeToString(h[:])
	case map[string]any:
		obj, ok := v.(map[string]any)
		if !ok {
			return v
		}
		out := make(map[string]any, len(obj))
		for k, x := range obj {
			out[k] = maskSensitive(x, m[k])
		}
		return out
	case []any:
		arr, ok := v.([]any)
		if !ok {
			return v
		}
		out := make([]any, len(arr))
		for i, x := range arr {
			if i < len(m) {
				out[i] = maskSensitive(x, m[i])
			} else {
				out[i] = x
			}
		}
		return out
	}
	return v
}

// parsePlan reads the output of "show -json tfplan".
func parsePlan(b []byte) (planSummary, error) {
	type change struct {
		Actions         []string `json:"actions"`
		Before          any      `json:"before"`
		After           any      `json:"after"`
		AfterUnknown    any      `json:"after_unknown"`
		BeforeSensitive any      `json:"before_sensitive"`
		AfterSensitive  any      `json:"after_sensitive"`
	}
	var doc struct {
		Changes []struct {
			Address string `json:"address"`
			Change  change `json:"change"`
		} `json:"resource_changes"`
	}
	var p planSummary
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // numbers keep their text: the JSON below is stable
	if err := dec.Decode(&doc); err != nil {
		return p, err
	}
	type line struct{ short, full string }
	var lines []line
	for _, c := range doc.Changes {
		a := strings.Join(c.Change.Actions, ",")
		if a != "no-op" && a != "read" {
			vals, err := json.Marshal(map[string]any{
				"before":           maskSensitive(c.Change.Before, c.Change.BeforeSensitive),
				"after":            maskSensitive(c.Change.After, c.Change.AfterSensitive),
				"after_unknown":    c.Change.AfterUnknown,
				"before_sensitive": c.Change.BeforeSensitive,
				"after_sensitive":  c.Change.AfterSensitive,
			})
			if err != nil {
				return p, err
			}
			lines = append(lines, line{a + " " + c.Address, a + " " + c.Address + " " + string(vals)})
		}
		switch a {
		case "create":
			p.Add++
		case "update":
			p.Change++
		case "delete":
			p.Destroy++
			p.Gone = append(p.Gone, c.Address+" (destroy)")
		case "delete,create", "create,delete":
			p.Replace++
			p.Gone = append(p.Gone, c.Address+" (replace)")
		}
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].full < lines[j].full })
	for _, l := range lines {
		p.Lines = append(p.Lines, l.short)
		p.Values = append(p.Values, l.full)
	}
	return p, nil
}

// apply applies tfplan. It always asks, unless --approve-apply is given.
func (i *installer) apply(ctx context.Context) error {
	o := i.o
	if i.approve {
		// --approve-apply applies only the plan that an earlier run showed
		// (F-04 of docs/research/security-review-2026-11-27.md).
		if i.lastSum == "" || i.planSum == "" {
			return errStop{"--approve-apply applies only a plan that an earlier run showed, and no earlier run showed this plan. Read the summary above (or " + o.IaC + " -chdir=" + core.ShellQuote(o.Dir) + " show tfplan), then give --approve-apply again"}
		}
		if i.lastSum != i.planSum {
			return errStop{"the plan differs from the plan of the last run. Read the summary above (or " + o.IaC + " -chdir=" + core.ShellQuote(o.Dir) + " show tfplan), then give --approve-apply again"}
		}
		i.say("--approve-apply: no question")
	} else {
		fmt.Fprintf(i.out, "  Apply this plan in %s? Type yes: ", o.Project)
		line, _ := o.in.ReadString('\n')
		if strings.TrimSpace(line) != "yes" {
			fmt.Fprintln(i.out)
			return errStop{"the plan is not applied. Read it (" + o.IaC + " -chdir=" + core.ShellQuote(o.Dir) + " show tfplan), then answer yes, or give --approve-apply"}
		}
	}
	i.say("running %s apply (5 to 10 minutes)", o.IaC)
	code, s, err := i.tool(ctx, "apply", "-input=false", "-no-color", "tfplan")
	if err != nil {
		return err
	}
	if code != 0 {
		fmt.Fprintln(i.out, tail(s, 30))
		return fmt.Errorf("%s apply failed (exit %d). Fix the error above, then run jobvm install again: it plans again", o.IaC, code)
	}
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "Apply complete!") {
			i.say("%s", l)
		}
	}
	_ = os.Remove(filepath.Join(o.Dir, planSumFile))
	return nil
}

// wait runs the deployed stage until the controller answers and the
// stage has no FAIL. A dev CLI stops when the bundle is missing: it has
// no public release to copy it from.
func (i *installer) wait(ctx context.Context) error {
	o := i.o
	var d core.Doc
	var err error
	for n := range installPolls {
		if n > 0 {
			initSleep(installPoll)
		}
		d, err = i.doctorDoc(ctx, "deployed", "--tf", o.Dir)
		if err != nil {
			continue
		}
		if d.OK {
			i.printDoc(d)
			i.say("the controller is ready")
			return nil
		}
		if !releaseCLI() && passed(d, "gcp.run-status") {
			i.printDoc(d)
			if failed(d, "gcp.cache") {
				i.say("%s", o.bundleStep())
				return errStop{"upload the cache bundle (the step above; a dev CLI has no public release to copy it from)"}
			}
			return errStop{"fix the FAIL lines above"}
		}
	}
	if err != nil {
		return errStop{fmt.Sprintf("the controller is not ready after %d checks: %v. Run: %s", installPolls, err, o.doctorCmd("deployed", "--tf", o.Dir))}
	}
	i.printDoc(d)
	return errStop{fmt.Sprintf("the controller is not ready after %d checks; fix the FAIL lines above", installPolls)}
}

// next prints the GitHub steps. It prints the command that shows the
// setup URL, never the URL: the URL holds the setup token.
func (i *installer) next() {
	o := i.o
	repo := "--repo " + o.Owner + "/REPO"
	steps := []string{
		"Show the setup URL in your own terminal. It holds the setup token: do not paste it into chat or tickets. " +
			"Open it in a browser within 24 h of the apply: " + o.IaC + " -chdir=" + core.ShellQuote(o.Dir) + " output -raw setup_url",
		"On the page, click \"Create the GitHub App\", then \"Create GitHub App\" on GitHub. The page selects the owner from allowed_owners (" + o.Owner + "). Then install the App on one private repository (REPO). A public repository needs allowed_public_repos.",
		"Check the App: " + o.doctorCmd("github", repo),
		"Add a job with runs-on: " + o.runsOn() + " to a workflow of REPO and run it. Then: " + o.doctorCmd("first-job", repo),
	}
	if o.Production {
		steps = append(steps, productionStep+" Then run "+o.IaC+" plan and "+o.IaC+" apply in "+core.ShellQuote(o.Dir)+".")
	}
	for n, s := range steps {
		fmt.Fprintf(i.out, "  %d. %s\n", n+1, s)
	}
}
