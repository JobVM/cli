// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The Google Cloud steps of "jobvm init" before it writes the files: the
// module source check, the APIs, the install check and the quota
// pre-check. See docs/ai/gcp.md and docs/quotas.md.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/quotaname"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
	"github.com/jobvm/cli/providers/gcp/machine"
)

// lsRemoteArgs are the git arguments that check a module source. "--"
// ends the options, so a URL that starts with "-" is not an option (F-13
// of the security review of 2026-11-27).
func lsRemoteArgs(url, ref string) []string {
	args := []string{"ls-remote", "--exit-code", "--", url}
	if ref != "" {
		args = append(args, ref)
	}
	return args
}

// Tests replace these.
var (
	initSleep   = time.Sleep
	gitLsRemote = func(ctx context.Context, url, ref string) error {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", lsRemoteArgs(url, ref)...)
		// No password prompt: a private repository fails at once.
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
		b, err := cmd.CombinedOutput()
		if err == nil {
			return nil
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 2 {
			return fmt.Errorf("the repository has no ref %q (no tag or branch)", ref)
		}
		if errors.Is(err, exec.ErrNotFound) {
			return errNoGit
		}
		msg := strings.TrimSpace(string(b))
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(core.Trunc(strings.ReplaceAll(msg, "\n", "; "), 200))
	}
)

// errNoGit is the error of gitLsRemote when the computer has no git.
var errNoGit = errors.New("git is not on PATH")

// gcpChecks runs the Google Cloud steps before jobvm init writes a file.
// With --no-doctor, jobvm init calls no Google API.
func (o *initOpts) gcpChecks(ctx context.Context, out io.Writer) error {
	if !machine.PriceRegion(o.Region) {
		// Not an error: Google adds regions between two price updates.
		fmt.Fprintf(out, "WARNING: --region %q is not in the region list of this CLI. Check the spelling, or see the regions: gcloud compute regions list --project %s\n", o.Region, o.Project)
	}
	if o.NoDoctor {
		o.apisCmd = gcpdoctor.EnableCommand(o.Project, gcpdoctor.InitAPIs)
		return nil
	}
	if err := o.checkModuleSource(ctx, out); err != nil {
		return err
	}
	api, err := initAPI(ctx, o.Project)
	if err != nil {
		o.apisCmd = gcpdoctor.EnableCommand(o.Project, gcpdoctor.InitAPIs)
		fmt.Fprintf(out, "install check: not done (%v); jobvm doctor --stage preflight runs it again\n", err)
		if o.FitQuotas {
			return fmt.Errorf("--fit-quotas: cannot read the quotas: %w", err)
		}
		return nil
	}
	o.enableAPIs(ctx, api, out)
	if err := o.checkNameFree(ctx, api, out); err != nil {
		return err
	}
	if err := o.checkInstalls(ctx, api, out); err != nil {
		return err
	}
	o.checkImage(ctx, api, out)
	if err := o.stateBucket(ctx, api, out); err != nil {
		return err
	}
	return o.quotaPrecheck(ctx, api, out)
}

// enableAPIs turns on the APIs of the install (gcpdoctor.InitAPIs). A
// failure is not fatal: jobvm init prints the command and goes on.
func (o *initOpts) enableAPIs(ctx context.Context, api gcpdoctor.API, out io.Writer) {
	e := &gcpdoctor.APIEnabler{API: api, Project: o.Project, Sleep: initSleep}
	off, err := e.OffWait(ctx, gcpdoctor.InitAPIs, func(d time.Duration) { fmt.Fprintf(out, "APIs: %s\n", newProjectWait(d)) })
	if err != nil {
		o.apisCmd = gcpdoctor.EnableCommand(o.Project, gcpdoctor.InitAPIs)
		if gcpdoctor.IsProjectNotReady(err) {
			fmt.Fprintf(out, "APIs: not turned on: %s\n", newProjectStop(o.Project, err, "jobvm init", o.apisCmd))
			return
		}
		fmt.Fprintf(out, "APIs: not turned on (cannot list the services: %s). Fix: %s\n", core.Trunc(err.Error(), 120), o.apisCmd)
		return
	}
	if len(off) == 0 {
		fmt.Fprintf(out, "APIs: all %d APIs of the install are on\n", len(gcpdoctor.InitAPIs))
		return
	}
	cmd := gcpdoctor.EnableCommand(o.Project, off)
	if o.NoEnableAPIs {
		o.apisCmd = cmd
		fmt.Fprintf(out, "APIs: %s off; --no-enable-apis: jobvm init does not turn them on. Fix: %s\n", apiCount(len(off)), cmd)
		return
	}
	fmt.Fprintf(out, "APIs: turning on %s in %s. This is free and takes up to 3 minutes. (--no-enable-apis skips this step.)\n", apiCount(len(off)), o.Project)
	done, err := e.Enable(ctx, off)
	if err != nil {
		o.apisCmd = cmd
		fmt.Fprintf(out, "APIs: not turned on (%s). Fix: %s\n", core.Trunc(err.Error(), 160), cmd)
		return
	}
	fmt.Fprintf(out, "APIs: turned on %s: %s\n", apiCount(len(done)), strings.Join(done, " "))
}

func apiCount(n int) string {
	if n == 1 {
		return "1 API"
	}
	return strconv.Itoa(n) + " APIs"
}

// defaultMaxVMs is the max_vms that jobvm init and jobvm install write
// when no --max-vms is given (decision B4 in docs/decisions-2026-11-29.md).
// It is also the planned peak of the quota plan with no cap (--max-vms 0).
const defaultMaxVMs = 10

// peak is the planned peak of the quota plan.
func (o *initOpts) peak() int {
	if o.MaxVMs > 0 {
		return o.MaxVMs
	}
	return defaultMaxVMs
}

// planArgs are the plan settings for "jobvm doctor" and "jobvm quota".
func (o *initOpts) planArgs() []string {
	var a []string
	// The doctor plans a peak of 10 (defaultMaxVMs) with no --max-vms.
	if o.MaxVMs > 0 && o.MaxVMs != defaultMaxVMs {
		a = append(a, "--max-vms", strconv.Itoa(o.MaxVMs))
	}
	if o.Egress != "" {
		a = append(a, "--egress", o.Egress)
	}
	if o.DiskGB > 0 {
		a = append(a, "--vm-disk-gb", strconv.Itoa(o.DiskGB))
	}
	return a
}

// quotaCmd is a "jobvm quota request" command with the plan settings.
func (o *initOpts) quotaCmd(extra ...string) string {
	return o.quotaCmdFor(o.peak(), o.DiskGB, extra...)
}

// quotaCmdFor is a "jobvm quota request" command for a peak and a disk
// size (0: the default disk).
func (o *initOpts) quotaCmdFor(peak, disk int, extra ...string) string {
	a := []string{"jobvm quota request --project", o.Project, "--region", o.Region}
	if o.Name != "jobvm" {
		a = append(a, "--name", o.Name)
	}
	a = append(a, "--max-vms", strconv.Itoa(peak))
	if o.Egress != "" {
		a = append(a, "--egress", o.Egress)
	}
	if disk > 0 {
		a = append(a, "--vm-disk-gb", strconv.Itoa(disk))
	}
	return strings.Join(append(a, extra...), " ")
}

// quotaReport reads the quotas for the plan settings. Right after the
// APIs are turned on, the first reads can fail: it tries again.
func (o *initOpts) quotaReport(ctx context.Context, api gcpdoctor.API) (*gcpdoctor.QuotaReport, error) {
	egress := o.Egress
	if egress == "" {
		egress = gcpdoctor.DefaultEgress
	}
	f := &gcpdoctor.Facts{Name: o.Name, Project: o.Project, Region: o.Region,
		Env:    map[string]string{"JOBVM_EGRESS": egress},
		Params: map[string]string{"max-vms": strconv.Itoa(o.peak()), "vm-cpus": "2", "vm-disk-gb": strconv.Itoa(o.DiskGB)}}
	var err error
	for try := range 4 {
		if try > 0 {
			initSleep(10 * time.Second)
		}
		var rep *gcpdoctor.QuotaReport
		if rep, err = gcpdoctor.QuotaReportOf(ctx, api, f, time.Now, false); err == nil {
			return rep, nil
		}
	}
	return nil, err
}

// quotaPrecheck reads the quotas before the apply and prints what fits,
// what blocks, and the requests. With --fit-quotas, it sets the
// settings that fit.
func (o *initOpts) quotaPrecheck(ctx context.Context, api gcpdoctor.API, out io.Writer) error {
	rep, err := o.quotaReport(ctx, api)
	if err != nil {
		fmt.Fprintf(out, "Quota pre-check: not done (%s). Run it later: %s\n", core.Trunc(err.Error(), 120),
			strings.Replace(o.quotaCmd(), "quota request", "quota plan", 1))
		if o.FitQuotas && !o.fitDefault {
			return fmt.Errorf("--fit-quotas: cannot read the quotas: %w", err)
		}
		return nil
	}
	o.printQuota(rep, out)
	keep := o.egressSet || !o.FitNAT
	n, _, ok := rep.DefaultJobsFit()
	if !ok || n >= o.peak() {
		if o.FitQuotas && !o.fitDefault && ok && (o.MaxVMs == 0 || !o.maxVMsSet) {
			o.MaxVMs, o.fitted = o.peak(), true
			fmt.Fprintf(out, "--fit-quotas: max_vms = %d\n", o.MaxVMs)
		}
		return nil
	}
	if p := rep.Fit(keep); o.fitDefault && p.MaxVMs == 0 {
		// Not a stop: the user can ask for quota during the install.
		o.quotaShort = true
		fmt.Fprintf(out, "  CAUTION: no default job can start with these quotas. The install goes on with max_vms = %d. Ask for quota: %s\n", o.MaxVMs, o.quotaCmd("--dry-run"))
		return nil
	}
	if !o.FitQuotas {
		o.quotaShort = true
		p := rep.Fit(keep)
		again := "run jobvm init again with --fit-quotas --force"
		if o.install {
			// jobvm install keeps an existing main.tf and skips this check.
			again = "run jobvm install again with --fit-quotas. When " + core.ShellQuote(filepath.Join(o.Dir, "main.tf")) + " exists, delete it first: jobvm install keeps an existing main.tf"
		}
		fmt.Fprintf(out, "  Or start small now and ask for quota later: %s. It sets:\n", again)
		for _, c := range p.Changes {
			fmt.Fprintln(out, "    "+c)
		}
		if p.AddrLimit {
			fmt.Fprintln(out, "  --fit-quotas=nat uses Cloud NAT in place of the external IPs: more parallel jobs, but in some regions (us-central1) up to about 30 s more for the first connection of a new VM, and a NAT cost.")
		}
		fmt.Fprintln(out, docsurl.Links("  The trade-offs: docs/quotas.md, \"First run in a new project\"."))
		return nil
	}
	peak := o.peak()
	p := rep.Fit(keep)
	if o.fitDefault {
		fmt.Fprintf(out, "Settings that fit the quotas of the project now (to keep max_vms = %d: --fit-quotas=false):\n", peak)
	} else {
		fmt.Fprintln(out, "--fit-quotas: settings that fit the quotas of the project:")
	}
	for _, c := range p.Changes {
		fmt.Fprintln(out, "  "+c)
	}
	if p.AddrLimit {
		// The IP quota request: the planned peak with the fitted disk.
		disk := o.DiskGB
		if p.DiskGB > 0 {
			disk = p.DiskGB
		}
		cmd := o.quotaCmdFor(peak, disk)
		fmt.Fprintf(out, "  The runner VMs keep their external IPs (egress external_ip). Ask for more IP addresses for %d parallel jobs (Google checks the request, nothing changes): %s --dry-run\n", peak, cmd)
		fmt.Fprintf(out, "  Send it (asks first): %s --send --email YOU@example.com\n", cmd)
		fmt.Fprintln(out, "  Or use --fit-quotas=nat: Cloud NAT, no external IP per VM; in some regions (us-central1) up to about 30 s more for the first connection of a new VM.")
	}
	o.MaxVMs, o.fitted = p.MaxVMs, true
	if p.DiskGB > 0 {
		o.DiskGB = p.DiskGB
	}
	if p.Egress != "" {
		o.Egress = p.Egress
	}
	if o.MaxVMs == 0 {
		return errors.New("--fit-quotas: the quotas of the project hold no default job; ask for quota first: " + o.quotaCmd("--dry-run"))
	}
	after, err := o.quotaReport(ctx, api)
	if err != nil {
		return nil
	}
	o.printQuota(after, out)
	return nil
}

// printQuota prints the quota pre-check: what fits, the lines that do
// not pass, the GPU limit and the requests.
func (o *initOpts) printQuota(rep *gcpdoctor.QuotaReport, out io.Writer) {
	cfg := rep.Need.Config
	disk := cfg.DiskGB
	if disk == 0 {
		disk = gcpdoctor.DefaultDiskGB
	}
	egress := o.Egress
	if egress == "" {
		egress = gcpdoctor.DefaultEgress
	}
	fmt.Fprintf(out, "\nQuota pre-check (%s, peak %d parallel jobs, cpu=2, %d GB disk, egress %s):\n", o.Region, cfg.PeakJobs, disk, egress)
	if n, k, ok := rep.DefaultJobsFit(); ok {
		fmt.Fprintf(out, "  this project can run %d parallel default jobs now (first limit: %s)\n", n, k.Plain())
	} else {
		fmt.Fprintln(out, "  the limits could not be read")
	}
	for _, l := range rep.Lines {
		if l.Status != provider.Pass {
			fmt.Fprintf(out, "  %s %s\n", l.Status, quotaname.Text(l.Text()))
		}
	}
	if rep.HasGPULimit && rep.GPUsAllRegions == 0 {
		fmt.Fprintln(out, docsurl.Links("  INFO GPUS-ALL-REGIONS: limit 0: no gpu= job can start (ask only if you need GPU jobs; docs/quotas.md)"))
	}
	reqs := rep.Requests()
	if len(reqs) == 0 {
		return
	}
	fmt.Fprintln(out, "  Requests for the planned peak:")
	for _, q := range reqs {
		fmt.Fprintf(out, "    %s: %s -> %s %s\n", q.Key.Plain(), fmtNum(q.Current), fmtNum(q.Value), q.Unit)
	}
	fmt.Fprintf(out, "  Check them (Google validates, nothing changes; prints the gcloud commands): %s\n", o.quotaCmd("--dry-run"))
	fmt.Fprintf(out, "  Send them (asks first; Google needs a contact e-mail): %s\n", o.quotaCmd("--send", "--email", "YOU@example.com"))
}

// parseGitSource reads a git module source: "git::URL//dir?ref=R" or
// "github.com/OWNER/REPO//dir?ref=R". ok is false for other sources.
func parseGitSource(src string) (url, ref string, ok bool) {
	rest, isGit := strings.CutPrefix(src, "git::")
	gh := false
	if !isGit {
		if rest, gh = strings.CutPrefix(src, "github.com/"); !gh {
			return "", "", false
		}
	}
	rest, query, _ := strings.Cut(rest, "?")
	for _, kv := range strings.Split(query, "&") {
		if v, found := strings.CutPrefix(kv, "ref="); found {
			ref = v
		}
	}
	start := 0
	if i := strings.Index(rest, "://"); i >= 0 {
		start = i + 3
	}
	if i := strings.Index(rest[start:], "//"); i >= 0 {
		rest = rest[:start+i]
	}
	if gh {
		rest = "https://github.com/" + rest
		if !strings.HasSuffix(rest, ".git") {
			rest += ".git"
		}
	}
	return rest, ref, true
}

func isLocalSource(src string) bool {
	return strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") || filepath.IsAbs(src)
}

// checkModuleSource checks that terraform init can read the module: a
// local path has main.tf, and a git source answers git ls-remote. The
// JobVM repository is private until the launch (the release process notes),
// so the default source fails for a new customer (finding 1 of
// a study).
func (o *initOpts) checkModuleSource(ctx context.Context, out io.Writer) error {
	src := o.ModuleSource
	hint := ""
	if wd, err := os.Getwd(); err == nil {
		if _, err := os.Stat(filepath.Join(wd, "terraform", "main.tf")); err == nil {
			if abs, err := filepath.Abs(o.Dir); err == nil {
				if rel, err := filepath.Rel(abs, filepath.Join(wd, "terraform")); err == nil {
					hint = " Here: --module-source " + rel + "."
				}
			}
		}
	}
	if isLocalSource(src) {
		p := src
		if !filepath.IsAbs(p) {
			p = filepath.Join(o.Dir, p)
		}
		if _, err := os.Stat(filepath.Join(p, "main.tf")); err != nil {
			return fmt.Errorf("--module-source %s: no main.tf in %s (a local path is relative to --dir %s). Fix: give the terraform/ folder of the JobVM source, relative to --dir.%s", src, p, o.Dir, hint)
		}
		fmt.Fprintf(out, "module source: %s (local)\n", src)
		return nil
	}
	url, ref, ok := parseGitSource(src)
	if !ok {
		fmt.Fprintf(out, "module source: %s (not checked; terraform init reads it)\n", src)
		return nil
	}
	if err := gitLsRemote(ctx, url, ref); errors.Is(err, errNoGit) {
		return fmt.Errorf("cannot read the module source %s: %w. Fix: install git (https://git-scm.com/downloads), then run the same command again; %s init needs git too", src, err, o.IaC)
	} else if err != nil {
		return fmt.Errorf("the module source %s is not reachable: %v. Fix: check the network access to the module host and that the CLI is a release (jobvm version); or clone the module repository at the tag of this version and run jobvm init with --module-source PATH: the clone folder, relative to --dir.%s See %s, step 1.", src, err, hint, docsurl.URL("docs/ai/gcp.md"))
	}
	fmt.Fprintf(out, "module source: %s (reachable)\n", src)
	return nil
}
