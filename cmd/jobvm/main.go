// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Command jobvm writes, inspects and checks a JobVM install.
//
//	jobvm install --project P --owner O [--region R] [--dir D] [--yes] [--approve-apply] [--state-bucket B] [--fit-quotas] [--json]
//	jobvm init    [--yes --provider gcp|homelab --project P --region R --owner O --auth app|token]
//	jobvm doctor  --project P [--region R] [--name jobvm] [--repo owner/name] [--stage S] [--json]
//	jobvm status  --project P [--region R] [--name jobvm] [--repo owner/name]
//	jobvm overview --project P [--json]
//	jobvm jobs    [show ID] --project P [--view failed] [--repo owner/name] [--since 7d] [--json]
//	jobvm repos   [show OWNER/NAME] --project P [--json]
//	jobvm alerts  --project P [--region R] [--name jobvm] [--json]
//	jobvm report  --project P [--region R] [--name jobvm] [--json]
//	jobvm fleet   --project P [--repo owner/name] [--json]
//	jobvm settings --project P [--changed] [--json]
//	jobvm console --project P [--no-browser] [--show-token] [--json]
//	jobvm github  --project P [--json]
//	jobvm capacity --project P [--only-region NAME] [--machine-type NAME] [--json]
//	jobvm jobs    rerun ID --project P [--what job|failed --attempt N] [--json]
//	jobvm audit   --project P [--kind K] [--q TEXT] [--limit N] [--json]
//	jobvm logs    --project P [--full [--out FILE]] <job-id|job-url|vm-name>
//	jobvm upgrade --project P --to VERSION [--dry-run] [--dir DIR] [--controller-image IMAGE]
//	jobvm quota   plan|request|status --project P [--region R] [--max-vms N]
//	jobvm cost    --project P [--since 7d] [--repo owner/name] [--by repo|workflow|day] [--billing-table P.D.T] [--json]
//	jobvm cost    --real --project P [--since 7d] [--by repo|workflow|day|job] [--billing-view P.D.V] [--settle 24h] [--json]
//	jobvm cost report --project P [--since 7d|14d|30d] [--by repo|workflow|machine|spot|day] [--repo owner/name] [--json]
//	jobvm trends  --project P [--since 7d|14d|30d] [--json]
//	jobvm spend   status|resume --project P [--region R] [--name jobvm] [--json]
//	jobvm control status|set-mode MODE --reason TEXT --project P [--region R] [--name jobvm] [--json]
//	jobvm usage   --project P [--region R] [--name jobvm] [--months 13] [--json]
//	jobvm events  --project P [--name jobvm] [--since 24h] [--event NAME] [--list N] [--json]
//	jobvm timeline --project P [--name jobvm] [--since 24h] [--json]
//	jobvm rightsize --project P [--name jobvm] [--since 14d] [--all] [--json]
//	jobvm cache report --project P [--name jobvm] [--since 14d] [--json]
//	jobvm insights --project P [--name jobvm] [--dataset P.D] [--since 14d] [--repo owner/name] [--kind K] [--limit 10] [--json]
//	jobvm optimize [list|show ID|accept ID|dismiss ID|fixed ID|reopen ID] --project P [--since 14d] [--dry-run] [--json]
//	jobvm mcp     --project P [--scope read|propose|operate] [--print-schema]
//	jobvm prices  [--region R[,R2]] [--pricing-table P.D.T --project P [--billing-account ID]] [--json]
//	jobvm version [--project P [--region R] [--name N]]
//	jobvm apply   [--dir DIR] [--approve-apply=FINGERPRINT] [--json]
//	jobvm uninstall --dry-run --project P [--region R] [--name jobvm]
//
// "install" turns on APIs, writes main.tf and runs terraform or tofu
// (init, plan, and apply after a yes); it never sends a quota request.
// "apply" runs init, plan and apply after a yes, for a main.tf that exists.
// "init" writes files in a local folder only. "logs --full" writes one
// archive. "upgrade" without --dry-run changes main.tf in --dir only. All
// cloud and GitHub calls are read-only, except "doctor --run-test", which
// starts one workflow run, "quota request", which asks Google for more
// quota after the user agrees, "spend resume", which writes the budget
// stop state, "control set-mode", which writes the operator mode, and
// "optimize" and "mcp", which write the optimizer findings and proposals
// (the optimize/ objects of the state bucket; "optimize --dry-run" writes
// nothing). "insights" reads the BigQuery insights views (or the opt-in
// console findings endpoint) and changes nothing. "prices --pricing-table"
// runs a BigQuery query job, which only reads the table.
// Google APIs use Application Default Credentials
// (or a gcloud token). GitHub uses GITHUB_TOKEN or `gh auth token`
// (GITHUB_TOKEN only for github.com or a host that the operator sets).
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"math"
	"os"
	"os/signal"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/clicmd"
	"github.com/jobvm/cli/internal/cost"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/progress"
	scrubpkg "github.com/jobvm/cli/internal/scrub"
	"github.com/jobvm/cli/internal/textcut"
	jobvmversion "github.com/jobvm/cli/internal/version"
	"github.com/jobvm/cli/internal/vmnames"
	"github.com/jobvm/cli/provider"
	_ "github.com/jobvm/cli/providers/aws/doctor"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
	_ "github.com/jobvm/cli/providers/homelab/doctor"
)

// version is the release version of the CLI (see cliVersion).
var version = cliVersion()

// cliVersion is the release version of this binary. A release build sets
// it with -ldflags
// "-X github.com/jobvm/cli/internal/version.Version=...".
// Without -ldflags, the version comes from the build info: a
// "go install .../cmd/jobvm@vX.Y.Z" build, or a build from a clean
// checkout of a release tag, has the module version vX.Y.Z. Each other
// build is "dev".
func cliVersion() string {
	if jobvmversion.Version != "" && jobvmversion.Version != jobvmversion.Dev {
		return jobvmversion.Version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		return jobvmversion.FromModule(bi.Main.Version)
	}
	return jobvmversion.Dev
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	line := startProgress(os.Args[1:], os.Stdout, os.Stderr)
	stderr = line.Writer(os.Stderr)
	ctx = progress.With(ctx, line)
	texttable.Columns, _ = progress.Width(os.Stdout)
	code, err := run(ctx, os.Args[1:], line.Writer(os.Stdout))
	line.Stop()
	if err != nil {
		fmt.Fprintln(termWriter{os.Stderr}, "jobvm:", err)
		if code == 0 {
			code = 2
		}
	}
	os.Exit(code)
}

type hintKey struct{}

// withQuotaNote gives a command its own limit for the waits of the read
// quota, with a note for each wait, and its own hint. ctx can have the limit of
// a command around it: "jobvm mcp" calls withQuotaNote for each tool call and
// for each read of its event streams.
func withQuotaNote(ctx context.Context) context.Context {
	h := &hint{}
	return core.NewQuotaWait(context.WithValue(ctx, hintKey{}, h), h.noteQuotaWait)
}

// setFaster names a fast command for a command that reads many log lines.
// The first wait for the read quota prints it, or the error does. It has an
// effect only on the command of ctx: "jobvm mcp" and the tests run more than
// one in a process.
func setFaster(ctx context.Context, s string) {
	if h, ok := ctx.Value(hintKey{}).(*hint); ok {
		h.swap(s)
	}
}

// noteQuotaWait tells why a command stands still: after an HTTP 429, or
// before a read that is over the read quota.
func (h *hint) noteQuotaWait(wait time.Duration) {
	fmt.Fprintf(stderr, "Cloud Logging: too many reads in this minute. The command continues in %.0f seconds.\n", math.Ceil(wait.Seconds()))
	if s := h.swap(""); s != "" { // one time
		fmt.Fprintf(stderr, "%s\n", s)
	}
}

// hint is a text that some reads at the same time can use.
type hint struct {
	mu   sync.Mutex
	text string
}

// swap sets the text and returns the text before.
func (h *hint) swap(s string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, h.text = h.text, s
	return s
}

// quotaHint adds the hint of the command to an error of the read quota.
func quotaHint(ctx context.Context, err error) error {
	if !errors.Is(err, core.ErrReadQuota) {
		return err
	}
	h, ok := ctx.Value(hintKey{}).(*hint)
	if !ok {
		return err
	}
	if s := h.swap(""); s != "" {
		return fmt.Errorf("%w. %s", err, s)
	}
	return err
}

// reNoRepoFlag is the error of a command that has no --repo.
var reNoRepoFlag = regexp.MustCompile(`flag provided but not defined: -repo(\.|$)`)

// run runs one command. A -h or --help flag gives exit code 0 for each
// command: the flag set writes the help, and it is not an error.
func run(ctx context.Context, args []string, out io.Writer) (int, error) {
	code, err := dispatch(withQuotaNote(ctx), args, termWriter{out})
	if errors.Is(err, flag.ErrHelp) {
		return 0, nil
	}
	if code == 2 && err == nil && len(args) == 2 && slices.Contains([]string{"-h", "-help", "--help"}, args[1]) {
		// A command with subcommands (license, spend) prints its usage for
		// each unknown word and gives 2.
		return 0, nil
	}
	if err != nil && reNoRepoFlag.MatchString(err.Error()) {
		return 2, fmt.Errorf("jobvm %s cannot filter by repository: remove --repo", args[0])
	}
	return code, err
}

func dispatch(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 {
		fmt.Fprint(out, usage)
		return 2, nil
	}
	switch args[0] {
	case "init":
		return initCmd(ctx, args[1:], out)
	case "install":
		return installCmd(ctx, args[1:], out)
	case "apply":
		return applyCmd(ctx, args[1:], out)
	case "doctor":
		return doctor(ctx, args[1:], out)
	case "status":
		return 0, status(ctx, args[1:], out)
	case "overview":
		return overviewCmd(ctx, args[1:], out)
	case "github":
		return githubCmd(ctx, args[1:], out)
	case "capacity":
		return capacityCmd(ctx, args[1:], out)
	case "jobs":
		return jobsCmd(ctx, args[1:], out)
	case "alerts":
		return alertsCmd(ctx, args[1:], out)
	case "report":
		return reportCmd(ctx, args[1:], out)
	case "repos":
		return reposCmd(ctx, args[1:], out)
	case "audit":
		return auditCmd(ctx, args[1:], out)
	case "fleet":
		return fleetCmd(ctx, args[1:], out)
	case "settings":
		return settingsCmd(ctx, args[1:], out)
	case "logs":
		return logs(ctx, args[1:], out)
	case "upgrade":
		return upgradeCmd(ctx, args[1:], out)
	case "trends":
		return trendsCmd(ctx, args[1:], out)
	case "cost":
		if len(args) > 1 && args[1] == "report" {
			return costReportCmd(ctx, args[2:], out)
		}
		return costCmd(ctx, args[1:], out)
	case "quota":
		return quotaCmd(ctx, args[1:], out)
	case "spend":
		return spendCmd(ctx, args[1:], out)
	case "console":
		return consoleCmd(ctx, args[1:], out)
	case "control":
		return controlCmd(ctx, args[1:], out)
	case "usage":
		return usageCmd(ctx, args[1:], out)
	case "license":
		return licenseCmd(ctx, args[1:], out)
	case "events":
		return eventsCmd(ctx, args[1:], out)
	case "timeline":
		return timelineCmd(ctx, args[1:], out)
	case "rightsize":
		return rightsizeCmd(ctx, args[1:], out)
	case "cache":
		return cacheCmd(ctx, args[1:], out)
	case "insights":
		return insightsCmd(ctx, args[1:], out)
	case "optimize":
		return optimizeCmd(ctx, args[1:], out)
	case "markers":
		return markersCmd(ctx, args[1:], out)
	case "migrate":
		return migrateCmd(ctx, args[1:], out)
	case "uninstall":
		return uninstallCmd(ctx, args[1:], out)
	case "mcp":
		return mcpCmd(ctx, args[1:], out)
	case "telemetry":
		return telemetryCmd(ctx, args[1:], out)
	case "prices":
		return pricesCmd(ctx, args[1:], out)
	case "attest":
		return attestCmd(ctx, args[1:], out)
	case "setup":
		return setupCmd(ctx, args[1:], out)
	case "version", "--version", "-version", "-v":
		return versionCmd(ctx, args[1:], out)
	case "help", "-h", "--help":
		cmd, err := helpArgs(args[1:])
		if err != nil {
			return 2, err
		}
		if cmd == nil {
			fmt.Fprint(out, usage)
			return 0, nil
		}
		return run(ctx, cmd, out)
	}
	return 2, unknownCommand(args[0])
}

func versionString() string {
	s := "jobvm " + version
	if bi, ok := debug.ReadBuildInfo(); ok {
		var rev, dirty string
		for _, kv := range bi.Settings {
			switch kv.Key {
			case "vcs.revision":
				rev = kv.Value
			case "vcs.modified":
				if kv.Value == "true" {
					dirty = "+dirty"
				}
			}
		}
		if len(rev) > 12 {
			rev = rev[:12]
		}
		if rev != "" {
			s += " (" + rev + dirty + ")"
		}
		s += " " + bi.GoVersion
	}
	return s
}

// common are the flags that all commands share.
type common struct {
	provider, project, region, name string
	repos                           multi
	andNoRepo                       bool                               // with repos: also read the events that have no repository
	partOK                          bool                               // a read that the quota stops gives the newest events
	client                          func() (*gcpdoctor.HTTPAPI, error) // of readTwo; nil: each read makes one
	fs                              *flag.FlagSet                      // tells which flags the user gave; nil in some tests
}

// cmd puts the flags of the install into the jobvm commands of a text
// (internal/clicmd): --project always, and --region and --name when they
// are not the default or when the user gave them.
func (c common) cmd(s string) string { return c.install().Text(s) }

func (c common) install() clicmd.Install {
	if c.provider != "" && c.provider != "gcp" {
		return clicmd.Install{} // no project: the texts stay as they are
	}
	i := clicmd.Install{Project: c.project, Region: c.region, Name: c.name}
	if c.fs != nil {
		c.fs.Visit(func(f *flag.Flag) {
			i.RegionGiven = i.RegionGiven || f.Name == "region"
			i.NameGiven = i.NameGiven || f.Name == "name"
		})
	}
	return i
}

type multi []string

func (m *multi) String() string { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error {
	if strings.Trim(v, ", ") == "" {
		return errors.New("the value is empty: give OWNER/REPO, or remove --repo for all repositories")
	}
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			if strings.Count(p, "/") != 1 {
				return fmt.Errorf("repo %q: want owner/name", p)
			}
			*m = append(*m, p)
		}
	}
	return nil
}

// bind adds the flags of the install and --repo. Only a command that uses
// --repo calls it. Each other command calls bindInstall.
func (c *common) bind(fs *flag.FlagSet) {
	c.bindInstall(fs)
	fs.Var(&c.repos, "repo", "GitHub repository owner/name (repeat or comma-separate)")
}

func (c *common) bindInstall(fs *flag.FlagSet) {
	c.fs = fs
	fs.StringVar(&c.provider, "provider", "gcp", "provider: "+strings.Join(provider.DoctorNames(), ", "))
	fs.StringVar(&c.project, "project", firstEnv("JOBVM_PROJECT", "CLOUDSDK_CORE_PROJECT", "GOOGLE_CLOUD_PROJECT"), "cloud project")
	fs.StringVar(&c.region, "region", firstEnv("JOBVM_REGION"), "region (default us-central1)")
	fs.StringVar(&c.name, "name", "jobvm", "install name (the Terraform name variable)")
}

// reProjectRead is a Google Cloud project ID. It also accepts the old
// domain-scoped form DOMAIN:ID. The read commands put the value into
// Google API paths and into next-step text (audit finding A-11).
var reProjectRead = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]{0,61}[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

// errProjectID is the error of a value that is not a project ID. The
// most common causes are the name or the number of the project.
func errProjectID(flag, v string) error {
	return fmt.Errorf("%s %q: want a Google Cloud project ID (6 to 30 lower case letters, digits and -, first a letter), not the project name or number. To find it: gcloud projects list", flag, v)
}

func (c *common) check() error {
	if c.project == "" {
		return errors.New("--project is required (or set JOBVM_PROJECT)")
	}
	if !reProjectRead.MatchString(c.project) {
		return errProjectID("--project", c.project)
	}
	if c.region == "" {
		c.region = "us-central1"
	}
	if !reRegion.MatchString(c.region) {
		return fmt.Errorf("--region %q: want a region such as us-central1", c.region)
	}
	return nil
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// flagError is the text of a wrong flag. For a name that is not a flag, it
// gives the flag with a near name.
func flagError(fs *flag.FlagSet, err error) string {
	name, ok := strings.CutPrefix(err.Error(), "flag provided but not defined: -")
	if !ok {
		return err.Error()
	}
	var names []string
	fs.VisitAll(func(f *flag.Flag) { names = append(names, f.Name) })
	if n := labels.Nearest(name, names); n != "" {
		return err.Error() + " (did you mean --" + n + "?)"
	}
	return err.Error()
}

// parseFlags parses the flags of a command. -h prints the usage text and
// the flag list to out. A wrong flag gives one short error that names
// -h, not the full flag list.
func parseFlags(fs *flag.FlagSet, args []string, out io.Writer, usage string) error {
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fs.SetOutput(out)
		printHelp(out, fs, usage)
		return err
	}
	fs.SetOutput(out)
	if err != nil {
		return fmt.Errorf("%s. For the flags, run: jobvm %s -h", flagError(fs, err), fs.Name())
	}
	return nil
}

const doctorUsage = `jobvm doctor: check an install, from the plan to the first job

  jobvm doctor --project P [--region R] [--name N] [--stage S]
               [--repo OWNER/REPO] [--tf DIR] [--json] [-v]

--project is required with the provider gcp (the default). You can also
set JOBVM_PROJECT. --region has the default us-central1. With --dir or
--tf, the doctor reads project_id, region and name from DIR/main.tf for
each of --project, --region and --name that you do not give. A flag that
you give always wins. The doctor prints the values that it read.

The stages, in order, with one example for each stage:

  preflight  before the apply:
             jobvm doctor --project P --stage preflight
  deployed   after the apply:
             jobvm doctor --project P --stage deployed --tf DIR
  github     after you install the GitHub App:
             jobvm doctor --project P --stage github --repo OWNER/REPO
  first-job  after the first job:
             jobvm doctor --project P --stage first-job --repo OWNER/REPO

Without --stage, the doctor runs deployed, github and first-job. Each run
prints the next step. Exit code 1: one or more checks FAIL.

Flags:
`

func doctor(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	var c common
	c.bind(fs)
	stageFlag := fs.String("stage", "", "preflight, deployed, github, first-job, all, or a comma list (default: deployed,github,first-job)")
	tf := fs.String("tf", "", "Terraform folder with terraform.tfstate (optional)")
	asJSON := fs.Bool("json", false, "print JSON")
	verbose := fs.Bool("v", false, "print all details, also of passed checks")
	jobs := fs.Int("jobs", 20, "jobs per repository for the start-time stats")
	maxVMs := fs.Int("max-vms", 10, "quota check: planned peak of concurrent jobs without an own fleet limit")
	vmCPUs := fs.Int("vm-cpus", 2, "quota check: vCPUs of the default job")
	vmDisk := fs.Int("vm-disk-gb", 0, "quota check: boot disk GB of the default job (default: the install disk_default_gb, else 75)")
	families := fs.String("families", "", "quota check: families of the default jobs, for example n2d,c4a (default: the launcher default per arch)")
	maxHours := fs.Int("max-hours", 6, "VM age limit for the orphan check")
	noSecrets := fs.Bool("no-secret-access", false, "do not read the controller's GitHub credential (in memory only)")
	only := fs.String("only", "", "run only checks whose ID starts with one of these (comma-separated)")
	ctlImage := fs.String("controller-image", "", "preflight (gcp): the controller image to look for")
	planEnv := fs.String("env", "", "preflight (gcp): the env of the planned install (default production; jobvm init --env)")
	egress := fs.String("egress", "", "preflight (gcp): the planned egress: external_ip (default), nat, managed_proxy, self_nat, proxy, existing")
	imageX64 := fs.String("image-x64", "", "preflight (gcp): the planned image_x64 (default: the module default)")
	imageARM64 := fs.String("image-arm64", "", "preflight (gcp): the planned image_arm64 (default: the module default)")
	envFile := fs.String("env-file", "", "homelab: the env file (default /etc/jobvm/jobvm.env)")
	ctlURL := fs.String("controller-url", "", "homelab: the public webhook base URL, if any")
	runTest := fs.String("run-test", "", "first-job: dispatch --workflow in this owner/repo and follow it (writes: starts one workflow run)")
	workflow := fs.String("workflow", "", "first-job --run-test: the workflow file, for example smoke.yml")
	ref := fs.String("ref", "", "first-job --run-test: the branch (default: the default branch)")
	runTimeout := fs.Duration("run-timeout", 15*time.Minute, "first-job --run-test: how long to wait for the jobs to start")
	initDir := fs.String("dir", "", "the folder that jobvm init wrote (for the next-step text)")
	if err := parseFlags(fs, args, out, doctorUsage); err != nil {
		return 2, err
	}
	stages, err := core.ParseStages(*stageFlag)
	if err != nil {
		return 2, err
	}
	tfNote := ""
	if c.provider == "gcp" {
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		mainDir := *initDir
		if mainDir == "" {
			mainDir = *tf
		}
		tfNote = fillFromMainTF(&c, set, mainDir)
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	if *runTest != "" && strings.Count(*runTest, "/") != 1 {
		return 2, fmt.Errorf("--run-test %q: want owner/name", *runTest)
	}
	d, err := provider.NewDoctor(c.provider)
	if err != nil {
		return 2, err
	}
	opts := provider.DoctorOptions{
		Name: c.name, Project: c.project, Region: c.region, TerraformDir: *tf, Repos: c.repos,
		Params: map[string]string{
			"max-vms": strconv.Itoa(*maxVMs), "vm-cpus": strconv.Itoa(*vmCPUs), "vm-disk-gb": strconv.Itoa(*vmDisk),
			"families": *families, "max-hours": strconv.Itoa(*maxHours),
			"controller-image": *ctlImage, "egress": *egress, "env": *planEnv,
			"image-x64": *imageX64, "image-arm64": *imageARM64, "jobvm-version": version,
			"env-file": *envFile, "controller-url": *ctlURL, "no-secret-access": strconv.FormatBool(*noSecrets),
		},
	}
	var install *provider.Install
	var checks []provider.Check
	if core.Has(stages, core.Preflight) {
		pf, ok := d.(core.Preflighter)
		if !ok {
			return 2, fmt.Errorf("provider %s has no preflight checks", c.provider)
		}
		pre, err := pf.Preflight(ctx, opts)
		if err != nil {
			return 2, err
		}
		checks = append(checks, pre...)
	}
	cliToken := ""
	var cliGitHub *core.GH
	gitHubWeb := ""
	if core.Has(stages, core.Deployed) || core.Has(stages, core.GitHub) || core.Has(stages, core.FirstJob) {
		inst, cs, err := d.Discover(ctx, opts)
		if err != nil {
			return 2, err
		}
		install = inst
		useInstallLabels(install.Labels)
		if *noSecrets {
			install.GitHubCredential = nil
			if install.GitLab != nil {
				install.GitLab.Token = nil
			}
		}
		h, err := cliHost(install.GitHubHost)
		if err != nil {
			return 2, err
		}
		cliGitHub, gitHubWeb = cliGH(h), h.Web()
		tfDir := *initDir
		if tfDir == "" {
			tfDir = *tf
		}
		cliToken = githubTokenFor(ctx, h, tfDir)
		gh := &core.GitHubChecks{GH: cliGitHub, CLIToken: cliToken, Env: *planEnv,
			Install: install, Repos: c.repos, Jobs: *jobs}
		if c.provider == "gcp" {
			gh.JobWhys = func(ctx context.Context, since time.Time, ids []int64) (map[int64]events.Why, error) {
				api, err := gcpAPI(ctx, c)
				if err != nil {
					return nil, err
				}
				return gcpdoctor.JobWhys(ctx, api, readOrigin(ctx, api, c), c.project, c.name, since, ids)
			}
		}
		if !h.IsDotcom() {
			gh.CLIHost = h.Name()
		}
		checks = append(checks, cs...)
		checks = append(checks, gh.Checks()...)
		if install.GitLab != nil {
			// GitLab intake (preview): only when the install has it.
			checks = append(checks, (&core.GitLabChecks{Install: install}).Checks()...)
		}
	}
	if install == nil {
		install = &provider.Install{Provider: c.provider, Name: c.name}
	}
	checks = core.SelectStages(checks, stages)
	if *only != "" {
		var keep []provider.Check
		for _, ch := range checks {
			for _, p := range strings.Split(*only, ",") {
				p = strings.TrimSpace(p)
				if p != "" && strings.HasPrefix(ch.ID, p) {
					keep = append(keep, ch)
					break
				}
			}
		}
		checks = keep
	}
	reports := core.Run(ctx, checks, doctorParallel, 90*time.Second)
	if *runTest != "" && core.Has(stages, core.FirstJob) {
		rt := &core.RunTest{GH: cliGitHub, Token: cliToken,
			Repo: *runTest, Workflow: *workflow, Ref: *ref, Timeout: *runTimeout}
		reports = append(reports, core.Run(ctx, []provider.Check{rt.Check()}, 1, *runTimeout+time.Minute)...)
	}
	flags := ""
	if c.provider == "gcp" {
		q := core.ShellQuote
		flags = "--project " + q(c.project) + " --region " + q(c.region)
		if i := c.install(); c.name != "jobvm" || i.NameGiven {
			flags += " --name " + q(c.name)
		}
		reports = c.install().Reports(reports)
	} else if c.provider == "aws" {
		var parts []string
		if c.project != "" {
			parts = append(parts, "--project "+core.ShellQuote(c.project))
		}
		if c.region != "" {
			parts = append(parts, "--region "+core.ShellQuote(c.region))
		}
		if c.name != "jobvm" {
			parts = append(parts, "--name "+core.ShellQuote(c.name))
		}
		flags = strings.Join(parts, " ")
	} else if *envFile != "" {
		flags = "--env-file " + core.ShellQuote(*envFile)
	}
	env := install.Env
	if env == "" {
		env = *planEnv
	}
	dir := *initDir
	if dir == "" {
		dir = *tf // the folder of the state is the folder of jobvm init
	}
	next := core.NextStep(stages, reports, core.StepContext{Provider: c.provider, Flags: flags, Repos: c.repos, Dir: dir, IaC: defaultIaC(), Env: env, Web: gitHubWeb})
	if *asJSON {
		if err := writeDoctorJSON(out, core.NewDoc(install, stages, reports, next)); err != nil {
			return 2, err
		}
	} else {
		names := make([]string, len(stages))
		for i, s := range stages {
			names[i] = string(s)
		}
		where := c.project + "/" + c.region
		if c.provider == "aws" {
			where = strings.Trim(c.project+"/"+c.region, "/")
			if where == "" {
				where = "default region"
			}
			where += " (preview)"
		} else if c.provider != "gcp" {
			where = "local host"
		}
		header := fmt.Sprintf("jobvm doctor (%s): %s on %s %s", strings.Join(names, ","), c.name, c.provider, where)
		if tfNote != "" {
			header += "\n" + tfNote
		}
		scrubbed := scrubDoc(core.NewDoc(install, stages, reports, next))
		core.WriteText(out, header, scrubbed.Checks, *verbose)
		fmt.Fprintln(out, "next: "+scrubbed.Next)
	}
	if core.Counts(reports)[provider.Fail] > 0 {
		return 1, nil
	}
	return 0, nil
}

// writeDoctorJSON prints the doctor document through the secret scrub
// of the MCP doctor tool. Each check must keep secrets out of its
// result; this is the last layer when one does not (audit finding A-07).
// AI agents read this output (docs/ai/README.md).
func writeDoctorJSON(out io.Writer, d core.Doc) error {
	return core.WriteDoc(out, scrubDoc(d))
}

// scrubDoc returns a copy of d with each text field put through the
// secret scrub. The scrub works on the strings before the JSON encoding:
// on the encoded text a rule can remove the backslash of an escape
// (\"), and the JSON becomes invalid.
func scrubDoc(d core.Doc) core.Doc {
	s := scrubpkg.Text
	d.Provider, d.Name, d.URL, d.Next = s(d.Provider), s(d.Name), s(d.URL), s(d.Next)
	checks := make([]core.Report, len(d.Checks))
	for i, r := range d.Checks {
		r.ID, r.Title, r.Reason, r.Fix = s(r.ID), s(r.Title), s(r.Reason), s(r.Fix)
		if r.Details != nil {
			det := make([]string, len(r.Details))
			for j, l := range r.Details {
				det[j] = s(l)
			}
			r.Details = det
		}
		r.Headline, r.Impact = s(r.Headline), s(r.Impact)
		r.Steps = slices.Clone(r.Steps)
		for j := range r.Steps {
			r.Steps[j] = s(r.Steps[j])
		}
		r.Items = slices.Clone(r.Items)
		for j := range r.Items {
			it := &r.Items[j]
			for _, f := range []*string{&it.Name, &it.Where, &it.ID, &it.Problem, &it.Now, &it.Want, &it.Command, &it.Note} {
				*f = s(*f)
			}
		}
		checks[i] = r
	}
	d.Checks = checks
	return d
}

func gcpAPI(ctx context.Context, c common) (gcpdoctor.API, error) {
	if c.provider != "gcp" {
		return nil, fmt.Errorf("status and logs support only the gcp provider now")
	}
	return gcpdoctor.NewHTTPAPI(ctx, c.project)
}

func status(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	var c common
	c.bind(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := parseFlags(fs, args, out, statusUsage); err != nil {
		return err
	}
	if err := c.check(); err != nil {
		return err
	}
	api, err := gcpAPI(ctx, c)
	if err != nil {
		return err
	}
	h, err := cliHost("")
	if err != nil {
		return err
	}
	token := ""
	if len(c.repos) > 0 {
		token = githubToken(ctx, h) // can start gh
	}
	if *asJSON {
		r, err := readStatus(ctx, api, cliGH(h), token, c)
		if r == nil {
			return err
		}
		if werr := writeIndented(out, r); werr != nil {
			return werr
		}
		return err
	}
	return printStatus(ctx, api, cliGH(h), token, c, out, time.Now())
}

// statusRepos is the most repositories that jobvm status reads at the same
// time.
const statusRepos = 4

// printStatus reads the parts of the status at the same time and prints
// them in a fixed order. A part that fails does not hide the others: the
// error of the VM list comes back at the end.
func printStatus(ctx context.Context, api gcpdoctor.API, gh *core.GH, token string, c common, out io.Writer, now time.Time) error {
	_, err := statusOf(ctx, api, gh, token, c, out, now)
	return err
}

// statusOf prints the state of an install, and returns it for --json. With
// an error of the VM list, it returns the other parts too.
func statusOf(ctx context.Context, api gcpdoctor.API, gh *core.GH, token string, c common, out io.Writer, now time.Time) (*statusReport, error) {
	var all []gcpdoctor.Runner
	var silent []string
	var vmErr error
	vmsDone := make(chan struct{})
	go func() {
		defer close(vmsDone)
		all, silent, vmErr = gcpdoctor.ListRunners(ctx, api, c.project, c.region)
	}()
	facts := gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
	if noInstall(facts) {
		return nil, noService(facts, c) // a wrong --region or --name, not an install with 0 VMs
	}
	useInstallLabels(facts.Labels())
	// The queue names have a random suffix and one queue for each shard:
	// read them from the controller (JOBVM_TASKS_QUEUE).
	queues := facts.Queues()
	tasks := make([][]gcpdoctor.Task, len(queues))
	taskErrs := make([]error, len(queues))
	// Only the jobs that this install takes: the env of the job label is
	// the env of the controller (as gh.latency and gh.stuck count).
	env := facts.Get("JOBVM_ENV", "")
	repos := make([]repoStatus, len(c.repos))
	var wg sync.WaitGroup
	for i, q := range queues {
		wg.Go(func() { tasks[i], taskErrs[i] = gcpdoctor.ListTasks(ctx, api, q) })
	}
	if token != "" {
		slots := make(chan struct{}, statusRepos)
		for i, repo := range c.repos {
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				repos[i] = queuedJobs(ctx, gh, token, repo, env, now)
			})
		}
	}
	<-vmsDone
	wg.Wait()

	// Only the VMs of this install (--name). Other installs can share the project.
	var vms []gcpdoctor.Runner
	for _, v := range all {
		if v.Install == provider.InstallID(c.name) {
			vms = append(vms, v)
		}
	}
	fmt.Fprintf(out, "jobvm status: %s/%s\n", c.project, c.region)
	rep := &statusReport{Install: c.name, Project: c.project, Region: c.region, VMs: []statusVM{}, Tasks: []statusTask{}, Queued: []statusRepoJob{}}
	rep.ConsoleURL, rep.ConsoleErr = printConsole(out, facts)
	if vmErr != nil {
		vmErr = fmt.Errorf("list VMs: %w", vmErr)
		rep.VMsError = vmErr.Error()
		fmt.Fprintln(out, "VMs: not read")
	} else {
		fmt.Fprintf(out, "VMs: %d\n", len(vms))
	}
	if len(silent) > 0 {
		rep.VMsSilentZones = silent
		fmt.Fprintf(out, "  The list is not complete: no answer from %s.\n  A VM there can exist and run its job. Run jobvm status again later.\n", strings.Join(silent, ", "))
	}
	for _, v := range vms {
		model := "on-demand"
		if v.Spot {
			model = "spot"
		}
		repo := v.Owner + "/" + v.Repo
		if v.Kind == "pool" {
			repo = "(warm pool)"
		}
		rep.VMs = append(rep.VMs, statusVM{Name: v.Name, Status: v.Status, Kind: v.Kind, Repo: strings.Trim(v.Owner+"/"+v.Repo, "/"), Workflow: v.Workflow, MachineType: v.MachineType, Spot: v.Spot, Zone: v.Zone, Created: v.Created})
		fmt.Fprintf(out, "%s %s\n", v.Name, v.Status)
		fmt.Fprintf(out, "  %s %s\n", repo, v.Workflow)
		fmt.Fprintf(out, "  %s %s %s %s\n", v.MachineType, model, core.Short(now.Sub(v.Created)), v.Zone)
	}
	read, count, least := 0, 0, ""
	for i, q := range queues {
		if taskErrs[i] != nil {
			text := fmt.Sprintf("%s: %v", q[strings.LastIndex(q, "/")+1:], taskErrs[i])
			rep.TasksError = strings.TrimPrefix(rep.TasksError+"; "+text, "; ")
			fmt.Fprintf(out, "tasks: %s\n", text)
			if len(tasks[i]) == 0 {
				continue
			}
			least = "at least "
		}
		read++
		count += len(tasks[i])
	}
	if read > 0 {
		other := ""
		if read < len(queues) {
			other = "other "
		}
		fmt.Fprintf(out, "Tasks in the %s%d task queues of %s: %s%d\n", other, read, c.name, least, count)
	}
	for _, ts := range tasks {
		for _, t := range ts {
			rep.Tasks = append(rep.Tasks, statusTask{Name: t.Name[strings.LastIndex(t.Name, "/")+1:], Tries: int(t.DispatchCount), Created: t.CreateTime})
			fmt.Fprintf(out, "  %s tries %d age %s\n", t.Name[strings.LastIndex(t.Name, "/")+1:], t.DispatchCount, core.Short(now.Sub(t.CreateTime)))
		}
	}
	if len(c.repos) > 0 && token == "" {
		rep.QueuedError = "no GitHub token"
		fmt.Fprintln(out, "queued jobs: no GitHub token")
	} else {
		for _, r := range repos {
			rep.Queued = append(rep.Queued, r.report)
			fmt.Fprint(out, r.text)
		}
	}
	return rep, vmErr
}

// repoStatus is the text and the JSON part of one repository.
type repoStatus struct {
	text   string
	report statusRepoJob
}

// queuedJobs is the part of jobvm status for the queued jobs of one
// repository.
func queuedJobs(ctx context.Context, gh *core.GH, token, repo, env string, now time.Time) repoStatus {
	var out strings.Builder
	q := statusRepoJob{Repo: repo, Jobs: []statusJob{}}
	envNote := ""
	if env != "" && env != "production" {
		envNote = " with env=" + env
	}
	var jobs []core.Job
	for _, st := range []string{"queued", "in_progress"} {
		js, err := core.RecentJobs(ctx, gh, token, repo, st, 50)
		if err != nil {
			q.Error = err.Error()
			fmt.Fprintf(&out, "%s: %v\n", repo, err)
			break
		}
		jobs = append(jobs, js...)
	}
	n := 0
	for _, j := range jobs {
		if j.Status == "queued" && core.JobOfEnv(j, env) {
			n++
		}
	}
	fmt.Fprintf(&out, "Queued jobs%s in %s: %d\n", envNote, repo, n)
	for _, j := range jobs {
		if j.Status != "queued" || !core.JobOfEnv(j, env) {
			continue
		}
		q.Jobs = append(q.Jobs, statusJob{ID: j.ID, Name: j.Name, Labels: j.Labels, Created: j.CreatedAt})
		fmt.Fprintf(&out, "  %d %s, %s\n", j.ID, core.Trunc(textcut.Printable(j.Name), 30), core.Short(now.Sub(j.CreatedAt)))
		fmt.Fprintf(&out, "    %s\n", textcut.Printable(strings.Join(j.Labels, " ")))
	}
	return repoStatus{out.String(), q}
}

func logs(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	var c common
	c.bindInstall(fs)
	all := fs.Bool("all", false, "print all serial console lines, not only the agent lines")
	sinceText := fs.String("since", "7d", "how far back to search Cloud Logging: days (7d) or a duration (36h)")
	full := fs.Bool("full", false, "write one diagnostic archive (tar.gz) of the job: controller log, launch decision, VM serial console and logs, VM metadata (allow list, no secrets), instance, GitHub job, cache and collector lines, doctor result")
	outPath := fs.String("out", "", "--full: the archive path (default jobvm-logs-JOB-TIME.tar.gz in this folder)")
	noDoctor := fs.Bool("no-doctor", false, "--full: do not run the deployed doctor checks")
	// Allow the job ID before the flags.
	var pos []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, args = append(pos, args[0]), args[1:]
	}
	// Flags can also come after the job ID.
	for {
		if err := parseFlags(fs, args, out, logsUsage); err != nil {
			return 2, err
		}
		if fs.NArg() == 0 {
			break
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	if len(pos) != 1 {
		return 2, errors.New("usage: jobvm logs [flags] <job-id|job-url|vm-name>")
	}
	since, err := cost.ParseSince(*sinceText)
	if err != nil {
		return 2, err
	}
	if err := c.check(); err != nil {
		return 2, err
	}
	if *full {
		return 0, logsFull(ctx, c, pos[0], *outPath, since, *noDoctor, out)
	}
	api, err := gcpAPI(ctx, c)
	if err != nil {
		return 2, err
	}
	found, err := jobLogs(ctx, api, c, pos[0], *all, since, out, time.Now(), githubJob)
	if err != nil {
		return 2, err
	}
	if !found {
		return 1, nil
	}
	return 0, nil
}

// vmName turns a job ID into the VM name of the install (vmnames.Names).
// A VM name stays as it is.
func vmName(install, arg string) (name string, jobID string) {
	n := vmnames.NamesFor(install)
	if id, err := strconv.ParseInt(arg, 10, 64); err == nil {
		return n.Job(id), arg
	}
	if id, _, ok := n.ParseJob(arg); ok {
		return arg, strconv.FormatInt(id, 10)
	}
	return arg, strings.TrimPrefix(arg, n.Prefix())
}

func agentLines(text string, all bool) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimRight(l, "\r")
		if l == "" {
			continue
		}
		if all || strings.Contains(l, "jobvm-agent") {
			if i := strings.Index(l, "jobvm-agent"); i >= 0 && !all {
				// Drop the syslog prefix; keep the agent's own time stamp.
				if j := strings.LastIndex(l[:i], "Z "); j > 0 {
					if k := strings.LastIndex(l[:j], " "); k >= 0 {
						l = l[k+1:]
					}
				}
			}
			out = append(out, l)
		}
	}
	return out
}

// repeatWhyAfter is the number of log lines after which the reason comes a
// second time: the start of a long output is not on the screen any more.
const repeatWhyAfter = 40

// jobLogs prints the reason and the next step of a job, then the lines of
// the job or the VM. readJob reads a job from GitHub (nil: no read). found is
// false when JobVM has no line and no VM of it.
func jobLogs(ctx context.Context, api gcpdoctor.API, c common, arg string, all bool, since time.Duration, out io.Writer, now time.Time, readJob jobReader) (found bool, err error) {
	var body, why bytes.Buffer
	// The reason can need the settings of the install: they are read at the same
	// time.
	facts := newLater(ctx, func(ctx context.Context) (*gcpdoctor.Facts, error) {
		return gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region}), nil
	})
	facts.run()
	defer facts.end()
	in, err := logLines(ctx, api, c, arg, all, since, &body, now)
	if err == nil && in.why {
		in.readJob, in.facts = readJob, func() *gcpdoctor.Facts { f, _ := facts.get(); return f }
		printWhy(ctx, api, c, in.whyInput, &why)
	}
	if why.Len() > 0 {
		fmt.Fprintf(out, "%s\n", why.Bytes()) // an empty line before the log lines
	}
	if _, werr := out.Write(body.Bytes()); werr != nil {
		return false, werr
	}
	if why.Len() > 0 && bytes.Count(body.Bytes(), []byte("\n")) > repeatWhyAfter {
		fmt.Fprintf(out, "\n%s", why.Bytes())
	}
	return in.found, err
}

type logsResult struct {
	whyInput
	why   bool // look for the reason
	found bool // JobVM has a line or a VM
}

// readAll runs the reads at the same time and waits for all of them.
func readAll(reads ...func()) {
	var wg sync.WaitGroup
	for _, f := range reads {
		wg.Go(f)
	}
	wg.Wait()
}

// logLines prints the lines of a job or a VM. Each read of Cloud Logging
// needs 2 to 3 s, so the reads that most calls need run at the same time.
func logLines(ctx context.Context, api gcpdoctor.API, c common, arg string, all bool, since time.Duration, out io.Writer, now time.Time) (logsResult, error) {
	res := logsResult{}
	runID := ""
	if strings.HasPrefix(arg, "http") {
		// The address of the job page on GitHub, as with --full.
		t, err := parseTarget(c.name, arg)
		if err != nil {
			return res, err
		}
		res.url, arg, runID = arg, t.JobID, t.RunID
	}
	res.arg = arg
	name, jobID := vmName(c.name, arg)
	isJob := arg == jobID
	old := logWindow{from: now.Add(-since)} // the full search
	// Only the lines of this install: another install in the project can
	// have lines of the same job, and its reason is not the reason here.
	// The events have job_id (a cache.op event of the job can name the VM
	// of another job after a swap). A GitHub credential also has a name, for
	// example jobvm-1.
	jobFilter := fmt.Sprintf(`resource.type="cloud_run_revision" AND ((jsonPayload.name=%q AND NOT jsonPayload.message="github: credential") OR jsonPayload.job=%s%s%s)`,
		name, quoteNum(jobID), jobIDClause(jobID), scaleSetClause(runID))
	services := gcpdoctor.ServiceClause(c.name)
	vms := &vmReads{ctx: ctx, api: api, c: c, zones: map[string]*later[string]{}, early: map[string]*vmLog{}}
	defer vms.end()
	startedOn := func(since time.Time) *later[*events.Record] {
		vm := name // a copy: name changes below when another VM ran the job
		l := newLater(ctx, func(rctx context.Context) (*events.Record, error) {
			// readOrigin keeps its result, so it has the context of the command.
			r, ok, err := gcpdoctor.StartedOn(rctx, api, readOrigin(ctx, api, c), c.project, c.name, since, vm)
			if !ok {
				return nil, err
			}
			return &r, err
		})
		vms.ends = append(vms.ends, l.end)
		return l
	}

	var ces []gcpdoctor.LogEntry
	var cerr, zerr error
	var zone, started string
	// The slow reads of the full time start when the short searches do not find
	// the job. A VM that is still there gives its serial console: then nobody
	// waits for its log.
	vmlog, onVM := vms.log(name, old), startedOn(old.from)
	find := jobSearch{since: old.from, now: now, read: func(ctx context.Context, w logWindow) ([]gcpdoctor.LogEntry, error) {
		return gcpdoctor.ReadLogs(ctx, api, c.project, jobFilter+" AND "+services+w.clause(), 200)
	}, span: func(es []gcpdoctor.LogEntry) (start, end time.Time) {
		return jobSpan(readOrigin(ctx, api, c), es, jobID)
	}, whole: func(es []gcpdoctor.LogEntry, from time.Time) bool {
		return jobWhole(readOrigin(ctx, api, c), es, jobID, from)
	}, slow: func() {
		vmlog.run()
		if isJob {
			onVM.run()
		}
	}}
	recent := now.Add(-jobRecent)
	// A VM can run another job than the job of its name, and also later. So the
	// times of the job are not the times of the VM: a VM name gets the full search.
	if isJob && jobIDClause(jobID) != "" && recent.After(old.from) {
		vms.ahead(name, vmWindow(recent, time.Time{}, old.from, now))
		find.times = func(ctx context.Context) (logWindow, bool) {
			w, vm, ok := consoleJobTimes(ctx, api, c, jobID)
			if ok && vm != "" && w.from.Before(recent) {
				vms.zone(vm).run()
				vms.ahead(vm, logWindow{vmWindow(w.from, time.Time{}, old.from, now).from, w.to})
			}
			return w, ok
		}
	}
	readAll(func() {
		ces, cerr = find.find(ctx)
	}, func() {
		if zone, zerr = vms.zone(name).get(); zone != "" {
			vmlog.stop()
		}
	}, func() { readOrigin(ctx, api, c) })
	res.ctl = ces
	var start, end time.Time
	if cerr == nil {
		start, end = find.span(ces)
	}

	// After a swap, the VM with the name of this job runs another job. Then
	// its console and its log are not of this job. The job can also have a
	// later VM (-a2). The start event names the VM that ran the job.
	swapped, other := false, false
	if isJob && cerr == nil {
		started = startedRunner(gcpdoctor.LineRecords(readOrigin(ctx, api, c), ces), jobID)
	}
	if other = started != "" && started != name; other {
		of := ""
		if id, _, ok := vmnames.NamesFor(c.name).ParseJob(started); ok {
			of = ", a later VM of the job"
			if j := strconv.FormatInt(id, 10); j != jobID {
				of = ", the VM of the job " + j + " (GitHub gives a free runner to any job with the same labels)"
			}
		}
		fmt.Fprintf(out, "the job %s started on %s%s\n", jobID, started, of)
		name = started
		vmlog = vms.logOf(name, start, end, old.from, now)
		vmlog.run()
		zone, zerr = vms.zone(name).get()
	} else if started != "" { // this VM ran the job, and only this job
		vmlog = vms.logOf(name, start, end, old.from, now)
	}
	silent := provider.SilentZones(zerr)
	if zerr != nil && len(silent) == 0 {
		return res, zerr
	}
	if isJob && started == "" {
		// No VM with the name of the job is older than the job. So a job of the last
		// hours needs no read of the full time. The VM can run another job, so its
		// log has no end.
		if made := madeAt(find.whole, ces, start); made.After(recent) && made.After(old.from) {
			onVM = startedOn(made)
			vmlog = vms.logOf(name, start, time.Time{}, old.from, now)
		}
		onVM.run()
		if zone == "" {
			vmlog.run() // at the same time
		}
		on, serr := onVM.get()
		if serr != nil {
			fmt.Fprintf(out, "cannot read which job the VM %s runs: %s\n", name, core.Trunc(textcut.Printable(serr.Error()), 200))
		}
		if swapped = on != nil && on.JobID != "" && on.JobID != jobID; swapped {
			fmt.Fprintf(out, "%s ran the job %s, not the job %s (GitHub gives a free runner to any job with the same labels). JobVM has no start of the job %s in its log yet\n",
				name, textcut.Printable(on.JobID), jobID, jobID)
		}
	}
	if zone != "" && !swapped {
		res.found = true
		text, err := gcpdoctor.SerialOutput(ctx, api, c.project, zone, name)
		switch {
		case gcpdoctor.IsNotReady(err):
			fmt.Fprintf(out, "%s (%s): Google Cloud still makes this VM, and it has no serial console yet. Wait 1 minute, then run the command again\n", textcut.Printable(name), zone)
		case err != nil:
			return res, fmt.Errorf("serial console of %s: %w", textcut.Printable(name), err)
		default:
			lines := agentLines(text, all)
			fmt.Fprintf(out, "%s (%s), serial console, %d lines\n", textcut.Printable(name), zone, len(lines))
			for _, l := range lines {
				fmt.Fprintln(out, textcut.Printable(scrubpkg.Text(l)))
			}
		}
		if isJob {
			// The reason of a job that did not start yet. The console is the
			// answer already, so an error here is only a note.
			if cerr != nil {
				fmt.Fprintf(out, "cannot read the controller lines of the job: %s\n", core.Trunc(textcut.Printable(cerr.Error()), 200))
			}
			res.why = len(ces) > 0
		}
		return res, nil
	}
	if !swapped {
		// JobVM makes no VM for a job that it refuses or holds: "gone" is
		// false for such a job.
		where := "no VM with this name now (deleted, or never made)"
		if len(silent) > 0 {
			where = "no answer from " + strings.Join(silent, ", ") + ", so the VM can still be there"
		}
		fmt.Fprintf(out, "%s: %s; reading Cloud Logging (%s)\n", textcut.Printable(name), where, vmlog.window.text(old.from, since))
		vs, err := vmlog.get()
		if err != nil {
			return res, err
		}
		var lines []string
		for i := len(vs) - 1; i >= 0; i-- {
			t := vs[i].Text()
			if all || strings.Contains(t, "jobvm-agent") || strings.Contains(vs[i].LogName, "startupscript") {
				lines = append(lines, agentLines(t, all)...)
			}
		}
		fmt.Fprintf(out, "VM log lines: %d\n", len(lines))
		for _, l := range lines {
			fmt.Fprintln(out, textcut.Printable(scrubpkg.Text(l)))
		}
		res.vmLines = len(lines)
	}
	if cerr != nil {
		return res, cerr
	}
	fmt.Fprintf(out, "controller lines: %d\n", len(ces))
	for i := len(ces) - 1; i >= 0; i-- {
		e := ces[i]
		fmt.Fprintf(out, "%s %s %s\n", e.Timestamp.UTC().Format("15:04:05"), e.Severity, core.Trunc(textcut.Printable(scrubpkg.Text(lineText(e))), 240))
	}
	if len(ces) == 0 {
		// Only a hint: after an error, the reason still comes.
		others, err := gcpdoctor.ReadLogs(ctx, api, c.project, jobFilter+" AND NOT "+services+old.clause(), 50)
		if err != nil {
			fmt.Fprintf(out, "cannot look for lines of another install: %s\n", core.Trunc(textcut.Printable(err.Error()), 200))
		}
		if s := serviceNames(others); s != "" {
			fmt.Fprintf(out, "another install of the project has lines of this job (%s): use its --name and --region to see them\n", s)
		}
	}
	res.why, res.found = true, res.vmLines+len(ces) > 0 || swapped
	return res, nil
}

// startedRunner is the runner of the newest runner.started event of the
// job, or "".
func startedRunner(rs []events.Record, jobID string) string {
	for _, r := range rs {
		if r.Event == string(events.RunnerStarted) && r.JobID == jobID && runnerRE.MatchString(r.Runner) {
			return r.Runner
		}
	}
	return ""
}

// runnerRE is a name that can be a VM name. The name goes in a command
// that the user can run.
var runnerRE = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)

// serviceNames lists the Cloud Run services of the lines.
func serviceNames(es []gcpdoctor.LogEntry) string {
	var out []string
	for _, e := range es {
		if s := e.Resource.Labels.ServiceName; s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return textcut.Printable(strings.Join(out, ", "))
}

// lineText is the message of a controller line, with the reason of a
// refusal (for example "webhook: job refused") or of an event. The reason
// of an event is a fixed word that can also be in its name: job.failure
// with the reason job.
func lineText(e gcpdoctor.LogEntry) string {
	t := e.Text()
	if r, ok := e.JSONPayload["reason"].(string); ok && r != "" && (e.JSONPayload["event"] != nil && !strings.HasSuffix(t, ": "+r) || !strings.Contains(t, r)) {
		t += ": " + r
	}
	return t
}

// quoteNum returns a number for a log filter, or a quoted string.
// jobIDClause is ` OR jsonPayload.job_id="ID"` for a numeric job ID, else
// "". The events write the job as job_id (a string); other controller
// lines write it as job.
func jobIDClause(id string) string {
	if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 {
		return ""
	}
	return fmt.Sprintf(" OR jsonPayload.job_id=%q", id)
}

func quoteNum(s string) string {
	if _, err := strconv.ParseInt(s, 10, 64); err == nil {
		return s
	}
	return strconv.Quote(s)
}

// doctorParallel is the number of doctor checks that run at the same time.
// A check is a few API calls of about 0.3 to 1 s each. The checks that read
// the logs share the read quota (logpace.go), so this number does not change it.
const doctorParallel = 24
