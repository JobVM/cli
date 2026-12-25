// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// "jobvm apply": plan and apply a change of main.tf with the plan checks
// and the question of jobvm install. It is for a folder that people
// changed, so it checks more than jobvm install: which install the folder
// has, its version, and each change outside of the JobVM module.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	jobvmversion "github.com/jobvm/cli/internal/version"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

const applySteps = 4

const applyUsage = `jobvm apply: plan and apply a change of main.tf

  jobvm apply [--dir D] [--project P] [--region R] [--name NAME]
              [--iac terraform|tofu] [--allow-downgrade]
              [--approve-apply=FINGERPRINT] [--json]

Edit main.tf in the install folder, then run jobvm apply. For a new
install, use jobvm install.

The steps: 1. check the folder and the installed version, 2. init and
plan, 3. apply, 4. wait for the controller. The command writes no file of
yours.

A main.tf is code: init and plan run its providers and its external
programs before the question. Do not run the command in a folder that you
did not write and did not read.

The apply always asks, and the answer is the word yes. There is no --yes.
Without a terminal, or with --json, the command stops with exit code 3
and gives the fingerprint of the plan. Read the plan, then give
--approve-apply=FINGERPRINT: it applies only a plan with the same changes
and values.

The command stops when the plan destroys, replaces or forgets a resource
outside of the JobVM module, also with --approve-apply. It stops when the
Terraform state does not have the controller of this install.

Exit codes: 0 done or no changes, 1 a stop with a FAIL or a step for you,
2 an error, 3 the stop before the apply (the plan needs your approval).

Flags:
`

// applier has the values of jobvm apply that jobvm install does not have.
type applier struct {
	planPath  string // the saved plan of this run, absolute
	approved  string // the value of --approve-apply
	downgrade bool   // --allow-downgrade
	root      tfRoot
}

// Tests replace it.
var applyHTTP = &http.Client{Timeout: 15 * time.Second}

var reFingerprint = regexp.MustCompile(`^[0-9a-f]{64}$`)

func applyCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	i := &installer{o: &initOpts{}, out: out, ap: &applier{}}
	if wantsJSON(args) {
		i.out, i.json = scrubWriter{installStderr}, true
		return jsonRun(ctx, i, args, out)
	}
	code, err := i.applyMain(ctx, args)
	if errors.Is(err, flag.ErrHelp) {
		return 0, nil
	}
	return code, err
}

// applyMain reads the flags and runs the steps. -h gives flag.ErrHelp.
func (i *installer) applyMain(ctx context.Context, args []string) (int, error) {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	fs.SetOutput(i.out)
	o := &initOpts{Provider: "gcp", Auth: "app"}
	i.o, i.flags, i.run = o, fs, installRunner
	fs.StringVar(&o.Dir, "dir", installDir, "the folder with the main.tf of the install")
	fs.StringVar(&o.Project, "project", "", "the Google Cloud project ID; another value than in main.tf is an error")
	fs.StringVar(&o.Region, "region", "", "the region; another value than in main.tf is an error")
	fs.StringVar(&o.Name, "name", "", "the install name; another value than in main.tf is an error")
	fs.StringVar(&o.IaC, "iac", "", "terraform or tofu (OpenTofu) (default: tofu for a folder with an OpenTofu lock file, else the first on PATH, terraform first)")
	fs.StringVar(&i.ap.approved, "approve-apply", "", "apply the plan with this `FINGERPRINT` without a question (from an earlier run; read that plan first)")
	fs.BoolVar(&i.ap.downgrade, "allow-downgrade", false, "allow a module version lower than the installed version (a rollback)")
	fs.Bool("json", false, "print one JSON object on stdout at the end, and the text on stderr (for scripts and AI agents)")
	if err := parseFlags(fs, args, i.out, applyUsage); err != nil {
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	fs.Visit(func(f *flag.Flag) { i.approve = i.approve || f.Name == "approve-apply" })
	if i.approve && !reFingerprint.MatchString(i.ap.approved) {
		return 2, errors.New("--approve-apply: want the fingerprint of a plan (64 characters). A run of jobvm apply without the flag prints it")
	}
	root, err := readRoot(o.Dir)
	if err != nil {
		return 2, err
	}
	i.ap.root = root
	if err := i.takeRoot(); err != nil {
		return 2, err
	}
	if o.IaC == "" {
		if o.IaC, err = applyIaC(o.Dir); err != nil {
			return 2, err
		}
	}
	if o.IaC != "terraform" && o.IaC != "tofu" {
		return 2, fmt.Errorf("--iac %q: want terraform or tofu", o.IaC)
	}
	if err := checkIaCVersion(ctx, o.IaC); err != nil {
		return 2, err
	}
	o.in, i.ready = bufio.NewReader(stdin), true
	return i.finish(i.applySteps(ctx))
}

// applyIaC is the tool of the folder: a state of OpenTofu stays with
// OpenTofu.
func applyIaC(dir string) (string, error) {
	b, _ := os.ReadFile(filepath.Join(dir, ".terraform.lock.hcl"))
	if bytes.Contains(b, []byte(`"registry.opentofu.org/`)) {
		if _, err := lookPath("tofu"); err != nil {
			return "", errors.New("the lock file of the folder is of OpenTofu, and tofu is not on PATH. Install it, or give --iac terraform")
		}
		return "tofu", nil
	}
	return installIaC()
}

func (i *installer) applySteps(ctx context.Context) error {
	o := i.o
	// The plan holds secret values: a signal must not end the command before
	// it deletes the plan. Terraform gets no kill (runIaC).
	ctx, stop := stopSignals(ctx)
	defer stop()

	// 1. All that init must not run without: which install this is.
	i.step("check", "check the folder and the installed version")
	i.sayRoot()
	i.creds = i.resolveCreds(ctx)
	api, err := initAPI(ctx, o.Project)
	if err != nil {
		return fmt.Errorf("cannot call the Google APIs: %w", err)
	}
	if err := i.checkVersion(ctx, api); err != nil {
		return err
	}

	// 2. init, the state, and the plan.
	i.step("plan", o.IaC+" init and plan")
	if err := i.newPlanFile(); err != nil {
		return err
	}
	defer i.removePlan() // --approve-apply plans again: no later run needs the file
	err = i.initTool(ctx)
	if ctx.Err() != nil {
		return errSignal
	}
	if err != nil {
		return fmt.Errorf("%w. After a change of the module version, %s can need: %s -chdir=%s init -upgrade", err, o.IaC, o.IaC, core.ShellQuote(o.Dir))
	}
	if err := i.checkModules(); err != nil {
		return err
	}
	if err := i.checkState(ctx); err != nil {
		return err
	}
	changes, err := i.makePlan(ctx, api)
	if ctx.Err() != nil {
		return errSignal
	}
	if err != nil {
		return err
	}
	if !changes {
		i.say("nothing to do: the plan has no changes. To check the install: %s", o.doctorCmd("deployed"))
		return nil
	}

	// 3. The apply.
	i.step("apply", o.IaC+" apply")
	if err := i.apply(ctx); err != nil {
		return err
	}
	// 4. The controller.
	i.step("wait", "wait for the controller (doctor --stage deployed)")
	return i.wait(ctx)
}

// asks tells if the command asks for the apply at a terminal.
func (i *installer) asks() bool { return !i.json && !i.approve && atTerminal() }

// approveApply gives nil when the user approved this plan.
func (i *installer) approveApply(ctx context.Context) error {
	o, show := i.o, i.showPlanCmd()
	if i.approve {
		if i.planSum == "" || i.lastSum != i.planSum {
			return errApproval{"the plan is not the plan of --approve-apply. Its fingerprint is " + i.planSum + ". Read the summary above (or " + show + "), then give --approve-apply=FINGERPRINT with that value"}
		}
		i.say("--approve-apply: the fingerprint is correct; no question")
		return nil
	}
	if i.asks() {
		fmt.Fprintf(i.out, "  Apply this plan to %s in %s? Type yes: ", o.Name, o.Project)
		line, err := i.readAnswer(ctx)
		if err != nil {
			return err
		}
		if strings.TrimSpace(line) == "yes" {
			return nil
		}
		fmt.Fprintln(i.out)
	}
	i.say("the fingerprint of the plan: %s", i.planSum)
	return errApproval{"the plan is not applied, and its file is deleted. Read the plan (" + show + "), then answer yes at a terminal, or give --approve-apply=FINGERPRINT"}
}

// applyCommand is the jobvm apply command of this run. approve adds the
// fingerprint of the plan.
func (i *installer) applyCommand(approve, asJSON bool) string {
	a := []string{"jobvm apply --dir", core.ShellQuote(i.o.Dir)}
	i.flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "project", "region", "name", "iac":
			a = append(a, "--"+f.Name, core.ShellQuote(f.Value.String()))
		case "allow-downgrade":
			if i.ap.downgrade {
				a = append(a, "--allow-downgrade")
			}
		}
	})
	if asJSON {
		a = append(a, "--json")
	}
	if approve {
		a = append(a, "--approve-apply="+i.planSum)
	}
	return strings.Join(a, " ")
}

// tfModule is a module block at the top level of the folder.
type tfModule struct{ Name, Source, Version string }

// tfRoot is what the .tf files of a folder say. Source and Version keep the
// text of an expression.
type tfRoot struct {
	Block   string // the top level of the module "jobvm" block of main.tf
	Backend string
	Modules []tfModule
}

var (
	reTFModuleAny = regexp.MustCompile(`^[ \t]*module[ \t]+"?([^\s"{]+)"?[ \t]*\{`)
	reTFTerraform = regexp.MustCompile(`^[ \t]*terraform[ \t]*\{`)
	reTFBackend   = regexp.MustCompile(`(?m)^[ \t]*(?:backend[ \t]+"?([^\s"{]+)"?|(cloud))[ \t]*\{([^{}]*)`)
	reTFOwners    = regexp.MustCompile(`(?m)^\s*allowed_owners\s*=\s*\[([^\]]*)\]`)
)

// tfBlocksOf calls f for each block at the top level of a file whose header
// matches re, with the submatches and the text after the opening brace.
func tfBlocksOf(text string, re *regexp.Regexp, f func(m []string, body string)) {
	depth := 0
	for i := 0; i < len(text); {
		if depth == 0 && (i == 0 || text[i-1] == '\n') {
			if m := re.FindStringSubmatch(text[i:]); m != nil {
				f(m, text[i+len(m[0]):])
			}
		}
		n, _ := hclTokenLen(text[i:])
		if n == 1 {
			switch text[i] {
			case '{', '[', '(':
				depth++
			case '}', ']', ')':
				depth = max(depth-1, 0)
			}
		}
		i += n
	}
}

// hclCode returns the text of a block body up to its closing brace,
// without the comments and the heredocs.
func hclCode(s string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); {
		n, skip := hclTokenLen(s[i:])
		if n == 1 {
			switch s[i] {
			case '{', '[', '(':
				depth++
			case '}', ']', ')':
				if depth--; depth < 0 {
					return b.String()
				}
			}
		}
		if !skip {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// attrText is the value of an attribute, or its expression.
func attrText(block, name string) string {
	a := tfAttrOf(block, name)
	switch {
	case !a.Set:
		return ""
	case a.Literal:
		return a.Value
	}
	return "(an expression)"
}

// readRoot reads the folder of jobvm apply. It refuses each file that can
// change a block in a way that this reader does not see.
func readRoot(dir string) (tfRoot, error) {
	r := tfRoot{Backend: "a local file in the folder"}
	es, err := os.ReadDir(dir)
	if err != nil {
		return r, fmt.Errorf("--dir: %w. For a new install: jobvm install", err)
	}
	found := false
	for _, e := range es {
		n := e.Name()
		if strings.HasPrefix(n, ".") {
			continue
		}
		if strings.HasSuffix(n, ".tf.json") || strings.HasSuffix(n, ".tofu") || strings.HasSuffix(n, ".tofu.json") || n == "override.tf" || strings.HasSuffix(n, "_override.tf") {
			return r, fmt.Errorf("%s: jobvm apply does not read this type of file, so it cannot show what the folder does. Apply the change with Terraform or OpenTofu yourself", filepath.Join(dir, n))
		}
		if !strings.HasSuffix(n, ".tf") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return r, err
		}
		text := string(b)
		if n == "main.tf" {
			found = true
			r.Block = moduleBlock(text)
		}
		tfBlocksOf(text, reTFModuleAny, func(m []string, body string) {
			block := topLevelHCL(body)
			r.Modules = append(r.Modules, tfModule{m[1], attrText(block, "source"), attrText(block, "version")})
		})
		tfBlocksOf(text, reTFTerraform, func(_ []string, body string) {
			if m := reTFBackend.FindStringSubmatch(hclCode(body)); m != nil {
				r.Backend = m[1] + m[2]
				for _, k := range []string{"bucket", "prefix", "path"} {
					if v := attrText(m[3], k); v != "" {
						r.Backend += " " + k + "=" + v
					}
				}
			}
		})
	}
	if !found {
		return r, fmt.Errorf("%s has no main.tf. Give the --dir of the install. For a new install: jobvm install", dir)
	}
	if r.Block == "" {
		return r, fmt.Errorf("%s has no module \"jobvm\" block, so it is not the folder of an install", filepath.Join(dir, "main.tf"))
	}
	slices.SortFunc(r.Modules, func(a, b tfModule) int { return strings.Compare(a.Name, b.Name) })
	return r, nil
}

// takeRoot takes the project, the region and the name from main.tf. A flag
// must agree with it. An expression needs the flag.
func (i *installer) takeRoot() error {
	o, main := i.o, filepath.Join(i.o.Dir, "main.tf")
	for _, f := range []struct {
		flag, attr, def string
		dst             *string
	}{{"project", "project_id", "", &o.Project}, {"region", "region", "us-central1", &o.Region}, {"name", "name", "jobvm", &o.Name}} {
		a := tfAttrOf(i.ap.root.Block, f.attr)
		have := a.Value
		if !a.Set {
			have = f.def
		}
		switch {
		case a.Set && !a.Literal:
			if *f.dst == "" {
				return fmt.Errorf("%s sets %s with an expression, so jobvm apply does not know the install. Give --%s with the value", main, f.attr, f.flag)
			}
		case have == "":
			return fmt.Errorf("%s has no %s", main, f.attr)
		case *f.dst != "" && *f.dst != have:
			return fmt.Errorf("%s is of another install: it has %s %q, and the command has --%s %s. Give the --dir of the install, or leave out --%s", main, f.flag, have, f.flag, *f.dst, f.flag)
		default:
			*f.dst = have
		}
	}
	if !reProject.MatchString(o.Project) {
		return errProjectID("project_id", o.Project)
	}
	if !reRegion.MatchString(o.Region) {
		return fmt.Errorf("the region %q: want a region such as us-central1", o.Region)
	}
	return checkGCPName(o.Name, o.Project)
}

// sayRoot prints what the folder is, before init runs code of it.
func (i *installer) sayRoot() {
	o := i.o
	dir := o.Dir
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	owners := "set by an expression"
	if b, err := os.ReadFile(filepath.Join(o.Dir, "main.tf")); err == nil {
		if m := reTFOwners.FindStringSubmatch(string(b)); m != nil {
			owners = strings.Join(strings.Fields(strings.ReplaceAll(m[1], `"`, "")), " ")
		}
	}
	i.say("folder: %s", dir)
	i.say("install: %s in %s/%s, GitHub owners: %s", o.Name, o.Project, o.Region, owners)
	i.say("state: %s", i.ap.root.Backend)
	for _, m := range i.ap.root.Modules {
		v := ""
		if m.Version != "" {
			v = ", version " + m.Version
		}
		i.say("module %q: %s%s", m.Name, m.Source, v)
	}
}

// moduleVersion is the JobVM version of main.tf. "": not known.
func (r tfRoot) moduleVersion() string {
	v := tfAttrOf(r.Block, "version").Value
	if s := tfAttrOf(r.Block, "source"); s.Literal {
		if _, ref, ok := parseGitSource(s.Value); ok {
			v = ref
		}
	}
	v = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "=")), "v")
	if _, err := jobvmversion.Parse(v); err != nil {
		return ""
	}
	return v
}

// newInstallHint is for a folder with no install.
const newInstallHint = "For a new install: jobvm install"

// checkVersion runs the checks of jobvm upgrade when the module version is
// not the installed version: a changed source is an upgrade or a downgrade.
func (i *installer) checkVersion(ctx context.Context, api gcpdoctor.API) error {
	o := i.o
	f := gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: o.Name, Project: o.Project, Region: o.Region})
	c := common{provider: "gcp", project: o.Project, region: o.Region, name: o.Name}
	if f.Service == nil {
		return fmt.Errorf("%w. %s", noService(f, c), newInstallHint)
	}
	have := gcpdoctor.ReadVersions(ctx, applyHTTP, f).Release()
	want := i.ap.root.moduleVersion()
	if want == "" {
		if releaseCLI() {
			return refuse("for the user: set a release version in the module source of main.tf (?ref=vVERSION), or "+o.byHand(),
				"the module \"jobvm\" has no release version (source and version of main.tf), so jobvm apply cannot check if this is an upgrade or a downgrade. To go on without this check, %s", o.byHand())
		}
		i.say("CAUTION: the module version is not known; this development build of the CLI does not check for a downgrade")
		return nil
	}
	if have == "" {
		i.say("the module version is %s; the installed version is not known", want)
	} else {
		i.say("installed version: %s, module version: %s", have, want)
	}
	if v := tfAttrOf(i.ap.root.Block, "jobvm_version"); v.Literal && v.Value != "" && !jobvmversion.Same(v.Value, want) {
		return refuse("for the user: set jobvm_version in main.tf to the version of the module source, or run jobvm upgrade --dir "+core.ShellQuote(o.Dir)+" --to VERSION",
			"main.tf has jobvm_version = %q and the module version %s. The two must be the same", v.Value, want)
	}
	if have != "" && jobvmversion.Same(have, want) {
		return nil
	}
	var b bytes.Buffer
	code, err := runUpgrade(ctx, api, applyHTTP, upgradeOpts{c: c, To: want, DryRun: true, Dir: o.Dir, AllowDowngrade: i.ap.downgrade, Changelog: changelog}, &b)
	if err != nil {
		return err
	}
	i.say("this is a change of the version. The checks of jobvm upgrade:")
	for _, l := range strings.Split(b.String(), "\n") {
		if m := reUpgradeCheck.FindStringSubmatch(l); m != nil {
			i.say("  %s", m[1])
		}
	}
	cmd := "jobvm upgrade --dry-run --to " + want + " --dir " + core.ShellQuote(o.Dir)
	if code != 0 {
		return errStop{"the version check has BLOCK lines (above). For the release notes and the steps: " + cmd}
	}
	i.say("the release notes: %s", cmd)
	return nil
}

// reUpgradeCheck is a check line of writeUpgrade. The release notes have a
// larger indent.
var reUpgradeCheck = regexp.MustCompile(`^  ((?:BLOCK|WARN) .*)$`)

// planPrefix is the start of the folder of a saved plan.
const planPrefix = "jobvm-plan-"

// dataDir is the .terraform folder of the install.
func (i *installer) dataDir() string {
	d := os.Getenv("TF_DATA_DIR")
	if d == "" {
		d = ".terraform"
	}
	if !filepath.IsAbs(d) {
		d = filepath.Join(i.o.Dir, d)
	}
	return d
}

// newPlanFile makes a private folder for the plan of this run: a plan holds
// secret values, and two runs must not use the same file. The command
// deletes the folder when it ends. After a kill (SIGKILL) the folder stays,
// and a run that starts 1 hour later or more deletes it.
func (i *installer) newPlanFile() error {
	base := i.dataDir()
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	i.removeOldPlans(time.Hour)
	d, err := os.MkdirTemp(base, planPrefix) // mode 0700
	if err != nil {
		return err
	}
	if d, err = filepath.Abs(d); err != nil {
		return err
	}
	i.ap.planPath = filepath.Join(d, "tfplan")
	return nil
}

// removeOldPlans deletes the plan folders that are older than age.
func (i *installer) removeOldPlans(age time.Duration) {
	old, _ := filepath.Glob(filepath.Join(i.dataDir(), planPrefix+"*"))
	for _, d := range old {
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() && time.Since(fi.ModTime()) >= age {
			_ = os.RemoveAll(d)
		}
	}
}

// checkModules compares the modules that init installed with the modules
// that step 1 showed, before the plan runs code of them.
func (i *installer) checkModules() error {
	var doc struct {
		Modules []struct{ Key string }
	}
	b, err := os.ReadFile(filepath.Join(i.dataDir(), "modules", "modules.json"))
	if err == nil {
		err = json.Unmarshal(b, &doc)
	}
	if err != nil {
		return fmt.Errorf("cannot read the modules that %s init installed: %w", i.o.IaC, err)
	}
	var got, want []string
	for _, m := range doc.Modules {
		if m.Key != "" && !strings.Contains(m.Key, ".") {
			got = append(got, m.Key)
		}
	}
	for _, m := range i.ap.root.Modules {
		want = append(want, m.Name)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return refuse("for the user: read all files of the folder, then "+i.o.byHand(),
			"%s init installed the modules %q, and jobvm apply read the modules %q in the folder. It cannot show what the folder does. To go on, %s", i.o.IaC, got, want, i.o.byHand())
	}
	return nil
}

// checkState stops when the state does not have the controller of this
// install: a plan would then make a new install, or change another one.
func (i *installer) checkState(ctx context.Context) error {
	o := i.o
	var js bytes.Buffer // it holds secret values; it stays in memory
	code, err := i.runIaC(ctx, &js, io.Discard, "show", "-json")
	if err != nil {
		return err
	}
	type module struct {
		Resources []struct {
			Address, Type string
			Values        map[string]any
		}
		Children []json.RawMessage `json:"child_modules"`
	}
	var doc struct {
		FormatVersion string `json:"format_version"`
		Values        *struct {
			Root json.RawMessage `json:"root_module"`
		}
	}
	if code != 0 || json.Unmarshal(js.Bytes(), &doc) != nil || doc.FormatVersion == "" {
		return fmt.Errorf("cannot read the Terraform state (%s show, exit %d). For the error: %s -chdir=%s show", o.IaC, code, o.IaC, core.ShellQuote(o.Dir))
	}
	var next []json.RawMessage
	if doc.Values != nil && len(doc.Values.Root) > 0 {
		next = append(next, doc.Values.Root)
	}
	resources, found := 0, []string(nil)
	for len(next) > 0 {
		var m module
		if err := json.Unmarshal(next[0], &m); err != nil {
			return errors.New("cannot read the resources of the Terraform state")
		}
		next = append(next[1:], m.Children...)
		resources += len(m.Resources)
		for _, r := range m.Resources {
			name, ok := strings.CutSuffix(tfStr(r.Values, "name"), "-controller")
			if !ok || r.Type != "google_cloud_run_v2_service" || !inJobVM(r.Address) {
				continue
			}
			project, region := tfStr(r.Values, "project"), tfStr(r.Values, "location")
			if name != o.Name || project != o.Project || region != o.Region {
				return refuse("for the user: find the correct folder. Do not run the same command again",
					"the Terraform state is of the install %q in %s/%s, and main.tf is of %q in %s/%s. Use the folder of the install", name, project, region, o.Name, o.Project, o.Region)
			}
			found = append(found, r.Address)
		}
	}
	switch {
	case resources == 0:
		return refuse("for the user: use the folder or the state bucket of the install. For a new install, run jobvm install",
			"the Terraform state is empty (%s), so this plan makes a complete new install. Use the folder or the state bucket of the install. %s", i.ap.root.Backend, newInstallHint)
	case len(found) == 0:
		return refuse("for the user: use the folder of the install. After a first apply that failed, run jobvm install again",
			"the Terraform state has %d resources, and no controller %s-controller. After a first apply that failed, run jobvm install again", resources, o.Name)
	}
	i.say("the state has %d resources and the controller of %s", resources, o.Name)
	return nil
}

// inJobVM tells if an address is in the module "jobvm".
func inJobVM(address string) bool {
	return strings.HasPrefix(address, "module.jobvm.") || strings.HasPrefix(address, "module.jobvm[")
}

// checkOutside names each change outside of the JobVM module, and refuses
// a plan that removes a resource there. --approve-apply does not pass it.
func (i *installer) checkOutside(p planSummary) error {
	var gone []string
	for _, c := range p.Changes {
		if inJobVM(c.Address) {
			continue
		}
		i.say("outside of the JobVM module: %s %s", strings.Join(c.Actions, ","), c.Address)
		if slices.ContainsFunc(c.Actions, func(a string) bool { return a != "create" && a != "update" }) {
			gone = append(gone, c.Address)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	slices.Sort(gone)
	return refuse("for the user: read the plan. To remove these resources on purpose, "+i.o.byHand()+". Do not run the same command again",
		"the plan destroys, replaces or forgets resources outside of the JobVM module: %s. jobvm apply does not do this. To do it on purpose, %s", strings.Join(gone, ", "), i.o.byHand())
}
