// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/firstjob"
	"github.com/jobvm/cli/internal/vendortel"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// stdin is the input for the questions of "jobvm init". Tests replace it.
var stdin io.Reader = os.Stdin

// initOpts are the answers of "jobvm init".
type initOpts struct {
	Provider string
	Env      string // the env of the install; empty is the default env
	envSet   bool   // --env is on the command line
	Dir      string
	Yes      bool
	Force    bool
	NoDoctor bool

	// gcp: write the production settings of
	// terraform/examples/production in place of the knobs.
	Production bool

	// gcp
	Project, Region, Name string
	ControllerImage       string
	ModuleSource          string
	TokenSecret           string
	IaC                   string // terraform or tofu: the binary in the next steps

	// gcp: the install settings of the quota plan (module variables
	// max_vms, egress and disk_default_gb; 0 and "": the module default).
	// MaxVMs starts at defaultMaxVMs (decision B4); 0 is no cap.
	MaxVMs       int
	maxVMsSet    bool // --max-vms is on the command line
	maxVMsFlag   int  // the value of --max-vms, before --fit-quotas
	MaxVCPUs     int  // --max-vcpus (module max_vcpus); 0 is no cap
	maxVCPUsSet  bool // --max-vcpus is on the command line
	Egress       string
	DiskGB       int
	FitQuotas    bool // set the settings that fit the quotas of the project
	FitNAT       bool // --fit-quotas=nat: Cloud NAT when the addresses are the limit
	NoEnableAPIs bool

	// gcp: the remote state (a gcs backend in main.tf). "": local state.
	StateBucket       string
	CreateStateBucket bool   // create the bucket (after a yes in a terminal)
	StateProject      string // the project that owns the bucket; "": Project

	in      *bufio.Reader // the answers in a terminal; nil with --yes
	install bool          // jobvm install runs, not jobvm init
	stateOK bool          // the state bucket exists (checked or created)

	// Results of the checks, for the next steps.
	apisCmd    string          // the command that turns on the APIs; "": all on
	quotaShort bool            // the quotas hold fewer jobs than the planned peak
	fitDefault bool            // jobvm install turned --fit-quotas on: it never stops the install
	fitted     bool            // --fit-quotas changed the settings
	egressSet  bool            // the user gave --egress: --fit-quotas keeps it
	image      imageState      // the controller image (pre.gcp.controller-image)
	notLiteral map[string]bool // the settings that main.tf sets with an expression

	// all providers
	Owner string
	Auth  string // app or token

	// homelab
	AppID        string
	AppKeyFile   string
	InstanceType string // virtual-machine or container
}

var (
	reProject = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	reRegion  = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	// reImage is a container image reference:
	// [HOST[:PORT]/]PATH[:TAG][@sha256:DIGEST] (audit findings A-03, A-05).
	reImage = regexp.MustCompile(`^[a-zA-Z0-9.-]+(:[0-9]+)?(/[a-z0-9._-]+)*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[0-9a-f]{64})?$`)
	// reSecretName is a Secret Manager secret ID.
	reSecretName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
	reOwner      = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	reName       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,18}$`) // provider.InstallMaxLen
)

// gcpNameProjectMax is the length limit of the install name and the
// project ID together. The artifacts bucket name is
// "<name>-artifacts-<project>-<6 hex>", and a bucket name without dots
// has 63 characters at most. The Terraform module has the same rules
// (variable "name", and a precondition of the artifacts bucket).
const gcpNameProjectMax = 45

// checkGCPName checks the install name for GCP. The service account ID
// "<name>-controller" has 30 characters at most, so the name has 19
// characters at most (provider.InstallMaxLen).
func checkGCPName(name, project string) error {
	if !reName.MatchString(name) {
		return fmt.Errorf("--name %q: want a lower case letter first, then lower case letters, digits and -, at most %d characters", name, provider.InstallMaxLen)
	}
	if n := len(name) + len(project); n > gcpNameProjectMax {
		return fmt.Errorf("--name %q: the name and the project ID have %d characters together, the limit is %d (the bucket %s-artifacts-%s-XXXXXX); use a shorter name", name, n, gcpNameProjectMax, name, project)
	}
	return nil
}

// homelabPreview is the status line of the home-lab provider (operator
// decision 2026-11-26: preview, not in the launch scope).
var homelabPreview = docsurl.Links("Preview: the home-lab provider is not in the launch scope, and the Incus runner image is not released yet (docs/homelab.md).")

// licenseEnforced tells jobvm init that new installs apply degraded mode
// without a license (the Terraform default of license_enforce). Then
// jobvm init prints licenseTrialText.
//
// TODO(license-live): set it to true when the license server and Stripe
// are live (operator decision 2026-11-26), together with the default of
// license_enforce in terraform/license.tf and license.EnforceDefault in
// controller/internal/license. Check the URL and the trial terms of
// licenseTrialText at the same time.
const licenseEnforced = false

// licenseTrialText tells a new customer how to get a license before the
// first-install grace ends (docs/license.md, "New installs").
var licenseTrialText = docsurl.Links("License: the install runs 14 days without a license ID. Then it runs at most 2 runners at the same time; no job is refused. " +
	"Get a license ID at https://jobvm.dev/pricing, set license_id in main.tf (or JOBVM_LICENSE_ID in jobvm.env) and apply. See docs/license.md.")

// telemetryNotice is the vendor telemetry line of jobvm init: what is
// sent, where, and the exact setting that turns it off (operator decision
// 2026-11-26: the telemetry stays opt-out, and init says so).
func telemetryNotice(provider string) string {
	off := "set vendor_telemetry = false in main.tf"
	if provider == "homelab" {
		off = "set JOBVM_VENDOR_TELEMETRY=false in jobvm.env"
	}
	return "Vendor telemetry: on (opt-out). Once a day the controller sends one summary with " + vendortel.What +
		" to license.jobvm.dev. To turn it off, " + off + ". See " + docsurl.URL("docs/telemetry.md") + "."
}

// licenseNotice returns the license line of jobvm init, or "" when new
// installs do not apply degraded mode.
func licenseNotice(enforced bool) string {
	if !enforced {
		return ""
	}
	return licenseTrialText
}

var initUsage = docsurl.Links(`jobvm init: write a minimal install and check it

The default path asks for the required values only. The written files
list the most used optional settings as commented "knobs" with their
defaults. All Terraform variables: docs/knobs.md. The home-lab env file
lists all its settings.

Providers: gcp (Google Cloud), homelab (Incus on one Linux host; preview),
aws (planned).

  jobvm init                                  # questions on the terminal
  jobvm init --yes --provider gcp --project P --region R --owner ORG
  jobvm init --yes --provider gcp --project P --owner ORG --production
  jobvm init --yes --provider homelab --owner ORG --auth token

Flags:
`)

func initCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(out)
	var o initOpts
	fs.StringVar(&o.Provider, "provider", "", "gcp, homelab (preview); aws is planned")
	fs.StringVar(&o.Dir, "dir", "jobvm-install", "folder for the files")
	fs.BoolVar(&o.Yes, "yes", false, "ask nothing: take the flags and the defaults (for CI and AI agents)")
	fs.BoolVar(&o.Force, "force", false, "overwrite files that exist")
	fs.BoolVar(&o.NoDoctor, "no-doctor", false, "call no Google API: no module source check, API enable, install check, quota pre-check or preflight")
	fs.BoolVar(&o.Production, "production", false, productionUsage)
	fs.StringVar(&o.Env, "env", "", envUsage)
	fs.StringVar(&o.Project, "project", firstEnv("JOBVM_PROJECT"), "gcp: the Google Cloud project ID")
	fs.StringVar(&o.Region, "region", firstEnv("JOBVM_REGION"), "gcp: the region (default us-central1)")
	fs.StringVar(&o.Name, "name", "jobvm", "gcp: the install name (prefix of all resources)")
	fs.StringVar(&o.ControllerImage, "controller-image", "", "gcp: the controller image (a release CLI: none, the module pins ghcr.io/jobvm/controller@DIGEST; a dev CLI: REGION-docker.pkg.dev/PROJECT/jobvm/controller:latest)")
	fs.StringVar(&o.ModuleSource, "module-source", "", "gcp: the Terraform module source (default: the JobVM git repository at this version)")
	fs.StringVar(&o.IaC, "iac", "", "gcp: terraform or tofu (OpenTofu), the tool in the next steps (default: the first on PATH, terraform first)")
	fs.IntVar(&o.MaxVMs, "max-vms", defaultMaxVMs, maxVMsUsage)
	fs.IntVar(&o.MaxVCPUs, "max-vcpus", 0, maxVCPUsUsage)
	fs.StringVar(&o.Egress, "egress", "", egressUsage)
	fs.IntVar(&o.DiskGB, "disk-gb", 0, "gcp: the boot disk GB of a job without disk= (module disk_default_gb; 0: 75 GB)")
	fs.Var(fitQuotasFlag{&o}, "fit-quotas", docsurl.Links("gcp: read the quotas and set max_vms and disk_default_gb to values that fit them; the runner VMs keep their external IPs (a first run in a new project; docs/quotas.md). --fit-quotas=nat: Cloud NAT when the IP addresses are the limit"))
	fs.BoolVar(&o.NoEnableAPIs, "no-enable-apis", false, "gcp: do not turn on the APIs of the install (jobvm init turns them on by default; it is free)")
	fs.StringVar(&o.StateBucket, "state-bucket", "", "gcp: keep the Terraform state in this GCS bucket (a gcs backend with the prefix jobvm/PROJECT/NAME); recommended for production. Default: local state")
	fs.StringVar(&o.StateProject, "state-project", "", "gcp: the project that owns the --state-bucket bucket, when it is not --project. jobvm refuses a bucket of another project")
	fs.BoolVar(&o.CreateStateBucket, "create-state-bucket", false, "gcp: create the --state-bucket bucket when it does not exist (versioning on, no public access); in a terminal, jobvm init asks first")
	fs.StringVar(&o.TokenSecret, "token-secret", "", "gcp, --auth token: the Secret Manager secret with the token (default NAME-github-token)")
	fs.StringVar(&o.Owner, "owner", "", "the GitHub organization or user that uses the runners")
	fs.StringVar(&o.Auth, "auth", "", "app (a GitHub App, recommended) or token (a personal token, development only)")
	fs.StringVar(&o.AppID, "app-id", "", "homelab, --auth app: the GitHub App ID")
	fs.StringVar(&o.AppKeyFile, "app-key-file", "/etc/jobvm/github-app.pem", "homelab, --auth app: the App private key file")
	fs.StringVar(&o.InstanceType, "instance-type", "virtual-machine", "homelab: virtual-machine (KVM) or container")
	if err := parseFlags(fs, args, out, initUsage); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	o.maxVMsSet = set["max-vms"]
	if !o.Yes {
		o.in = bufio.NewReader(stdin)
		if err := ask(ctx, &o, set, o.in, out); err != nil {
			return 2, err
		}
	}
	if err := o.complete(); err != nil {
		return 2, err
	}
	if o.Provider == "gcp" {
		if err := o.checkNoMainTF(); err != nil {
			return 2, err
		}
		if err := o.gcpChecks(ctx, out); err != nil {
			return 2, err
		}
	}
	files, err := o.render()
	if err != nil {
		return 2, err
	}
	if err := writeFiles(o.Dir, files, o.Force); err != nil {
		return 2, err
	}
	fmt.Fprintf(out, "jobvm init: wrote %s for %s\n", o.Dir, o.Provider)
	if o.Provider == "homelab" {
		fmt.Fprintln(out, homelabPreview)
	}
	for _, f := range files {
		fmt.Fprintf(out, "  %s\n", filepath.Join(o.Dir, f.Name))
	}
	if o.StateBucket != "" {
		fmt.Fprintf(out, "Terraform state: gs://%s/%s (gcs backend)\n", o.StateBucket, o.statePrefix())
	}
	fmt.Fprintln(out, "\n"+telemetryNotice(o.Provider))
	if s := licenseNotice(licenseEnforced); s != "" {
		fmt.Fprintln(out, "\n"+s)
	}
	fmt.Fprintln(out, "\nNext steps:")
	for i, s := range o.nextSteps() {
		fmt.Fprintf(out, "%d. %s\n", i+1, s)
	}
	if o.NoDoctor {
		return 0, nil
	}
	fmt.Fprintln(out, "\nPreflight (read-only):")
	return initDoctor(ctx, append(o.doctorArgs("preflight"), "--dir", o.Dir), out)
}

// complete fills the defaults and checks the values.
func (o *initOpts) complete() error {
	switch o.Provider {
	case "":
		return errors.New("--provider is required with --yes (gcp or homelab)")
	case "aws":
		return errors.New(docsurl.Links("provider aws is planned and not available yet; see docs/ai/aws.md"))
	case "gcp", "homelab":
	default:
		return fmt.Errorf("unknown provider %q (gcp or homelab; aws is planned)", o.Provider)
	}
	o.Env = strings.ToLower(strings.TrimSpace(o.Env))
	if err := gcpdoctor.CheckEnvName(o.Env); err != nil {
		return err
	}
	if o.Auth == "" {
		o.Auth = "app"
	}
	if o.Auth != "app" && o.Auth != "token" {
		return fmt.Errorf("--auth %q: want app or token", o.Auth)
	}
	if o.Owner == "" {
		return errors.New("--owner is required: the GitHub organization or user that uses the runners")
	}
	if !reOwner.MatchString(o.Owner) {
		return fmt.Errorf("--owner %q: want a GitHub organization or user name", o.Owner)
	}
	if o.Production && o.Provider != "gcp" {
		return fmt.Errorf("--production is for gcp only; provider %s has no production example", o.Provider)
	}
	if o.Provider == "homelab" {
		if o.InstanceType != "virtual-machine" && o.InstanceType != "container" {
			return fmt.Errorf("--instance-type %q: want virtual-machine or container", o.InstanceType)
		}
		if o.Auth == "app" && o.AppID != "" && !regexp.MustCompile(`^[0-9]+$`).MatchString(o.AppID) {
			return fmt.Errorf("--app-id %q: want a number", o.AppID)
		}
		// The value goes into a line of jobvm.env: a control character
		// could add a setting (audit finding A-04).
		if o.Auth == "app" && (!strings.HasPrefix(o.AppKeyFile, "/") || hasControl(o.AppKeyFile)) {
			return fmt.Errorf("--app-key-file %q: want an absolute path with no control characters", o.AppKeyFile)
		}
		return nil
	}
	if o.Region == "" {
		o.Region = "us-central1"
	}
	if o.Project == "" {
		return errors.New("--project is required: the Google Cloud project ID (or set JOBVM_PROJECT)")
	}
	if !reProject.MatchString(o.Project) {
		return errProjectID("--project", o.Project)
	}
	if !reRegion.MatchString(o.Region) {
		return fmt.Errorf("--region %q: want a region such as us-central1", o.Region)
	}
	if err := checkGCPName(o.Name, o.Project); err != nil {
		return err
	}
	if o.MaxVMs < 0 {
		return fmt.Errorf("--max-vms %d: want 0 (no cap) or more", o.MaxVMs)
	}
	if o.MaxVCPUs < 0 {
		return fmt.Errorf("--max-vcpus %d: want 0 (no cap) or more", o.MaxVCPUs)
	}
	if o.DiskGB != 0 && (o.DiskGB < 10 || o.DiskGB > 65536) {
		return fmt.Errorf("--disk-gb %d: want 0 (75 GB) or 10 to 65536", o.DiskGB)
	}
	o.egressSet = o.Egress != ""
	if o.Egress != "" && !slices.Contains(egressModes, o.Egress) {
		return fmt.Errorf("--egress %q: want one of %s", o.Egress, strings.Join(egressModes, ", "))
	}
	if err := o.checkStateBucket(); err != nil {
		return err
	}
	if o.FitQuotas && o.NoDoctor {
		return errors.New("--fit-quotas reads the quotas of the project; do not use it with --no-doctor")
	}
	// A release CLI writes no controller_image: the module default, the
	// public image of the module release on ghcr.io, pinned by digest
	// (terraform/release.tf), applies. A dev
	// CLI has no public image, so it needs an image of the project.
	if o.ControllerImage == "" && !releaseCLI() {
		o.ControllerImage = fmt.Sprintf("%s-docker.pkg.dev/%s/jobvm/controller:latest", o.Region, o.Project)
	}
	if o.ControllerImage != "" {
		if err := checkImageRef("--controller-image", o.ControllerImage); err != nil {
			return err
		}
	}
	if o.ModuleSource == "" {
		o.ModuleSource = defaultModuleSource(version)
	}
	if o.Auth == "token" && o.TokenSecret == "" {
		o.TokenSecret = o.Name + "-github-token"
	}
	if o.TokenSecret != "" && !reSecretName.MatchString(o.TokenSecret) {
		return fmt.Errorf("--token-secret %q: want a Secret Manager secret ID (letters, digits, - and _)", o.TokenSecret)
	}
	switch o.IaC {
	case "":
		o.IaC = defaultIaC()
	case "terraform", "tofu":
	default:
		return fmt.Errorf("--iac %q: want terraform or tofu", o.IaC)
	}
	return nil
}

// lookPath finds a binary on PATH. Tests replace it.
var lookPath = exec.LookPath

// defaultIaC is terraform when it is on PATH, else tofu when it is on
// PATH, else terraform. The module works with both (the release process notes).
func defaultIaC() string {
	if b, ok := iacOnPath(); ok {
		return b
	}
	return "terraform"
}

// iacOnPath is the first of terraform and tofu on PATH (decision B18 in
// docs/decisions-2026-11-29.md: terraform first). ok is false when
// neither is on PATH.
func iacOnPath() (bin string, ok bool) {
	for _, b := range []string{"terraform", "tofu"} {
		if _, err := lookPath(b); err == nil {
			return b, true
		}
	}
	return "", false
}

// ask asks for the values that no flag set. Enter takes the default.
func ask(ctx context.Context, o *initOpts, set map[string]bool, in *bufio.Reader, out io.Writer) error {
	q := func(prompt, def string) (string, error) {
		if def != "" {
			fmt.Fprintf(out, "%s [%s]: ", prompt, def)
		} else {
			fmt.Fprintf(out, "%s: ", prompt)
		}
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			if err == io.EOF {
				return "", errors.New("no input; use --yes with flags for a run without a terminal")
			}
			return "", err
		}
		if v := strings.TrimSpace(line); v != "" {
			return v, nil
		}
		return def, nil
	}
	var err error
	if !set["provider"] {
		fmt.Fprintln(out, "Providers: gcp (Google Cloud), homelab (Incus on one Linux host; preview), aws (planned)")
		if o.Provider, err = q("Provider", "gcp"); err != nil {
			return err
		}
	}
	if o.Provider == "gcp" {
		if !set["project"] && o.Project == "" {
			def := gcloudValue(ctx, "project")
			if o.Project, err = q("Google Cloud project ID", def); err != nil {
				return err
			}
		}
		if !set["region"] && o.Region == "" {
			if o.Region, err = q("Region", "us-central1"); err != nil {
				return err
			}
		}
	}
	if !set["owner"] {
		if o.Owner, err = q("GitHub owner (organization or user) of the repositories", ""); err != nil {
			return err
		}
	}
	if !set["auth"] {
		fmt.Fprintln(out, "GitHub auth: app = a GitHub App (recommended; the setup page creates it), token = a personal token (development only)")
		if o.Auth, err = q("GitHub auth", "app"); err != nil {
			return err
		}
	}
	if o.Provider == "homelab" && o.Auth == "app" && !set["app-id"] {
		if o.AppID, err = q("GitHub App ID (empty: fill it in later)", ""); err != nil {
			return err
		}
	}
	return nil
}

// fitQuotasFlag is --fit-quotas. It is a bool flag that also takes the
// value nat: --fit-quotas keeps the external IPs (max_vms at the address
// limit), --fit-quotas=nat moves the runner VMs to Cloud NAT when the
// addresses are the limit. Cloud NAT can add up to about 30 s to a VM start (us-central1, measured 2026-11-30) and
// has a cost, so it is never the default (operator decision 2026-11-26).
type fitQuotasFlag struct{ o *initOpts }

func (f fitQuotasFlag) IsBoolFlag() bool { return true }

func (f fitQuotasFlag) String() string {
	switch {
	case f.o == nil || !f.o.FitQuotas:
		return "false"
	case f.o.FitNAT:
		return "nat"
	}
	return "true"
}

func (f fitQuotasFlag) Set(v string) error {
	switch v {
	case "true", "1", "external_ip":
		f.o.FitQuotas, f.o.FitNAT = true, false
	case "nat":
		f.o.FitQuotas, f.o.FitNAT = true, true
	case "false", "0":
		f.o.FitQuotas, f.o.FitNAT = false, false
	default:
		return fmt.Errorf("want no value (keep the external IPs) or nat (Cloud NAT), got %q", v)
	}
	return nil
}

// egressModes are the values of the module variable egress.
var egressModes = []string{"external_ip", "nat", "managed_proxy", "self_nat", "proxy", "existing"}

// initAPI makes the API client of the install check. Tests replace it.
var initAPI = func(ctx context.Context, project string) (gcpdoctor.API, error) {
	return gcpdoctor.NewHTTPAPI(ctx, project)
}

// initDoctor runs the preflight at the end of jobvm init. Tests replace it.
var initDoctor = doctor

// checkInstalls runs the check pre.gcp.installs before jobvm init writes
// a file. It refuses a second install with the env of another install in
// the project. When the check cannot run, init goes on: the preflight at
// the end and "jobvm doctor --stage preflight" run it again.
func (o *initOpts) checkInstalls(ctx context.Context, api gcpdoctor.API, out io.Writer) error {
	p := &gcpdoctor.Preflight{API: api, Project: o.Project, Region: o.Region, Name: o.Name, Params: map[string]string{"env": o.Env}}
	for _, c := range p.Checks() {
		if c.ID != "pre.gcp.installs" {
			continue
		}
		r := c.Run(ctx)
		switch r.Status {
		case provider.Fail:
			return fmt.Errorf("refused: %s. Fix: %s", r.Reason, r.Fix)
		case provider.Pass:
		default:
			fmt.Fprintf(out, "install check: %s: %s\n", r.Status, r.Reason)
		}
	}
	return nil
}

// releaseCLI reports a release build of the CLI (not "dev").
func releaseCLI() bool { return version != "" && version != "dev" }

// The default module sources of jobvm init (the release process notes,
// "Launch checklist: the module source").
const (
	// releaseModuleRepo is the public module repository. Each release has
	// the tag vMAJOR.MINOR.PATCH (scripts/module-release.sh). The module
	// is at the root of the repository.
	releaseModuleRepo = "git::https://github.com/jobvm/terraform-google-jobvm.git"
	// publicDevModuleSource is the module of a dev CLI outside the JobVM
	// source repository (for example a build from the jobvm/cli mirror
	// without a release tag): the public module repository at the branch
	// main. scripts/module-release.sh moves main to the newest release.
	publicDevModuleSource = releaseModuleRepo + "?ref=main"
)

// devModuleSource is the module of a dev CLI from the JobVM source
// repository. devsource.go sets it. That file is only in the source
// repository (scripts/cli-release.sh leaves it out of the jobvm/cli
// mirror), so devModuleSource is empty in the mirror.
var devModuleSource string

// defaultModuleSource is the module source of a CLI of version v: the
// public module repository at the tag vVERSION for a release CLI. A dev
// CLI ("" or "dev") gets devModuleSource when it is set (a build from the
// source repository), else the public module repository at main.
func defaultModuleSource(v string) string {
	if v == "" || v == "dev" {
		if devModuleSource != "" {
			return devModuleSource
		}
		return publicDevModuleSource
	}
	return releaseModuleRepo + "?ref=v" + strings.TrimPrefix(v, "v")
}

// bundleStep is the next step for the cache bundle. A release install
// gets the bundles from the release (release_base_url): the controller
// copies them at start. A dev install needs an upload.
func (o *initOpts) bundleStep() string {
	v := releaseVersion()
	upload := "JOBVM_VERSION=" + v + " cache/build-bundle.sh out gs://$(" + o.IaC + " -chdir=" + core.ShellQuote(o.Dir) + " output -raw artifacts_bucket)/jobvm-cache/" + v
	if !releaseCLI() {
		return "Upload the cache bundle: " + upload
	}
	return "No bundle upload: at start, the controller copies the cache and collector bundles of " + v +
		" from the public release (release_base_url) into the artifacts bucket. A VM that starts before the copy ends has no cache in its first job." +
		" If doctor --stage deployed still says that a bundle is missing after some minutes, copy it from the release by hand: " + docsurl.Links("docs/ai/gcp.md, step 5")
}

// gcloudValue reads a gcloud config value for a default. Tests replace it.
var gcloudValue = func(ctx context.Context, key string) string {
	b, err := exec.CommandContext(ctx, "gcloud", "config", "get-value", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// doctorArgs returns the "jobvm doctor" arguments for a stage.
func (o *initOpts) doctorArgs(stage string) []string {
	if o.Provider == "homelab" {
		return []string{"--provider", "homelab", "--env-file", filepath.Join(o.Dir, "jobvm.env"), "--stage", stage}
	}
	a := []string{"--provider", "gcp", "--project", o.Project, "--region", o.Region}
	if o.Name != "jobvm" {
		a = append(a, "--name", o.Name)
	}
	if o.Env != "" && stage == "preflight" {
		a = append(a, "--env", o.Env)
	}
	a = append(a, "--stage", stage)
	if stage == "preflight" {
		if o.ControllerImage != "" {
			a = append(a, "--controller-image", o.ControllerImage)
		}
		a = append(a, o.planArgs()...)
	}
	return a
}

func (o *initOpts) doctorCmd(stage string, extra ...string) string {
	return "jobvm doctor " + strings.Join(append(o.doctorArgs(stage), extra...), " ")
}

// nextSteps are the commands after init, in order.
func (o *initOpts) nextSteps() []string {
	repo := "--repo " + o.Owner + "/REPO"
	if o.Provider == "homelab" {
		s := []string{
			"Review " + filepath.Join(o.Dir, "jobvm.env") + ". Keep it mode 0600. Turn knobs on by removing the \"# \" in front.",
		}
		if o.Auth == "app" {
			s = append(s, docsurl.Links("Create the GitHub App by hand (docs/homelab.md, step 4) and save its key as ")+core.ShellQuote(o.AppKeyFile)+". Never paste the key into chat.")
		} else {
			s = append(s, "Append the token without showing it: cd "+core.ShellQuote(o.Dir)+" && (umask 077; printf 'GITHUB_TOKEN=%s\\n' \"$(gh auth token)\" >> jobvm.env)")
		}
		return append(s,
			docsurl.Links("Runner image: the Incus runner image is not released yet. For a stock image (slow start, no cache), set JOBVM_IMAGE_X64=images:ubuntu/24.04/cloud in jobvm.env (docs/homelab.md, \"Image\")."),
			o.doctorCmd("preflight"),
			"Make the state folder that the compose file mounts and the doctor reads: sudo install -d -o 65532 -g 65532 -m 0700 /var/lib/jobvm",
			"Start the controller with the public image: docker pull ghcr.io/jobvm/controller:v"+releaseVersion()+" && docker tag ghcr.io/jobvm/controller:v"+releaseVersion()+" jobvm-controller:homelab && cd "+core.ShellQuote(o.Dir)+" && INCUS_ADMIN_GID=$(getent group incus-admin | cut -d: -f3) docker compose up -d",
			"sudo \"$(command -v jobvm)\" "+strings.TrimPrefix(o.doctorCmd("deployed"), "jobvm ")+" (only root and uid 65532 can read /var/lib/jobvm)",
			o.doctorCmd("github", repo),
			"Run a workflow with runs-on: "+o.runsOn()+", then: "+o.doctorCmd("first-job", repo),
		)
	}
	var s []string
	if o.apisCmd != "" {
		s = append(s, "Turn on the APIs of the install (jobvm init did not): "+o.apisCmd+"; wait 1 minute")
	}
	if o.Auth == "token" {
		s = append(s, fmt.Sprintf("Store the token without showing it: gh auth token | gcloud secrets create %s --data-file=- --project=%s", core.ShellQuote(o.TokenSecret), core.ShellQuote(o.Project)))
	}
	if o.ControllerImage != "" && o.image != imageExists {
		s = append(s, o.imageStep())
	}
	s = append(s, o.doctorCmd("preflight"))
	if o.quotaShort {
		s = append(s, "Ask Google for more quota now; a review takes minutes to days and runs while you go on: "+o.quotaCmd("--dry-run")+
			" (Google checks the requests, nothing changes), then: "+o.quotaCmd("--send", "--email", "YOU@example.com"))
	}
	if o.StateBucket != "" && !o.stateOK {
		s = append(s, "Create the state bucket when it does not exist (versioning on, no public access): "+o.stateBucketCreateCmd())
	}
	if o.Production {
		s = append(s, productionStep)
	}
	if name, _ := egressValue(o.Egress); name != "" {
		s = append(s, fmt.Sprintf("Set %s in %s (egress = %q needs it)", name, core.ShellQuote(filepath.Join(o.Dir, "main.tf")), o.Egress))
	}
	// Each command has -chdir, not "cd DIR": the later steps name the
	// folder too, and they must work in the same shell.
	iac := o.IaC + " -chdir=" + core.ShellQuote(o.Dir)
	s = append(s,
		iac+" init && "+iac+" plan -out tfplan. Read the plan, then: "+iac+" apply tfplan",
		o.doctorCmd("deployed", "--tf", core.ShellQuote(o.Dir)),
		o.bundleStep(),
	)
	if o.Auth == "app" {
		s = append(s, "Open the setup page: "+iac+" output -raw setup_url in a browser within 24 h of the apply. The page selects the owner from allowed_owners. Create the App, then install it on the repositories (private repositories: the install refuses public ones by default).")
	} else {
		s = append(s, "Add a repository webhook: URL from "+iac+" output -raw webhook_url, event Workflow jobs, secret from the webhook_secret_id secret.")
	}
	return append(s,
		o.doctorCmd("github", repo),
		"Run a workflow with runs-on: "+o.runsOn()+", then: "+o.doctorCmd("first-job", repo),
	)
}

// runsOn is the label of the first job. An install with an env other than
// the default needs the label part env=ENV: a job without it goes to the
// install with the default env.
func (o *initOpts) runsOn() string {
	return firstjob.Label(o.Env)
}

// imageState is what the read-only check pre.gcp.controller-image found
// about the controller image of a dev install.
type imageState int

const (
	imageUnknown imageState = iota // not checked, or the check could not run
	imageExists                    // the tag is in the repository
	imageNoTag                     // the repository exists; the tag is not pushed
	imageNoRepo                    // the repository does not exist
)

// imageStateOf reads the result of pre.gcp.controller-image.
func imageStateOf(status provider.Status, fix string) imageState {
	switch {
	case status == provider.Pass:
		return imageExists
	case status != provider.Fail:
		return imageUnknown
	case strings.Contains(fix, "repositories create"):
		return imageNoRepo
	case strings.Contains(fix, "docker push"):
		return imageNoTag
	}
	return imageUnknown
}

// checkImage runs the read-only check pre.gcp.controller-image. The
// next steps then have the build step only when the image is missing.
func (o *initOpts) checkImage(ctx context.Context, api gcpdoctor.API, out io.Writer) {
	if o.ControllerImage == "" {
		return
	}
	p := &gcpdoctor.Preflight{API: api, Project: o.Project, Region: o.Region, Name: o.Name, Params: map[string]string{"controller-image": o.ControllerImage}}
	for _, c := range p.Checks() {
		if c.ID != "pre.gcp.controller-image" {
			continue
		}
		r := c.Run(ctx)
		o.image = imageStateOf(r.Status, r.Fix)
		if o.image == imageExists {
			fmt.Fprintf(out, "controller image: %s exists; no build step\n", o.ControllerImage)
		}
	}
}

// imageStep is the step that builds and pushes the controller image of
// a dev install (a controller_image line in main.tf). The step has the
// repository create command only when the repository does not exist,
// or when no check ran.
func (o *initOpts) imageStep() string {
	// The repository is where the image path says
	// (LOCATION-docker.pkg.dev/PROJECT/REPO/IMAGE), not always in the
	// region and project of the install.
	repoName, loc, proj := "jobvm", o.Region, o.Project
	if parts := strings.Split(o.ControllerImage, "/"); len(parts) >= 4 {
		repoName = parts[2]
		if l, ok := strings.CutSuffix(parts[0], "-docker.pkg.dev"); ok && l != "" {
			loc, proj = l, parts[1]
		}
	}
	q := core.ShellQuote
	create := fmt.Sprintf("gcloud artifacts repositories create %s --repository-format=docker --location=%s --project=%s",
		q(repoName), q(loc), q(proj))
	build := fmt.Sprintf("docker build --build-arg JOBVM_VERSION=%s -t %s controller/ && docker push %s",
		q(releaseVersion()), q(o.ControllerImage), q(o.ControllerImage))
	switch o.image {
	case imageNoRepo:
		return "Build and push the controller image (from the JobVM source): " + create + "; " + build
	case imageNoTag:
		return "Build and push the controller image (from the JobVM source; the repository " + repoName + " exists): " + build
	}
	return "Build and push the controller image (from the JobVM source) when it is not in the registry (the check pre.gcp.controller-image tells). When the repository " +
		repoName + " does not exist, first: " + create + ". Then: " + build
}

type genFile struct {
	Name string
	Mode os.FileMode
	Body string
}

func (o *initOpts) render() ([]genFile, error) {
	if o.Provider == "homelab" {
		return []genFile{
			{"jobvm.env", 0o600, homelabEnv(o)},
			{"docker-compose.yml", 0o644, homelabCompose},
			{".gitignore", 0o644, "jobvm.env\n*.pem\n"},
		}, nil
	}
	return []genFile{
		{"main.tf", 0o644, gcpMainTF(o, moduleKnobs)},
		{".gitignore", 0o644, ".terraform/\n*.tfstate\n*.tfstate.*\ntfplan\n"},
	}, nil
}

// writeFiles writes the files into dir. It does not follow a symlink
// (audit finding A-02): it refuses a folder or a file that is a
// symlink, and it writes each file to a new temporary file in dir
// (O_EXCL) and renames that file over the name.
func writeFiles(dir string, files []genFile, force bool) error {
	if fi, err := os.Lstat(dir); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; give a real folder", dir)
	}
	for _, f := range files {
		p := filepath.Join(dir, f.Name)
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; remove it first", p)
		}
		if !force {
			return fmt.Errorf("%s exists; use --force to overwrite", p)
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
	}
	// The folder gets terraform.tfstate and tfplan, with the setup token
	// and the webhook secret: only the owner can read it (F-12 of
	// the security review of 2026-11-27).
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if fi, err := os.Lstat(dir); err != nil {
		return err
	} else if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%s is not a real folder", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	for _, f := range files {
		if err := writeFileNoFollow(filepath.Join(dir, f.Name), []byte(f.Body), f.Mode); err != nil {
			return err
		}
	}
	return nil
}

// writeFileNoFollow writes b to a new temporary file next to p, sets
// the mode on the open file, and renames it to p. A rename replaces a
// symlink at p; it does not write its target.
func writeFileNoFollow(p string, b []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, p); err != nil {
		return err
	}
	ok = true
	return nil
}

// hasControl reports whether s has a control character, for example a
// new line.
func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) })
}

// checkImageRef returns an error when s is not a container image
// reference. A flag value goes into main.tf and into shell commands of
// the next steps, so it must hold no quote, space or "${".
func checkImageRef(flagName, s string) error {
	if !reImage.MatchString(s) {
		return fmt.Errorf("%s %q: want an image reference such as REGION-docker.pkg.dev/PROJECT/jobvm/controller:TAG", flagName, s)
	}
	return nil
}

// hcl returns s as an HCL string literal. "${" and "%{" become "$${"
// and "%%{", so a flag value stays a literal and is not a template (F-13
// of the security review of 2026-11-27).
func hcl(s string) string {
	q := fmt.Sprintf("%q", s)
	return strings.NewReplacer("${", "$${", "%{", "%%{").Replace(q)
}

// gcpOutputs are the non-sensitive module outputs that the root module
// of jobvm init passes on. The docs read these with "terraform output".
// An output of a feature that is off has the value null.
// TestInitOutputs checks this list against the module and the docs.
var gcpOutputs = []string{
	"webhook_url",
	"webhook_secret_id",
	"artifacts_bucket",
	"runner_service_account",
	"console_url",
	"egress_ips",
	"proxy_url",
	"docker_layer_cache_repo",
}

// mainTFKnobs are the knobs in the main.tf of jobvm init, in this order:
// the settings that a first install changes most. docs/knobs.md lists all
// variables. TestKnobsInMainTF keeps the list at 10 to 15 names.
var mainTFKnobs = []string{
	"zones",
	"runner_scope",
	"allowed_public_repos",
	"image_x64",
	"egress",
	"disk_default_gb",
	"max_vms",
	"spend_limit_monthly_usd",
	"enable_cache",
	"default_isolation",
	"runson_labels",
	"enable_ssh_label",
	"license_id",
}

// gcpMainTF writes the Terraform root for GCP.
func gcpMainTF(o *initOpts, knobs []Knob) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	w("# JobVM install, written by `jobvm init` (%s).\n", version)
	w("#\n")
	if o.Production {
		w("# The module block sets the required values and the recommended\n")
		w("# production settings (%s).\n", docsurl.URL("docs/golden-setup.md"))
		w("# A line with \"# \" in front needs a value that only you know: remove\n")
		w("# the \"# \" and set the value. The other module\n")
	} else {
		w("# The module block sets the required values. The knobs below are the\n")
		w("# settings that a first install changes most. To turn a knob on, remove\n")
		w("# the \"# \" in front of its line and change the value. The other module\n")
	}
	w("# variables, with their defaults: %s (or\n", docsurl.URL("docs/knobs.md"))
	w("# the variable blocks of the module after %s init). Then run\n", o.IaC)
	w("# %s plan, read the plan, and run %s apply.\n\n", o.IaC, o.IaC)
	w("terraform {\n  required_version = \">= 1.9\"\n  required_providers {\n")
	w("    google = {\n      source  = \"hashicorp/google\"\n      version = \">= 7.0, < 8.0\"\n    }\n  }\n")
	if o.StateBucket != "" {
		w("\n  # The state is in a GCS bucket (jobvm init --state-bucket). The state\n")
		w("  # holds secrets: give only the operators of the install access to it.\n")
		w("  backend \"gcs\" {\n    bucket = %s\n    prefix = %s\n  }\n", hcl(o.StateBucket), hcl(o.statePrefix()))
	} else {
		w("\n  # The state is local (terraform.tfstate in this folder). It holds\n")
		w("  # secrets. For production, keep it in a GCS bucket: jobvm init\n")
		w("  # --state-bucket (%s).\n", docsurl.URL("docs/cli.md"))
	}
	w("}\n\n")
	w("provider \"google\" {\n  project = %s\n  region  = %s\n}\n\n", hcl(o.Project), hcl(o.Region))
	w("module \"jobvm\" {\n  source = %s\n\n", hcl(o.ModuleSource))
	// The width of the names, as terraform fmt aligns them.
	kw := len("allowed_owners")
	if o.ControllerImage != "" {
		kw = len("controller_image")
	}
	w("  %-*s = %s\n", kw, "project_id", hcl(o.Project))
	w("  %-*s = %s\n", kw, "region", hcl(o.Region))
	if o.ControllerImage != "" {
		w("  %-*s = %s\n", kw, "controller_image", hcl(o.ControllerImage))
	}
	w("  %-*s = [%s]\n", kw, "allowed_owners", hcl(o.Owner))
	set := map[string]bool{"project_id": true, "region": true, "controller_image": true, "allowed_owners": true}
	if o.Name != "jobvm" {
		w("  %-*s = %s\n", kw, "name", hcl(o.Name))
		set["name"] = true
	}
	if o.Env != "" {
		w("  %-*s = %s\n", kw, "env", hcl(o.Env))
		set["env"] = true
	}
	if o.ControllerImage == "" {
		w("\n  # controller_image is not set: the module uses the public JobVM image\n")
		w("  # (ghcr.io, pinned by digest; release.tf of the module). Set it to use your image.\n")
	}
	w("\n  # The JobVM cache is off for an organization. To turn it on, read\n  # %s\n", orgCacheURL)
	if o.MaxVMs > 0 || o.MaxVCPUs > 0 || o.Egress != "" || o.DiskGB > 0 {
		switch {
		case o.fitted:
			w("\n  # jobvm init --fit-quotas: these values fit the quotas of the project.\n")
			w("  # Raise them after Google grants more quota (%s).\n", docsurl.URL("docs/quotas.md"))
		case o.MaxVMs > 0 && !o.maxVMsSet:
			w("\n  # max_vms: the fleet cap of jobvm init (default %d). A job over the\n", defaultMaxVMs)
			w("  # cap waits in the queue. Raise it for larger bursts; 0 is no cap.\n")
		default:
			w("\n")
		}
	}
	if o.MaxVMs > 0 {
		w("  max_vms          = %d\n", o.MaxVMs)
		set["max_vms"] = true
	}
	if o.MaxVCPUs > 0 {
		w("  max_vcpus        = %d\n", o.MaxVCPUs)
		set["max_vcpus"] = true
	}
	if o.Egress != "" {
		w("  egress           = %s\n", hcl(o.Egress))
		set["egress"] = true
		if name, example := egressValue(o.Egress); name != "" {
			w("\n  # This egress needs your value: remove the \"# \" and set it.\n")
			w("  # %s = %s\n", name, hcl(example))
		}
	}
	if o.DiskGB > 0 {
		w("  disk_default_gb  = %d\n", o.DiskGB)
		set["disk_default_gb"] = true
	}
	if o.Auth == "token" {
		w("\n  # Development only: a personal token in Secret Manager. The module\n")
		w("  # does not create the secret; jobvm init prints the command.\n")
		w("  github_auth = { secret_id = %s }\n", hcl(o.TokenSecret))
		set["github_auth"] = true
	}
	w("\n  # Vendor telemetry (opt-out): once a day the controller sends one summary\n")
	w("  # with counts, VM start times and one random install ID to\n")
	w("  # license.jobvm.dev (%s). false: no telemetry.\n", docsurl.URL("docs/telemetry.md"))
	w("  vendor_telemetry = true\n")
	set["vendor_telemetry"] = true
	if o.Production {
		lines := productionLines(o.Project, o.Owner, set)
		if o.Name != "jobvm" {
			// A dataset ID is unique in the project: each install has its own.
			lines = strings.Replace(lines, `"jobvm_billing"`, hcl(strings.ReplaceAll(o.Name, "-", "_")+"_billing"), 1)
		}
		w("\n%s", lines)
	} else {
		w("\n  # --- Knobs: start here (%s) ---\n\n", docsurl.URL("docs/knobs.md#start-here"))
		for _, l := range knobLines(knobs, mainTFKnobs, set, "  ") {
			w("%s\n", l)
		}
	}
	w("}\n\n")
	for i, out := range gcpOutputs {
		if i > 0 {
			w("\n")
		}
		w("output %s {\n  value = module.jobvm.%s\n}\n", hcl(out), out)
	}
	if o.Auth == "app" {
		w("\n# Open this page once to create the GitHub App. It holds the setup token:\n")
		w("# do not paste it into chat or tickets.\n")
		w("output \"setup_url\" {\n  value     = module.jobvm.setup_url\n  sensitive = true\n}\n")
	}
	return b.String()
}

// homelabKnob is one optional setting of the home-lab env file.
type homelabKnob struct{ Name, Default, Description string }

// homelabKnobs are the optional settings (docs/homelab.md, Configuration).
// TestHomelabKnobsMatchDocs checks this list against the docs table.
var homelabKnobs = []homelabKnob{
	{"JOBVM_LISTEN", "127.0.0.1:8080", "HTTP address (/webhook, /status). Put a tunnel in front of /webhook only."},
	{"JOBVM_JOURNAL", "/var/lib/jobvm/tasks.jsonl", "The queue journal."},
	{"JOBVM_STATE_DIR", "/var/lib/jobvm/state", "Small controller state (spot flip rule, job counts). Default: state next to the journal."},
	{"JOBVM_JOB_LIMIT_MONTHLY", "0", "Soft job limit per UTC month. It only warns at 80% and 100%; it never blocks a job. 0: no limit set."},
	{"JOBVM_LICENSE_ID", "", docsurl.Links("Your JobVM license ID. The daily lease refresh sends it (docs/license.md).")},
	{"JOBVM_LICENSE_REFRESH", "true", "false: no lease refresh (air-gapped); use jobvm license install FILE."},
	{"JOBVM_LICENSE_SERVER_URL", "https://license.jobvm.dev/v1/lease", "The lease refresh endpoint."},
	{"JOBVM_VENDOR_TELEMETRY", "true", docsurl.Links("Once a day one summary with counts, VM start times and one random install ID to license.jobvm.dev (docs/telemetry.md). false: no telemetry.")},
	{"JOBVM_QUEUE_WORKERS", "4", "Tasks in parallel."},
	{"JOBVM_JANITOR_INTERVAL", "1m", "Janitor and maximum-run-time check."},
	{"JOBVM_IDLE_LIMIT", "15m", "Delete a runner that has no busy runner after this time."},
	{"JOBVM_GITHUB_HOST", "github.com", "The GitHub host: github.com, a GHES host name (ghe.example.com) or SUBDOMAIN.ghe.com. Host name only, no https://."},
	{"JOBVM_RUNNER_SCOPE", "repo", "repo: one registration per repository. org: organization runners. auto: organization runners for an organization, repository runners for a personal account."},
	{"JOBVM_ALLOWED_PUBLIC_REPOS", "", "Public repositories (owner/name, comma list) that may use the runners. Empty: none. Fork pull requests stay refused."},
	{"JOBVM_RUNNER_VERSION", "2.338.2", "The actions/runner version."},
	{"JOBVM_DEFAULT_ISOLATION", "standard", "standard or strict (no sudo, no Docker for the runner user)."},
	{"JOBVM_ISOLATION_LOCK", "false", "true: a job label cannot ask for less isolation than JOBVM_DEFAULT_ISOLATION."},
	{"JOBVM_STRICT_EGRESS", "open", "open, or allowlist: strict jobs reach only GitHub, the registry mirrors and JOBVM_STRICT_EGRESS_ALLOW."},
	{"JOBVM_STRICT_EGRESS_ALLOW", "", "More hosts for strict_egress = allowlist (comma list: host, *.domain, host:port)."},
	{"JOBVM_CACHE_BIND_WRITE_REF", "true", docsurl.Links("true: the cache of a VM writes only to the ref of its job (docs/security.md).")},
	{"JOBVM_VM_ZRAM", "auto", "zram swap in the VM: auto (8 GiB RAM or less), on, off or a percent of RAM."},
	{"JOBVM_WEBHOOK_SECRET", "", "Webhook intake through a tunnel. Without it, /webhook answers 401."},
	{"JOBVM_HTTP_PROXY", "", "An HTTP proxy for the runners."},
	{"JOBVM_INCUS_SOCKET", "/var/lib/incus/unix.socket", "The local Incus daemon."},
	{"JOBVM_INCUS_URL", "", "A remote Incus daemon over HTTPS (with _CLIENT_CERT, _CLIENT_KEY, _SERVER_CERT)."},
	{"JOBVM_INCUS_CLIENT_CERT", "", "Remote daemon: the client certificate file."},
	{"JOBVM_INCUS_CLIENT_KEY", "", "Remote daemon: the client key file."},
	{"JOBVM_INCUS_SERVER_CERT", "", "Remote daemon: the server certificate file."},
	{"JOBVM_INCUS_PROFILES", "default", "Incus profiles, comma-separated."},
	{"JOBVM_INCUS_STORAGE_POOL", "", "Set it to size the root disk from the disk label."},
	{"JOBVM_INCUS_EPHEMERAL", "false", "true: Incus deletes a machine when it stops."},
	{"JOBVM_INCUS_CONFIG", "", "Extra instance config, k=v,k=v (for example limits.cpu.allowance=80%)."},
	{"JOBVM_INCUS_TARGETS", "local", "Cluster members to try, in order."},
	{"JOBVM_IMAGE_X64", "jobvm-runner", "The x64 image alias."},
	{"JOBVM_IMAGE_ARM64", "jobvm-runner-arm64", "The arm64 image alias."},
	{"JOBVM_MAX_INSTANCES", "4", "Runners at the same time; 0 is no limit."},
	{"JOBVM_MAX_CPU", "0", "Sum of vCPUs over all runners; 0 is no limit."},
	{"JOBVM_MAX_MEMORY_GB", "0", "Sum of memory over all runners; 0 is no limit."},
	{"JOBVM_CACHE_BACKEND", "", "s3 or fs. Empty: no cache."},
	{"JOBVM_CACHE_BUCKET", "", "s3: the bucket."},
	{"JOBVM_CACHE_S3_ENDPOINT", "", "s3: the endpoint, for example http://192.168.1.10:3900."},
	{"JOBVM_CACHE_S3_REGION", "", "s3: the region (garage for Garage)."},
	{"JOBVM_CACHE_S3_PATH_STYLE", "true", "s3: path-style URLs."},
	{"JOBVM_CACHE_S3_ACCESS_KEY", "", "s3: the access key ID."},
	{"JOBVM_CACHE_S3_SECRET_KEY_FILE", "", "s3: a file with the secret key."},
	{"JOBVM_CACHE_DIR", "", "fs: a host directory that each runner mounts."},
	{"JOBVM_CACHE_PREFIX", "actions-cache", "The object name prefix."},
}

func homelabEnv(o *initOpts) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	w("# JobVM home-lab settings, written by `jobvm init` (%s).\n", version)
	w("# Keep this file mode 0600. Put secrets in files (*_FILE), not here.\n")
	w("# The knobs below are optional; remove the \"# \" to set one. See %s.\n\n", docsurl.URL("docs/homelab.md"))
	w("JOBVM_PROVIDER=homelab\n")
	w("JOBVM_ALLOWED_OWNERS=%s\n", o.Owner)
	w("JOBVM_INCUS_PROJECT=jobvm\n")
	w("JOBVM_INCUS_TYPE=%s\n", o.InstanceType)
	if o.Env != "" {
		w("JOBVM_ENV=%s\n", o.Env)
	}
	if o.Auth == "app" {
		id := o.AppID
		if id == "" {
			w("# Set the App ID after you create the App (%s, step 4).\n", docsurl.URL("docs/homelab.md"))
		}
		w("GITHUB_APP_ID=%s\n", id)
		w("GITHUB_APP_PRIVATE_KEY_FILE=%s\n", o.AppKeyFile)
	} else {
		w("# Development only: a personal token. jobvm init does not write it.\n")
		w("# Append it without showing it (see the jobvm init output):\n")
		w("#   (umask 077; printf 'GITHUB_TOKEN=%%s\\n' \"$(gh auth token)\" >> jobvm.env)\n")
	}
	w("\n# --- Knobs --------------------------------------------------------------\n\n")
	for _, k := range homelabKnobs {
		w("# %s\n# %s=%s\n\n", docsurl.Links(k.Description), k.Name, k.Default)
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// homelabCompose runs the controller image next to the env file. The
// image is the public controller image, tagged jobvm-controller:homelab.
var homelabCompose = docsurl.Links(`# JobVM controller for a home lab. Written by jobvm init.
#
#   docker pull ghcr.io/jobvm/controller:vX.Y.Z   # X.Y.Z: jobvm version
#   docker tag ghcr.io/jobvm/controller:vX.Y.Z jobvm-controller:homelab
#   sudo install -d -o 65532 -g 65532 -m 0700 /var/lib/jobvm
#   INCUS_ADMIN_GID=$(getent group incus-admin | cut -d: -f3) docker compose up -d
#
# The key and token files are mounted read-only. The controller keeps its
# journal and state in the host folder /var/lib/jobvm (owner uid 65532).
# jobvm doctor reads the state there. See docs/homelab.md.

services:
  controller:
    image: jobvm-controller:homelab
    restart: unless-stopped
    env_file: jobvm.env
    environment:
      JOBVM_LISTEN: 0.0.0.0:8080
      JOBVM_INCUS_SOCKET: /var/lib/incus/unix.socket
    group_add:
      - "${INCUS_ADMIN_GID:?set INCUS_ADMIN_GID to the gid of the incus-admin group}"
    volumes:
      - /var/lib/incus/unix.socket:/var/lib/incus/unix.socket
      - /etc/jobvm:/etc/jobvm:ro
      - /var/lib/jobvm:/var/lib/jobvm
    ports:
      - "127.0.0.1:8080:8080"
    read_only: true
    security_opt:
      - no-new-privileges:true
    cap_drop:
      - ALL
`)

// releaseVersion is the JobVM release of a new install: the CLI version,
// or for a dev CLI the jobvm_version default of the module. The bundles
// go to the folder of this version (docs/upgrade.md).
func releaseVersion() string {
	if version != "" && version != "dev" {
		return version
	}
	for _, k := range moduleKnobs {
		if k.Name == "jobvm_version" {
			if v, err := strconv.Unquote(k.Default); err == nil && v != "" {
				return v
			}
		}
	}
	return "dev"
}
