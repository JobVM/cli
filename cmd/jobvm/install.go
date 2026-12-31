// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// "jobvm install": the one-command install path for Google Cloud
// (docs/ai/gcp.md). It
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
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/firstjob"
	"github.com/jobvm/cli/internal/progress"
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
	if t, ok := stdout.(termWriter); ok {
		stdout = t.w // Terraform writes its own colors to the terminal
	}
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

  jobvm install [--project P] [--owner ORG] [--region R] [--dir D] [--yes]
                [--approve-apply] [--state-bucket B]
                [--fit-quotas[=nat|=false]] [--production] [--json]
                [--name NAME] [--env ENV] [--max-vms N]
                [--max-vcpus N] [--egress MODE]

A second install in a project, for example a test install beside
production, needs its own --name, --env and --dir:

  jobvm install --project P --owner ORG --dir ci-test \
                --name ci-test --env test --max-vms 2

When main.tf exists, jobvm install does not change it: a flag with
another value than main.tf stops with exit code 2.

--production writes the recommended production settings in main.tf
(examples/production of the module), not only the required values.

The steps: 1. turn on the APIs, 2. preflight, 3. quota pre-check (it
prints the requests and sends none), 4. write main.tf, 5. init and plan,
6. apply, 7. wait for the controller, 8. the GitHub App steps.

At a terminal, jobvm install asks for a project, a region and an owner that
no flag gives. It writes the largest max_vms that the quotas of the project can
run now, at most 10. --max-vms N sets another value, and
--fit-quotas=false always writes 10.

Each change in the cloud asks one time. --yes answers yes, except for the apply: the
apply always asks, unless --approve-apply is given. Run the same command
again after a stop: it skips the done steps.

Exit codes: 0 done, 1 a stop with a FAIL or a step for you, 2 an error,
3 the stop before the apply (the plan needs your approval).

--json prints one JSON object on stdout at the end of the run: the step,
the status, the exit code, the next command, and the plan summary at the
stop before the apply. The text goes to stderr. It asks no question: a
change needs --yes, and the apply needs --approve-apply.

Flags:
`

func installCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if wantsJSON(args) {
		return installJSON(ctx, args, out)
	}
	code, err := (&installer{out: out}).main(ctx, args)
	if errors.Is(err, flag.ErrHelp) {
		return 0, nil
	}
	return code, err
}

// main reads the flags and runs the steps. -h gives flag.ErrHelp.
func (i *installer) main(ctx context.Context, args []string) (int, error) {
	out := i.out
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(out)
	o := &initOpts{Provider: "gcp", Auth: "app", MaxVMs: defaultMaxVMs, install: true}
	i.o, i.flags = o, fs
	fs.StringVar(&o.Project, "project", firstEnv("JOBVM_PROJECT"), "the Google Cloud project ID")
	fs.StringVar(&o.Region, "region", firstEnv("JOBVM_REGION"), "the region (default us-central1)")
	fs.StringVar(&o.Owner, "owner", "", "the GitHub organization or user that uses the runners")
	fs.StringVar(&o.Dir, "dir", "jobvm-install", "the folder for main.tf and the state")
	fs.StringVar(&o.Name, "name", "jobvm", "the install name (prefix of all resources)")
	fs.StringVar(&o.Env, "env", "", envUsage)
	fs.IntVar(&o.MaxVMs, "max-vms", defaultMaxVMs, strings.TrimPrefix(maxVMsUsage, "gcp: "))
	fs.IntVar(&o.MaxVCPUs, "max-vcpus", 0, strings.TrimPrefix(maxVCPUsUsage, "gcp: "))
	fs.StringVar(&o.Egress, "egress", "", strings.TrimPrefix(egressUsage, "gcp: "))
	fs.BoolVar(&o.Yes, "yes", false, "answer yes to each change, except the apply (for CI and AI agents)")
	approve := fs.Bool("approve-apply", false, "apply the plan without a question (read the plan of an earlier run first)")
	fs.StringVar(&o.StateBucket, "state-bucket", "", "keep the Terraform state in this GCS bucket; jobvm install creates it after a yes when it does not exist")
	fs.StringVar(&o.StateProject, "state-project", "", "the project that owns the --state-bucket bucket, when it is not --project")
	fs.Var(fitQuotasFlag{o}, "fit-quotas", "set max_vms and disk_default_gb to values that fit the quotas of the project; on by default when --max-vms is not given; =false: no, =nat: with Cloud NAT (see jobvm init -h)")
	fs.StringVar(&o.ModuleSource, "module-source", "", "the Terraform module source (default: the JobVM git repository at this version)")
	fs.StringVar(&o.ControllerImage, "controller-image", "", "the controller image (a release CLI: the public image ghcr.io/jobvm/controller, pinned by digest in the module; a dev CLI: REGION-docker.pkg.dev/PROJECT/jobvm/controller:latest)")
	fs.StringVar(&o.IaC, "iac", "", "terraform or tofu (OpenTofu) (default: the first on PATH, terraform first)")
	fs.BoolVar(&o.Production, "production", false, strings.TrimPrefix(productionUsage, "gcp: "))
	fs.BoolVar(&i.noOpen, "no-browser", false, "do not open the GitHub setup page in a browser (the same: JOBVM_NO_BROWSER=1)")
	fs.Bool("json", false, "print one JSON object on stdout at the end, and the text on stderr (for scripts and AI agents)")
	if err := parseFlags(fs, args, out, installUsage); err != nil {
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		set[f.Name] = true
		switch f.Name {
		case "env":
			o.envSet = true
		case "max-vms":
			o.maxVMsSet, o.maxVMsFlag = true, o.MaxVMs
		case "max-vcpus":
			o.maxVCPUsSet = true
		}
	})
	// The largest limit that the project can run now, when the user gave no
	// limit. --fit-quotas=false keeps the default.
	if !set["max-vms"] && !set["fit-quotas"] {
		o.FitQuotas, o.fitDefault = true, true
	}
	asked, err := i.fillMissing(ctx, set)
	if err != nil {
		return 2, err
	}
	// The flags first: a wrong flag is an error also with no tool on PATH.
	iacGiven := o.IaC != ""
	if err := o.complete(); err != nil {
		return 2, err
	}
	if !iacGiven {
		b, err := installIaC()
		if err != nil {
			return 2, err
		}
		o.IaC = b
	}
	if err := checkIaCVersion(ctx, o.IaC); err != nil {
		return 2, err
	}
	o.CreateStateBucket = o.StateBucket != ""
	if o.in == nil {
		o.in = bufio.NewReader(stdin)
	}
	if i.json {
		// No question with --json: an agent can have an open stdin that
		// never gives a line. Each question gets no answer.
		o.in = bufio.NewReader(strings.NewReader(""))
	}
	i.approve, i.run, i.ready = *approve, installRunner, true
	removeOldPrivate(setupFilePrefix, setupFileLife)
	if asked {
		fmt.Fprintln(out, "The same command with no questions about these values: "+i.command(false, false))
	}
	return i.install(ctx)
}

// installIaC is the binary of jobvm install: terraform when it is on
// PATH, else tofu (decision B18 in docs/decisions-2026-11-29.md). The
// order is the order of defaultIaC. --iac selects the tool.
func installIaC() (string, error) {
	if b, ok := iacOnPath(); ok {
		return b, nil
	}
	return "", errors.New("no terraform or tofu on PATH: install Terraform >= 1.9 (https://developer.hashicorp.com/terraform/install) or OpenTofu >= 1.9 (https://opentofu.org/docs/intro/install/), then run the command again")
}

type installer struct {
	o       *initOpts
	out     io.Writer
	approve bool
	noOpen  bool // --no-browser
	run     cmdRunner
	n       int      // the current step
	ap      *applier // set for "jobvm apply" (apply.go); nil: "jobvm install"
	creds   iacCreds // the credential route of the binary (install_creds.go)
	// The fingerprints of the plan of this run and of the last run that
	// showed a plan (the file planSumFile). "": not known.
	planSum, lastSum string

	// For --json (install_json.go).
	json             bool
	flags            *flag.FlagSet
	ready            bool // the flags are correct
	settled          bool // the settings are known: no main.tf, or the flags agree with it
	stepID, stepName string
	end              error        // the end of the steps; nil: all steps are done
	planned          *planSummary // the plan of this run; nil: none
	details          []string
	checks           []core.Report
}

// planSumFile keeps the fingerprint of the last plan that jobvm install
// showed: a SHA-256 of the actions, the addresses and the values
// (planSummary.Sum). With --approve-apply, a plan that differs from it is
// not applied, and with no such file nothing is applied.
const planSumFile = ".jobvm-plan"

// errStop is a stop for an action of the user. The exit code is 1.
type errStop struct{ msg string }

// errApproval is the stop before the apply: the plan needs the approval
// of the user. The exit code is exitApproval, so that an agent can tell
// it from a FAIL (exit code 1).
type errApproval struct{ msg string }

func (e errApproval) Error() string { return e.msg }

// exitApproval is the exit code of jobvm install at the approval stop.
const exitApproval = 3

func (e errStop) Error() string { return e.msg }

// cmdName is the command of this run.
func (i *installer) cmdName() string {
	if i.ap != nil {
		return "jobvm apply"
	}
	return "jobvm install"
}

// total is the number of steps.
func (i *installer) total() int {
	if i.ap != nil {
		return applySteps
	}
	return installSteps
}

// planFile is the path of the saved plan, for a command that runs in the
// install folder.
func (i *installer) planFile() string {
	if i.ap != nil {
		return i.ap.planPath
	}
	return "tfplan"
}

// step starts a step. id is the stable name of the step in the JSON.
func (i *installer) step(id, name string) {
	i.n++
	i.stepID, i.stepName = id, name
	fmt.Fprintf(i.out, "\nStep %d/%d: %s\n", i.n, i.total(), name)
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
	return i.finish(i.steps(ctx))
}

// finish prints the end of the steps and gives the exit code.
func (i *installer) finish(err error) (int, error) {
	i.end = err
	var stop errStop
	var appr errApproval
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &stop):
		fmt.Fprintf(i.out, "\nStopped at step %d/%d: %s\nThen run %s again with the same flags. When a fix names a flag, change that flag. The command skips the done steps.\n", i.n, i.total(), stop.msg, i.cmdName())
		return 1, nil
	case errors.As(err, &appr):
		fmt.Fprintf(i.out, "\nStopped at step %d/%d for approval (exit code %d): %s\n", i.n, i.total(), exitApproval, appr.msg)
		return exitApproval, nil
	}
	if i.n == 0 {
		return 2, err
	}
	return 2, fmt.Errorf("step %d/%d: %w", i.n, i.total(), err)
}

func (i *installer) steps(ctx context.Context) error {
	o := i.o
	mainPath := filepath.Join(o.Dir, "main.tf")
	written := false
	if b, err := os.ReadFile(mainPath); err == nil {
		if err := sameInstall(string(b), o); err != nil {
			return fmt.Errorf("%s: %w", mainPath, err)
		}
		if err := o.takeSettings(string(b)); err != nil {
			return fmt.Errorf("%s: %w", mainPath, err)
		}
		written = true
	}
	i.settled = true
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
	i.step("apis", "turn on the APIs")
	if !written {
		if err := o.checkModuleSource(ctx, i.out); err != nil {
			return err
		}
	}
	api, err := initAPI(ctx, o.Project)
	if err != nil {
		return fmt.Errorf("cannot call the Google APIs: %w", err)
	}
	if err := i.apis(ctx, api); err != nil {
		return err
	}
	if !written {
		if err := o.checkNameFree(ctx, api, i.out); err != nil {
			return err
		}
	}

	// 2. The preflight.
	i.step("preflight", "preflight (read-only)")
	if applied {
		i.say("done: the state has %d resources (the preflight is for a new install)", resources)
	} else if err := i.preflight(ctx); err != nil {
		return err
	}

	// 3. The quotas.
	i.step("quota", "quota pre-check (read-only; it sends no request)")
	if written {
		i.say("done: main.tf exists. For the numbers: %s", strings.Replace(o.quotaCmd(), "quota request", "quota plan", 1))
	} else if err := o.quotaPrecheck(ctx, api, i.out); err != nil {
		return err
	}

	// 4. main.tf.
	i.step("main-tf", "write main.tf")
	if written {
		i.say("done: %s exists; jobvm install keeps it and your changes", mainPath)
	} else if err := i.writeMain(ctx, api); err != nil {
		return err
	}
	if !applied {
		if err := o.egressReady(); err != nil {
			return err
		}
	}

	// 5. init and plan. From here to the end of the wait, a signal does not
	// end the command while Terraform runs.
	sctx, stop := stopSignals(ctx)
	defer stop()
	i.step("plan", o.IaC+" init and plan")
	changes, err := i.plan(sctx, api)
	if sctx.Err() != nil {
		i.removePlan()
		return errSignal
	}
	if err != nil {
		return err
	}

	// 6. The apply.
	i.step("apply", o.IaC+" apply")
	if !changes {
		i.say("done: the plan has no changes")
	} else if err := i.apply(sctx); err != nil {
		if sctx.Err() != nil {
			i.removePlan()
		}
		return err
	}

	// 7. The controller.
	i.step("wait", "wait for the controller (doctor --stage deployed)")
	if err := i.wait(sctx); err != nil {
		return err
	}
	stop() // the next step has questions
	if h := i.orgCacheHint(ctx); h != "" {
		i.userStep(h)
	}

	// 8. The GitHub App.
	i.step("github-app", "the GitHub App (in your browser)")
	return i.gitHubSteps(ctx, api)
}

// sameInstall checks that a main.tf is for this project, owner, region
// and name. It compares a region or a name only when main.tf has a
// literal value.
func sameInstall(mainTF string, o *initOpts) error {
	if !regexp.MustCompile(`(?m)^\s*project_id\s*=\s*"` + regexp.QuoteMeta(o.Project) + `"`).MatchString(mainTF) {
		return errors.New("it is for another install (no project_id = \"" + o.Project + "\"). Use another --dir, or fix main.tf")
	}
	if !regexp.MustCompile(`(?m)^\s*allowed_owners\s*=\s*\[[^\]]*"` + regexp.QuoteMeta(o.Owner) + `"`).MatchString(mainTF) {
		return errors.New("it is for another install (allowed_owners has no \"" + o.Owner + "\"). Use another --dir, or fix main.tf")
	}
	v := mainTFValues(mainTF)
	if v.Region != "" && v.Region != o.Region {
		return fmt.Errorf("main.tf has region = %q, and the command has --region %s. Give --region %s, or use another --dir for a new install", v.Region, o.Region, v.Region)
	}
	if v.Name != "" && v.Name != o.Name {
		return fmt.Errorf("main.tf has name = %q, and the command has --name %s. Give --name %s, or use another --dir for a new install", v.Name, o.Name, v.Name)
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
	i.keepChecks(d)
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
	for k, r := range d.Checks {
		// The tool gets a gcloud token from this command (install_creds.go).
		if r.ID == "pre.gcp.project" && r.Status == provider.Warn && i.creds == credsGcloud {
			d.Checks[k].Status = provider.Pass
			d.Summary["warn"]--
			d.Summary["pass"]++
		}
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
		i.userStep(i.o.imageStep())
		return errStop{"build and push the controller image (the step above)"}
	}
	return errStop{"fix the FAIL lines above"}
}

// writeMain writes main.tf and .gitignore. It asks no question: the files
// change nothing in the cloud, and the user reads the settings before the
// question of the apply. It also checks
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
	i.say("settings: %s", o.settings())
	i.say("%s", telemetryNotice("gcp"))
	if s := licenseNotice(licenseEnforced); s != "" {
		i.say("%s", s)
	}
	if err := o.writeInstall(files); err != nil {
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
func (i *installer) plan(ctx context.Context, api gcpdoctor.API) (bool, error) {
	if err := i.initTool(ctx); err != nil {
		return false, err
	}
	return i.makePlan(ctx, api)
}

// initTool runs init.
func (i *installer) initTool(ctx context.Context) error {
	o := i.o
	progress.Say(ctx, "runs "+o.IaC+" init")
	i.say("running %s init (downloads the module and the providers when they are not there)", o.IaC)
	code, s, err := i.tool(ctx, "init", "-input=false", "-no-color")
	if err != nil {
		return err
	}
	if code != 0 {
		i.toolFailed(s)
		msg := fmt.Sprintf("%s init failed (exit %d). Fix the error above", o.IaC, code)
		if i.creds == credsNone {
			msg += ". If it is a credentials error: " + adcFix
		}
		return errors.New(msg)
	}
	return nil
}

// makePlan makes the plan, checks it and prints its summary. It returns
// true when the plan has changes.
func (i *installer) makePlan(ctx context.Context, api gcpdoctor.API) (bool, error) {
	o := i.o
	progress.Say(ctx, "runs "+o.IaC+" plan")
	i.say("running %s plan", o.IaC)
	code, s, err := i.tool(ctx, "plan", "-input=false", "-no-color", "-detailed-exitcode", "-out="+i.planFile())
	if err != nil {
		return false, err
	}
	switch code {
	case 0:
		return false, nil
	case 2:
		planPath := i.planFile()
		if !filepath.IsAbs(planPath) {
			planPath = filepath.Join(o.Dir, planPath)
		}
		if fi, lerr := os.Lstat(planPath); lerr == nil {
			if !fi.Mode().IsRegular() {
				return false, fmt.Errorf("plan file %s is not a regular file", planPath)
			}
			if err := os.Chmod(planPath, 0o600); err != nil {
				return false, err
			}
		}
	default:
		i.toolFailed(s)
		return false, fmt.Errorf("%s plan failed (exit %d). Fix the error above", o.IaC, code)
	}
	// The plan JSON can hold secret values. It stays in memory; only the
	// addresses and the actions are printed.
	var js bytes.Buffer
	code, err = i.runIaC(ctx, &js, io.Discard, "show", "-json", i.planFile())
	if err != nil {
		return false, err
	}
	p, perr := parsePlan(js.Bytes())
	sumPath := filepath.Join(o.Dir, planSumFile)
	if i.ap != nil {
		i.lastSum = i.ap.approved // no file: a file would approve a plan that nobody read
	} else if b, err := os.ReadFile(sumPath); err == nil {
		i.lastSum = strings.TrimSpace(string(b))
	}
	if code != 0 || perr != nil {
		err = refuse("for the user: run jobvm version and "+o.IaC+" version, and use the newest patch release of each. To go on without "+i.cmdName()+", "+o.byHand(),
			"%s cannot read the plan, so it cannot check that the plan changes no other install. To go on without this check, %s", i.cmdName(), o.byHand())
	} else {
		err = o.checkPlanOwner(ctx, api, p)
		if err == nil && i.ap != nil {
			err = i.checkOutside(p)
		}
	}
	if err != nil {
		// No later command must apply this plan.
		_ = os.Remove(sumPath)
		i.removePlan()
		return false, err
	}
	i.planSum, i.planned = p.Sum(), &p
	if i.ap == nil {
		if err := os.WriteFile(sumPath, []byte(i.planSum+"\n"), 0o600); err != nil {
			return false, err
		}
	}
	i.say("%s", p.String())
	for _, g := range slices.Concat(p.Gone, p.Other, p.Notes) {
		i.say("  CAUTION: %s", g)
	}
	for _, l := range consoleDBCost(p) {
		i.say("  %s", l)
	}
	i.say("the full plan: %s", i.showPlanCmd())
	if i.ap != nil && i.asks() {
		i.say("the full plan, only while the question is open: %s -chdir=%s show %s", o.IaC, core.ShellQuote(o.Dir), core.ShellQuote(i.planFile()))
	}
	return true, nil
}

// showPlanCmd is the command that prints the saved plan. jobvm apply deletes
// its plan at each end, so the command there makes a new plan.
func (i *installer) showPlanCmd() string {
	if i.ap != nil {
		return i.o.IaC + " -chdir=" + core.ShellQuote(i.o.Dir) + " plan"
	}
	return i.o.IaC + " -chdir=" + core.ShellQuote(i.o.Dir) + " show " + core.ShellQuote(i.planFile())
}

// removePlan deletes the saved plan: it can hold secret values.
func (i *installer) removePlan() {
	if i.ap != nil {
		_ = os.RemoveAll(filepath.Dir(i.ap.planPath))
		return
	}
	_ = os.Remove(filepath.Join(i.o.Dir, "tfplan"))
}

// planSummary counts the changes of a plan.
type planSummary struct {
	Add, Change, Destroy, Replace int
	Gone                          []string // the resources that the plan deletes or replaces
	Other                         []string // the resources with an action that is in no count (forget)
	Lines                         []string // "ACTIONS ADDRESS" of each change, sorted
	// Values has one line for each change, in the order of Lines:
	// "ACTIONS ADDRESS JSON". JSON holds before, after, after_unknown and
	// the sensitive masks, with sorted keys. A sensitive value is
	// "sensitive:SHA256" of its JSON. Values stays in memory; only the
	// Sum goes into a file.
	Values []string
	// Changes are the changes with their values, for checkPlanOwner. They
	// stay in memory: they can hold secret values.
	Changes []tfChange
	Notes   []string // the other cautions: a changed env
}

// Sum is the fingerprint of the changes and their values (F-04 of
// the security review of 2026-11-27): a changed value with the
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
			Address      string `json:"address"`
			ActionReason string `json:"action_reason"`
			Change       change `json:"change"`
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
			ch := newTFChange(c.Address, c.ActionReason, c.Change.Actions, c.Change.Before, c.Change.After)
			p.Changes = append(p.Changes, ch)
			if e := ch.envChange(); e != "" {
				p.Notes = append(p.Notes, e)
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
		case "no-op", "read":
		default:
			p.Other = append(p.Other, c.Address+" ("+a+")")
		}
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].full < lines[j].full })
	for _, l := range lines {
		p.Lines = append(p.Lines, l.short)
		p.Values = append(p.Values, l.full)
	}
	return p, nil
}

// apiWait is what the user does when a new API is not ready in an apply.
const apiWait = "Wait 5 minutes, then run the same command again"

// apiNotReady tells if Google refused a call because the API is off, or is on
// only for some minutes: Terraform turns the APIs on in the same apply.
func apiNotReady(s string) bool {
	return strings.Contains(s, "SERVICE_DISABLED") || strings.Contains(s, "has not been used in project")
}

// stopSignals gives a context that ends with Ctrl-C, SIGTERM or SIGHUP. The
// steps with Terraform look at it: the command stops after the tool ended.
func stopSignals(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

// errSignal is the stop after a signal before the apply.
var errSignal = errStop{"a signal stopped the command. Nothing is applied, and the plan is deleted"}

// readAnswer reads the answer to the question of the apply. A signal ends
// the wait for the answer.
func (i *installer) readAnswer(ctx context.Context) (string, error) {
	read := make(chan string, 1)
	go func() {
		line, _ := i.o.in.ReadString('\n')
		read <- line
	}()
	var line string
	select {
	case line = <-read:
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		fmt.Fprintln(i.out)
		return "", errSignal
	}
	return line, nil
}

// apply applies tfplan. It always asks, unless --approve-apply is given.
func (i *installer) apply(ctx context.Context) error {
	o := i.o
	if i.ap != nil {
		if err := i.approveApply(ctx); err != nil {
			return err
		}
	} else if i.approve {
		// --approve-apply applies only the plan that an earlier run showed
		// (F-04 of the security review of 2026-11-27).
		if i.lastSum == "" || i.planSum == "" {
			return errApproval{"--approve-apply applies only a plan that an earlier run showed, and no earlier run showed this plan. Read the summary above (or " + i.showPlanCmd() + "), then give --approve-apply again"}
		}
		if i.lastSum != i.planSum {
			return errApproval{"the plan differs from the plan of the last run. Read the summary above (or " + i.showPlanCmd() + "), then give --approve-apply again"}
		}
		i.say("--approve-apply: no question")
	} else {
		fmt.Fprintf(i.out, "  Apply this plan in %s? Type yes: ", o.Project)
		line, err := i.readAnswer(ctx)
		if err != nil {
			return err
		}
		if strings.TrimSpace(line) != "yes" {
			fmt.Fprintln(i.out)
			return errApproval{"the plan is not applied. Read it (" + i.showPlanCmd() + "), then answer yes, or give --approve-apply"}
		}
	}
	if ctx.Err() != nil {
		return errSignal
	}
	i.say("running %s apply (%s)", o.IaC, map[bool]string{true: "a new controller revision needs 1 to 3 minutes", false: "5 to 10 minutes"}[i.ap != nil])
	code, s, err := i.applyTool(ctx, "apply", "-input=false", "-no-color", i.planFile())
	if err != nil {
		return err
	}
	if code != 0 {
		i.toolFailed(s)
		if apiNotReady(s) {
			return fmt.Errorf("%s apply failed (exit %d): a Google Cloud API that is new in the project is not ready yet. "+apiWait+"; it continues where it stopped", o.IaC, code)
		}
		return fmt.Errorf("%s apply failed (exit %d). Fix the error above, then run %s again: it plans again", o.IaC, code, i.cmdName())
	}
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "Apply complete!") {
			i.say("%s", l)
		}
	}
	if i.ap != nil {
		i.removeOldPlans(0) // no earlier plan is good after an apply
	}
	i.removePlan()
	_ = os.Remove(filepath.Join(o.Dir, planSumFile))
	if ctx.Err() != nil {
		return errStop{"a signal stopped the command after the apply. It did not wait for the controller. Check it: " + o.doctorCmd("deployed")}
	}
	return nil
}

// wait runs the deployed stage until the controller answers and the
// stage has no FAIL. It stops at once on a FAIL that time does not fix
// (lastingFails). A dev CLI also stops on any FAIL when the controller
// answers, and when the bundle is missing: it has no public release to
// copy it from.
func (i *installer) wait(ctx context.Context) error {
	o := i.o
	var d core.Doc
	var err error
	for n := range installPolls {
		if n > 0 {
			progress.Begin(ctx, "waits for the controller", 0)
			initSleep(installPoll)
		}
		if ctx.Err() != nil {
			return errStop{"a signal stopped the wait for the controller. Check it: " + o.doctorCmd("deployed")}
		}
		d, err = i.doctorDoc(ctx, "deployed", "--tf", o.Dir)
		if err != nil {
			i.say("wait %d/%d: no doctor result (%s)", n+1, installPolls, core.Trunc(err.Error(), 120))
			continue
		}
		if !d.OK {
			i.say("not ready yet after %s; this is normal for some minutes. JobVM waits for: %s", time.Duration(n)*installPoll, waitsFor(d))
		}
		if d.OK {
			i.printDoc(d)
			i.say("the controller is ready")
			return nil
		}
		if ids := lastingFails(d); len(ids) > 0 {
			i.printDoc(d)
			return errStop{"waiting does not fix " + strings.Join(ids, ", ") + ". Do the fix of the FAIL lines above"}
		}
		if !releaseCLI() && passed(d, "gcp.run-status") {
			i.printDoc(d)
			if failed(d, "gcp.cache") {
				i.userStep(o.bundleStep())
				return errStop{"upload the cache bundle (the step above; a dev CLI has no public release to copy it from)"}
			}
			return errStop{"fix the FAIL lines above"}
		}
	}
	if err != nil {
		return errStop{fmt.Sprintf("the controller is not ready after %d checks: %v. Run: %s", installPolls, err, o.doctorCmd("deployed", "--tf", core.ShellQuote(o.Dir)))}
	}
	i.printDoc(d)
	return errStop{fmt.Sprintf("the controller is not ready after %d checks; fix the FAIL lines above", installPolls)}
}

// lastingIDs are the deployed checks whose FAIL does not go away with
// time after an apply: another install, a missing or wrong service
// account. gcp.run counts only for "not found" (a wrong --region or
// --name, or no apply); a service that is not ready yet can still start.
var lastingIDs = []string{"gcp.installs", "gcp.sa-controller", "gcp.sa-runner"}

// lastingFails returns the IDs of the FAIL results that the wait does not
// fix. The wait stops at once for them.
func lastingFails(d core.Doc) []string {
	var ids []string
	for _, r := range d.Checks {
		if r.Status != provider.Fail {
			continue
		}
		if slices.Contains(lastingIDs, r.ID) || (r.ID == "gcp.run" && strings.Contains(r.Reason, "not found")) {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// waitsFor names the checks that do not pass yet, for example "Controller
// service (gcp.run), Cache bundle (gcp.cache)".
func waitsFor(d core.Doc) string {
	var out []string
	for _, r := range d.Checks {
		switch {
		case r.Status != provider.Fail:
		case r.Title == "":
			out = append(out, r.ID)
		default:
			out = append(out, r.Title+" ("+r.ID+")")
		}
	}
	return strings.Join(out, ", ")
}

// printSteps prints the GitHub steps from an index on.
func (i *installer) printSteps(from int) {
	for n, s := range i.nextSteps()[from:] {
		fmt.Fprintf(i.out, "  %d. %s\n", n+1, s)
	}
}

// nextSteps are the GitHub steps. They have the command that shows the
// setup URL, never the URL: the URL holds the setup token.
func (i *installer) nextSteps() []string {
	o := i.o
	repo := "--repo " + o.Owner + "/REPO"
	steps := []string{
		"Show the setup URL in your own terminal. It holds the setup token: do not paste it into chat or tickets. " +
			"Open it in a browser within 24 h of the apply: " + i.setupURLCmd(),
		"On the page, click \"Create the GitHub App\", then \"Create GitHub App\" on GitHub. The page selects the owner from allowed_owners (" + o.Owner + "). Then install the App on one private repository (REPO). A public repository needs allowed_public_repos.",
		"Check the App: " + o.doctorCmd("github", repo),
	}
	first := "Add a workflow with runs-on: " + o.runsOn() + " to REPO, and run it"
	if web := i.gitHubWeb(); web != "" {
		first = "Make a test workflow in REPO: put the repository name in this link in place of REPO, open it, and commit the file on GitHub: " +
			firstjob.URL(web, o.Owner, "REPO", o.Env) + " . For your own jobs, use runs-on: " + o.runsOn()
	}
	steps = append(steps, first+". Then: "+o.doctorCmd("first-job", repo))
	if o.Production {
		steps = append(steps, productionStep+" Then run "+o.IaC+" plan and "+o.IaC+" apply in "+core.ShellQuote(o.Dir)+".")
	}
	return steps
}
