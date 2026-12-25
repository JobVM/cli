// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/provider"
)

// fakeRunner is the Terraform or OpenTofu binary in the tests. It
// records the calls and keeps a fake state.
type fakeRunner struct {
	t         *testing.T
	calls     []string
	state     []string // the resources in the state
	planExit  int      // the exit code of plan -detailed-exitcode
	showJSON  string
	applyExit int
	applyErr  string                                // the text of the failed apply
	initExit  int                                   // the exit code of init; a failed init also leaves .terraform
	envs      [][]string                            // the extra env of each call
	during    func(ctx context.Context, cmd string) // runs in each call
}

func (f *fakeRunner) Run(ctx context.Context, dir string, env []string, stdout, stderr io.Writer, name string, args ...string) (int, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	f.envs = append(f.envs, env)
	if f.during != nil {
		f.during(ctx, args[0])
	}
	switch args[0] {
	case "init":
		if err := os.MkdirAll(filepath.Join(dir, ".terraform"), 0o755); err != nil {
			return 1, err
		}
		if f.initExit != 0 {
			fmt.Fprintln(stderr, "Error: storage.NewClient() failed: dialing: google: could not find default credentials.")
			return f.initExit, nil
		}
		fmt.Fprintln(stdout, "OpenTofu has been successfully initialized!")
	case "state":
		for _, r := range f.state {
			fmt.Fprintln(stdout, r)
		}
	case "plan":
		if _, err := os.Stat(filepath.Join(dir, ".terraform")); err != nil {
			fmt.Fprintln(stderr, "Error: Inconsistent dependency lock file")
			return 1, nil
		}
		if f.planExit == 0 {
			fmt.Fprintln(stdout, "No changes. Your infrastructure matches the configuration.")
		} else {
			fmt.Fprintln(stdout, "Plan: 3 to add, 0 to change, 0 to destroy.")
		}
		if f.planExit == 2 {
			if err := os.WriteFile(filepath.Join(dir, "tfplan"), []byte("plan"), 0o600); err != nil {
				return 1, err
			}
		}
		return f.planExit, nil
	case "show":
		fmt.Fprint(stdout, f.showJSON)
	case "apply":
		if f.applyExit != 0 {
			fmt.Fprintln(stderr, cmp.Or(f.applyErr, "Error: creating Service: googleapi: Error 403"))
			return f.applyExit, nil
		}
		f.state = []string{"module.jobvm.google_cloud_run_v2_service.controller", "module.jobvm.google_storage_bucket.artifacts"}
		fmt.Fprintln(stdout, "Apply complete! Resources: 3 added, 0 changed, 0 destroyed.")
	case "output":
		f.t.Errorf("jobvm install read an output: %v", args)
		return 1, nil
	}
	return 0, nil
}

func (f *fakeRunner) count(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

const planJSON = `{"resource_changes":[
 {"address":"module.jobvm.google_cloud_run_v2_service.controller","change":{"actions":["create"]}},
 {"address":"module.jobvm.google_storage_bucket.artifacts","change":{"actions":["create"]}},
 {"address":"module.jobvm.google_service_account.controller","change":{"actions":["create"],"after":{"project":"acme-ci-123","account_id":"jobvm-controller"}}},
 {"address":"module.jobvm.data.google_project.this","change":{"actions":["read"]}}
]}`

// fakeDoctor answers "jobvm doctor --json" for each stage. deployed is a
// sequence: each call takes the next document, the last one repeats.
type fakeDoctor struct {
	stages   []string
	pre      core.Doc
	deployed []core.Doc
	n        int
}

func (f *fakeDoctor) run(_ context.Context, args []string, out io.Writer) (int, error) {
	stage := ""
	for i, a := range args {
		if a == "--stage" && i+1 < len(args) {
			stage = args[i+1]
		}
	}
	if !slices.Contains(args, "--json") {
		return 2, errors.New("no --json")
	}
	f.stages = append(f.stages, stage)
	var d core.Doc
	switch stage {
	case "preflight":
		d = f.pre
	case "deployed":
		d = f.deployed[min(f.n, len(f.deployed)-1)]
		f.n++
	default:
		return 2, fmt.Errorf("stage %s", stage)
	}
	if err := core.WriteDoc(out, d); err != nil {
		return 2, err
	}
	if !d.OK {
		return 1, nil
	}
	return 0, nil
}

func doc(checks ...core.Report) core.Doc {
	return core.NewDoc(nil, nil, checks, "")
}

func rep(id string, s provider.Status, reason string) core.Report {
	return core.Report{ID: id, Result: provider.Result{Status: s, Reason: reason, Fix: "fix " + id}}
}

// installFakes sets the fakes of jobvm install: the Google APIs of a new
// project, the binary, the doctor and the terminal input.
func installFakes(t *testing.T, input string) (*initFake, *fakeRunner, *fakeDoctor) {
	t.Helper()
	f := newInitFake(t)
	r := &fakeRunner{t: t, planExit: 2, showJSON: planJSON}
	d := &fakeDoctor{
		pre:      doc(rep("pre.gcp.apis", provider.Pass, "on"), rep("pre.gcp.billing", provider.Warn, "no budget")),
		deployed: []core.Doc{doc(rep("gcp.run", provider.Pass, "ready"), rep("gcp.run-status", provider.Pass, "200"), rep("gcp.cache", provider.Pass, "bundle"))},
	}
	oldR, oldD, oldIn, oldPolls := installRunner, installDoctor, stdin, installPolls
	t.Cleanup(func() { installRunner, installDoctor, stdin, installPolls = oldR, oldD, oldIn, oldPolls })
	oldOwner := ownerType
	t.Cleanup(func() { ownerType = oldOwner })
	ownerType = func(context.Context, github.Host, string) string { return "User" }
	installRunner, installDoctor, stdin, installPolls = r, d.run, strings.NewReader(input), 3
	// Credentials: ADC is there. The tests never read the host
	// credentials and never call gcloud.
	fakeCreds(t, true, "", errors.New("no gcloud in the tests"))
	// Only tofu: the tests below count tofu calls. TestInstallIaC
	// tests the tool choice.
	onPath(t, "tofu")
	oldV := iacVersion
	t.Cleanup(func() { iacVersion = oldV })
	iacVersion = func(context.Context, string) string { return "1.13.10" }
	return f, r, d
}

// shownPlan writes the fingerprint of planJSON into dir, as if an earlier
// run showed that plan. It returns dir.
func shownPlan(t *testing.T, dir string) string {
	t.Helper()
	p, err := parsePlan([]byte(planJSON))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, planSumFile), []byte(p.Sum()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func installArgs(dir string, extra ...string) []string {
	return append([]string{"install", "--dir", dir, "--project", "acme-ci-123", "--owner", "acme"}, extra...)
}

// A fresh install with a release CLI: all steps in order, the apply after
// --approve-apply, no build or upload step, and the setup URL command
// (never the URL).
func TestInstallFresh(t *testing.T) {
	setVersion(t, "0.2.0")
	f, r, d := installFakes(t, "")
	dir := shownPlan(t, t.TempDir())
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out)
	s := out.String()
	if code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, s)
	}
	if len(f.enabled) == 0 {
		t.Error("no API turned on")
	}
	want := []string{"tofu init", "tofu plan", "tofu show -json tfplan", "tofu apply"}
	var got []string
	for _, c := range r.calls {
		for _, w := range want {
			if strings.HasPrefix(c, w) {
				got = append(got, w)
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("calls %v, want the order %v", r.calls, want)
	}
	if !slices.Equal(d.stages, []string{"preflight", "deployed"}) {
		t.Errorf("doctor stages %v", d.stages)
	}
	if _, err := os.Stat(filepath.Join(dir, "main.tf")); err != nil {
		t.Error("no main.tf")
	}
	for _, w := range []string{
		"Step 1/8", "Step 8/8",
		"Plan: 3 to add, 0 to change, 0 to destroy",
		"tofu -chdir=" + dir + " output -raw setup_url",
		"click \"Create the GitHub App\", then \"Create GitHub App\" on GitHub",
		"one private repository (REPO)",
		"--stage github --repo acme/REPO",
		"--stage first-job",
		"WARN pre.gcp.billing",
		"Quota pre-check",
		"jobvm quota request --project acme-ci-123",
		// The quota text names the command that runs.
		"Settings that fit the quotas of the project now (to keep max_vms = 10: --fit-quotas=false):",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	for _, no := range []string{"Build and push", "Upload the cache bundle:", "https://github.com/settings/apps", "jobvm init again"} {
		if strings.Contains(s, no) {
			t.Errorf("%q in:\n%s", no, s)
		}
	}
	// The quota step prints the requests; it sends none.
	for _, c := range f.calls {
		if strings.HasPrefix(c, "POST https://cloudquotas") {
			t.Errorf("a quota request was sent: %s", c)
		}
	}
}

// The apply always asks, also with --yes. Without a terminal answer it
// stops and names --approve-apply. Only "yes" applies.
func TestInstallApplyAsks(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, tc := range []struct {
		input string
		apply bool
	}{{"", false}, {"y\n", false}, {"no\n", false}, {"yes\n", true}} {
		_, r, _ := installFakes(t, tc.input)
		var out bytes.Buffer
		code, err := run(context.Background(), installArgs(t.TempDir(), "--yes"), &out)
		if err != nil {
			t.Fatal(err)
		}
		applied := r.count("tofu apply") > 0
		if applied != tc.apply {
			t.Errorf("input %q: applied %v\n%s", tc.input, applied, out.String())
		}
		if !tc.apply {
			if code != exitApproval || !strings.Contains(out.String(), "--approve-apply") || !strings.Contains(out.String(), "for approval (exit code 3)") {
				t.Errorf("input %q: exit %d:\n%s", tc.input, code, out.String())
			}
		} else if code != 0 {
			t.Errorf("exit %d:\n%s", code, out.String())
		}
	}
}

// A second run skips the done steps: the APIs, main.tf, and after the
// apply also the preflight, the quota step and the apply (no changes).
func TestInstallResume(t *testing.T) {
	setVersion(t, "0.2.0")
	f, r, d := installFakes(t, "")
	dir := t.TempDir()
	var out bytes.Buffer
	if code, _ := run(context.Background(), installArgs(dir, "--yes"), &out); code != exitApproval {
		t.Fatalf("run 1: exit %d (want a stop at the apply):\n%s", code, out.String())
	}
	main1, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	enabled := len(f.enabled)

	// Run 2: the apply after --approve-apply. main.tf stays.
	out.Reset()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), append(main1, []byte("# my change\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out); code != 0 || err != nil {
		t.Fatalf("run 2: %d %v\n%s", code, err, out.String())
	}
	s := out.String()
	if len(f.enabled) != enabled {
		t.Error("run 2 turned on APIs again")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "main.tf")); !strings.HasSuffix(string(b), "# my change\n") {
		t.Error("run 2 changed main.tf")
	}
	// init runs on each run that gets to the plan (a .terraform folder is
	// not a sign of a complete init).
	if r.count("tofu init") != 2 {
		t.Errorf("init ran %d times, want 2", r.count("tofu init"))
	}
	for _, w := range []string{"APIs of the install are on", "main.tf exists"} {
		if !strings.Contains(s, w) {
			t.Errorf("run 2: no %q in:\n%s", w, s)
		}
	}

	// Run 3: the state has the install and the plan has no changes.
	r.planExit = 0
	d.stages = nil
	applies := r.count("tofu apply")
	out.Reset()
	if code, err := run(context.Background(), installArgs(dir, "--yes"), &out); code != 0 || err != nil {
		t.Fatalf("run 3: %d %v\n%s", code, err, out.String())
	}
	s = out.String()
	if r.count("tofu apply") != applies {
		t.Error("run 3 applied again")
	}
	if !slices.Equal(d.stages, []string{"deployed"}) {
		t.Errorf("run 3 doctor stages %v, want deployed only", d.stages)
	}
	for _, w := range []string{"no changes", "the state has 2 resources", "output -raw setup_url"} {
		if !strings.Contains(s, w) {
			t.Errorf("run 3: no %q in:\n%s", w, s)
		}
	}
	if strings.Contains(s, "Quota pre-check") {
		t.Errorf("run 3 ran the quota step:\n%s", s)
	}
}

// A dev CLI has no public image: when the image is not in the project,
// jobvm install prints the build step and stops before main.tf.
func TestInstallDevImage(t *testing.T) {
	setVersion(t, "dev")
	_, r, d := installFakes(t, "")
	d.pre = doc(rep("pre.gcp.apis", provider.Pass, "on"), rep("pre.gcp.controller-image", provider.Fail, "no image"))
	dir := t.TempDir()
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out)
	if code != 1 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	s := out.String()
	for _, w := range []string{"Build and push the controller image", "us-central1-docker.pkg.dev/acme-ci-123/jobvm/controller:latest", "run jobvm install again"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("calls %v", r.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "main.tf")); err == nil {
		t.Error("main.tf written")
	}
}

// A dev CLI after the apply: the controller is ready, but the bundle is
// not in the bucket. jobvm install prints the upload step and stops.
func TestInstallDevBundle(t *testing.T) {
	setVersion(t, "dev")
	_, _, d := installFakes(t, "")
	d.deployed = []core.Doc{
		doc(rep("gcp.run", provider.Fail, "no service")),
		doc(rep("gcp.run", provider.Pass, "ready"), rep("gcp.run-status", provider.Pass, "200"), rep("gcp.cache", provider.Fail, "no bundle")),
	}
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(shownPlan(t, t.TempDir()), "--yes", "--approve-apply"), &out)
	if code != 1 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	s := out.String()
	for _, w := range []string{"Upload the cache bundle", "cache/build-bundle.sh", "run jobvm install again"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	if strings.Contains(s, "Step 8/8") {
		t.Errorf("went on to step 8:\n%s", s)
	}
}

// A release controller that does not get ready: the wait ends and names
// the checks that fail.
func TestInstallWaitTimeout(t *testing.T) {
	setVersion(t, "0.2.0")
	_, _, d := installFakes(t, "")
	d.deployed = []core.Doc{doc(rep("gcp.run", provider.Fail, "revision not ready"))}
	var out bytes.Buffer
	code, _ := run(context.Background(), installArgs(shownPlan(t, t.TempDir()), "--yes", "--approve-apply"), &out)
	if code != 1 || !strings.Contains(out.String(), "FAIL gcp.run: revision not ready") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
	if d.n != installPolls {
		t.Errorf("%d polls, want %d", d.n, installPolls)
	}
	// The wait prints one line for each poll.
	for n := range installPolls {
		if w := fmt.Sprintf("not ready yet after %s; this is normal for some minutes. JobVM waits for: gcp.run\n", time.Duration(n)*installPoll); !strings.Contains(out.String(), w) {
			t.Errorf("no %q in:\n%s", w, out.String())
		}
	}
}

// Without --yes, each change asks one time. A "no" stops with nothing
// changed; "y" to each change and "yes" to the plan install.
func TestInstallAsksPerChange(t *testing.T) {
	setVersion(t, "0.2.0")
	f, r, _ := installFakes(t, "n\n")
	dir := t.TempDir()
	var out bytes.Buffer
	code, _ := run(context.Background(), installArgs(dir), &out)
	if code != 1 || len(f.enabled) != 0 || len(r.calls) != 0 {
		t.Errorf("exit %d enabled %v calls %v:\n%s", code, f.enabled, r.calls, out.String())
	}
	if !strings.Contains(out.String(), "gcloud services enable") {
		t.Errorf("no enable command:\n%s", out.String())
	}

	f, r, _ = installFakes(t, "y\nyes\n")
	out.Reset()
	code, err := run(context.Background(), installArgs(dir), &out)
	if code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	s := out.String()
	if strings.Count(s, "[y/N]") != 1 || !strings.Contains(s, "Type yes") {
		t.Errorf("want 1 question and the apply question:\n%s", s)
	}
	if len(f.enabled) == 0 || r.count("tofu apply") != 1 {
		t.Errorf("enabled %v calls %v", f.enabled, r.calls)
	}
}

// The tool (decision B18): terraform first, then tofu; none is an error;
// --iac selects the tool.
func TestInstallIaC(t *testing.T) {
	for _, tc := range []struct {
		name string
		bins []string
		flag []string
		want string // the binary of the apply; "" is an error
	}{
		{"both", []string{"tofu", "terraform"}, nil, "terraform"},
		{"only terraform", []string{"terraform"}, nil, "terraform"},
		{"only tofu", []string{"tofu"}, nil, "tofu"},
		{"none", nil, nil, ""},
		{"flag tofu", []string{"tofu", "terraform"}, []string{"--iac", "tofu"}, "tofu"},
		{"flag terraform", []string{"tofu", "terraform"}, []string{"--iac", "terraform"}, "terraform"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setVersion(t, "0.2.0")
			_, r, _ := installFakes(t, "")
			onPath(t, tc.bins...)
			var out bytes.Buffer
			args := installArgs(shownPlan(t, t.TempDir()), append([]string{"--yes", "--approve-apply"}, tc.flag...)...)
			code, err := run(context.Background(), args, &out)
			if tc.want == "" {
				if code != 2 || err == nil || !strings.Contains(err.Error(), "no terraform or tofu on PATH") {
					t.Errorf("no binary: %d %v", code, err)
				}
				if len(r.calls) != 0 {
					t.Errorf("calls %v", r.calls)
				}
				return
			}
			if code != 0 || err != nil {
				t.Fatalf("%d %v\n%s", code, err, out.String())
			}
			other := map[string]string{"terraform": "tofu", "tofu": "terraform"}[tc.want]
			if r.count(tc.want+" apply") != 1 || r.count(other) != 0 {
				t.Errorf("want %s: calls %v", tc.want, r.calls)
			}
		})
	}
	// A bad --iac value is an error.
	setVersion(t, "0.2.0")
	installFakes(t, "")
	var out bytes.Buffer
	if code, err := run(context.Background(), installArgs(t.TempDir(), "--yes", "--iac", "pulumi"), &out); code != 2 || err == nil {
		t.Errorf("bad --iac: %d %v", code, err)
	}
}

// A main.tf of another install in --dir: jobvm install refuses it.
func TestInstallOtherMainTF(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte("module \"jobvm\" {\n  project_id = \"other-proj-1\"\n  allowed_owners = [\"acme\"]\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(dir, "--yes"), &out)
	if code != 2 || err == nil || !strings.Contains(err.Error(), "another install") {
		t.Errorf("%d %v", code, err)
	}
	if len(r.calls) != 0 {
		t.Errorf("calls %v", r.calls)
	}
}

// jobvm install writes the fleet cap of jobvm init: max_vms = 10
// (decision B4).
// The quotas of the fake project hold 8 jobs: the default fits them, and
// --fit-quotas=false or --max-vms keeps the number of the user.
func TestInstallDefaultFleetCap(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, tc := range []struct {
		flags []string
		want  string
	}{{nil, "8"}, {[]string{"--fit-quotas=false"}, "10"}, {[]string{"--max-vms", "9"}, "9 "}} {
		installFakes(t, "")
		dir := shownPlan(t, t.TempDir())
		var out bytes.Buffer
		if code, err := run(context.Background(), installArgs(dir, append([]string{"--yes", "--approve-apply"}, tc.flags...)...), &out); code != 0 || err != nil {
			t.Fatalf("%d %v\n%s", code, err, out.String())
		}
		b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
		if !strings.Contains(string(b), "\n  max_vms          = "+strings.TrimSpace(tc.want)+"\n") {
			t.Errorf("%v: main.tf:\n%s", tc.flags, b)
		}
	}
}

// The quotas that jobvm install reads without a request of the user never
// stop the install; with --fit-quotas they do.
func TestInstallDefaultFitNeverStops(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, quota := range []string{"none", "no read"} {
		for _, flags := range [][]string{nil, {"--fit-quotas"}} {
			if quota == "no read" && flags != nil {
				continue // init_quota_test.go
			}
			f, _, _ := installFakes(t, "")
			region := "https://compute.googleapis.com/compute/v1/projects/acme-ci-123/regions/us-central1"
			f.get[region] = map[string]any{"status": "UP", "quotas": []any{map[string]any{"metric": "INSTANCES", "limit": 0}}}
			if quota == "no read" {
				delete(f.get, region)
			}
			dir := t.TempDir()
			var out bytes.Buffer
			code, _ := run(context.Background(), installArgs(dir, append([]string{"--yes"}, flags...)...), &out)
			b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
			if flags == nil && (code != exitApproval || !strings.Contains(string(b), "= 10\n")) || flags != nil && (code != 2 || b != nil) {
				t.Errorf("%s %v: exit %d\n%s", quota, flags, code, out.String())
			}
		}
	}
}

// At a terminal, jobvm install asks for the values that no flag gives. Not at a
// terminal, with --yes or with --json, it names the flag.
func TestInstallAsksMissing(t *testing.T) {
	setVersion(t, "0.2.0")
	oldT, oldG, oldO := atTerminal, gcloudValue, gitHubOwners
	t.Cleanup(func() { atTerminal, gcloudValue, gitHubOwners = oldT, oldG, oldO })
	gcloudValue = func(context.Context, string) string { return "acme-ci-123" }
	gitHubOwners = func(context.Context) []string { return []string{"acme", "someone"} }
	t.Setenv("JOBVM_PROJECT", "")
	t.Setenv("JOBVM_REGION", "")
	args := func(extra ...string) []string { return append([]string{"install", "--dir", t.TempDir()}, extra...) }

	atTerminal = func() bool { return true }
	installFakes(t, "\neurope-west1\nacme\ny\n")
	dir := t.TempDir()
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"install", "--dir", dir}, &out)
	s := out.String()
	if err != nil || code != exitApproval {
		t.Fatalf("%d %v\n%s", code, err, s)
	}
	for _, w := range []string{"Google Cloud project ID [acme-ci-123]: ", "(from gh): acme, someone",
		"jobvm install --project acme-ci-123 --region europe-west1 --owner acme --dir " + dir + "\n"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	// The second run takes the values from main.tf: it asks only about the
	// APIs, which the new fake does not have.
	installFakes(t, "y\n")
	out.Reset()
	if code, err = run(context.Background(), []string{"install", "--dir", dir}, &out); err != nil || code != exitApproval || strings.Contains(out.String(), "project ID") {
		t.Errorf("again: %d %v\n%s", code, err, out.String())
	}

	for _, tc := range [][]string{args(), args("--yes"), args("--json")} {
		installFakes(t, "x\n")
		atTerminal = func() bool { return len(tc) > 3 }
		out.Reset()
		_, err := run(context.Background(), tc, &out)
		if msg := fmt.Sprint(err) + out.String(); !strings.Contains(msg, "--owner is required") && !strings.Contains(msg, "--project is required") {
			t.Errorf("%v: %s", tc, msg)
		}
	}
}

// --production writes the production settings (the main.tf of jobvm
// init --production), and the last step names the lines to set.
func TestInstallProduction(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	dir := shownPlan(t, t.TempDir())
	var out bytes.Buffer
	if code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply", "--production"), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	for _, w := range []string{
		"\n  max_vms          = 8\n",
		productionLines("acme-ci-123", "acme", map[string]bool{"vendor_telemetry": true}),
		"\n  vendor_telemetry = true\n",
	} {
		if !strings.Contains(string(b), w) {
			t.Errorf("no %q in main.tf:\n%s", w, b)
		}
	}
	if strings.Contains(string(b), "--- Knobs") {
		t.Errorf("knobs in main.tf:\n%s", b)
	}
	if !strings.Contains(out.String(), "Read the production settings in main.tf.") {
		t.Errorf("no production step in:\n%s", out.String())
	}
}

// --fit-quotas writes the settings that fit, and still sends no quota
// request.
func TestInstallFitQuotas(t *testing.T) {
	setVersion(t, "0.2.0")
	f, _, _ := installFakes(t, "")
	dir := shownPlan(t, t.TempDir())
	var out bytes.Buffer
	if code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply", "--fit-quotas"), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if !strings.Contains(string(b), "  max_vms          = 8\n") {
		t.Errorf("main.tf:\n%s", b)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "POST https://cloudquotas") {
			t.Errorf("a quota request was sent: %s", c)
		}
	}
}

// A failed apply stops with the end of the tool output, and the next run
// plans again.
func TestInstallApplyFails(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	r.applyExit = 1
	var out bytes.Buffer
	code, _ := run(context.Background(), installArgs(shownPlan(t, t.TempDir()), "--yes", "--approve-apply"), &out)
	if code != 2 || !strings.Contains(out.String(), "Error 403") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
}

// A new API that is not ready: the text says to wait and to run the same
// command again. Another 403 does not get this text.
func TestInstallApplyAPINotReady(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	r.applyExit = 1
	r.applyErr = "Error: Error creating Database: googleapi: Error 403: Cloud Firestore API has not been used in project acme-ci-123 before or it is disabled."
	for _, notReady := range []bool{true, false} {
		code, _, err := installWith(t, shownPlan(t, t.TempDir()), "--approve-apply")
		if code != 2 || err == nil || strings.Contains(err.Error(), "is not ready yet. Wait 5 minutes, then run the same command again") != notReady {
			t.Errorf("not ready %v: exit %d: %v", notReady, code, err)
		}
		r.applyErr = ""
	}
}

// --approve-apply does not apply a plan that differs from the plan that
// the last run showed.
func TestInstallApprovePlanChanged(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	dir := t.TempDir()
	var out bytes.Buffer
	if code, _ := run(context.Background(), installArgs(dir, "--yes"), &out); code != exitApproval {
		t.Fatalf("run 1: exit %d:\n%s", code, out.String())
	}
	r.showJSON = `{"resource_changes":[{"address":"module.jobvm.google_cloud_scheduler_job.janitor","change":{"actions":["delete"]}}]}`
	out.Reset()
	code, _ := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out)
	if code != exitApproval || r.count("tofu apply") != 0 || !strings.Contains(out.String(), "differs from the plan of the last run") {
		t.Fatalf("run 2: exit %d calls %v:\n%s", code, r.calls, out.String())
	}
	if !strings.Contains(out.String(), "CAUTION: module.jobvm.google_cloud_scheduler_job.janitor (destroy)") {
		t.Errorf("no caution line:\n%s", out.String())
	}
	// Run 3: the same plan as run 2 shows; now --approve-apply applies it.
	out.Reset()
	if code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out); code != 0 || err != nil {
		t.Fatalf("run 3: %d %v\n%s", code, err, out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, planSumFile)); err == nil {
		t.Error("the plan fingerprint stays after the apply")
	}
}

// F-04 (the security review of 2026-11-27), scenario B: with
// no plan of an earlier run, --approve-apply does not apply. The run
// shows the plan; the next run with --approve-apply applies it.
func TestInstallApproveNeedsShownPlan(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	dir := t.TempDir()
	var out bytes.Buffer
	code, _ := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out)
	if code != exitApproval || r.count("tofu apply") != 0 || !strings.Contains(out.String(), "no earlier run showed") {
		t.Fatalf("run 1: exit %d calls %v:\n%s", code, r.calls, out.String())
	}
	if !strings.Contains(out.String(), "Plan: 3 to add") {
		t.Errorf("run 1 did not show the plan:\n%s", out.String())
	}
	out.Reset()
	if code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out); code != 0 || err != nil {
		t.Fatalf("run 2: %d %v\n%s", code, err, out.String())
	}
	if r.count("tofu apply") != 1 {
		t.Errorf("calls %v", r.calls)
	}
}

// F-04, scenario A: a changed value with the same addresses and actions
// gives a different plan. --approve-apply then does not apply.
func TestInstallApproveValueChanged(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	r.showJSON = `{"resource_changes":[{"address":"module.jobvm.google_cloud_run_v2_service.controller","change":{"actions":["update"],
 "before":{"image":"reg/controller:0.1.0"},"after":{"image":"reg/controller:0.2.0"},"after_unknown":{}}}]}`
	dir := t.TempDir()
	var out bytes.Buffer
	if code, _ := run(context.Background(), installArgs(dir, "--yes"), &out); code != exitApproval {
		t.Fatalf("run 1: exit %d:\n%s", code, out.String())
	}
	r.showJSON = strings.Replace(r.showJSON, "reg/controller:0.2.0", "evil/controller:0.2.0", 1)
	out.Reset()
	code, _ := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out)
	if code != exitApproval || r.count("tofu apply") != 0 || !strings.Contains(out.String(), "differs from the plan of the last run") {
		t.Fatalf("run 2: exit %d calls %v:\n%s", code, r.calls, out.String())
	}
}

// The fingerprint covers the values. A sensitive value counts as its own
// hash, so the plan text that the sum is made of never holds the value.
func TestPlanSumValues(t *testing.T) {
	plan := func(after, sens string) planSummary {
		t.Helper()
		js := `{"resource_changes":[{"address":"a.s","change":{"actions":["create"],"before":null,
 "after":` + after + `,"after_unknown":{"id":true},"before_sensitive":false,"after_sensitive":` + sens + `}}]}`
		p, err := parsePlan([]byte(js))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := plan(`{"name":"x","secret_data":"TOPSECRET1"}`, `{"secret_data":true}`)
	b := plan(`{"name":"x","secret_data":"TOPSECRET2"}`, `{"secret_data":true}`)
	c := plan(`{"name":"y","secret_data":"TOPSECRET1"}`, `{"secret_data":true}`)
	if a.Sum() == b.Sum() || a.Sum() == c.Sum() {
		t.Error("the sum does not cover the values")
	}
	if a.Sum() != plan(`{"secret_data":"TOPSECRET1","name":"x"}`, `{"secret_data":true}`).Sum() {
		t.Error("the sum depends on the key order")
	}
	for _, l := range append(a.Lines, a.Values...) {
		if strings.Contains(l, "TOPSECRET") {
			t.Errorf("a sensitive value in the plan text: %q", l)
		}
	}
	if !strings.Contains(strings.Join(a.Values, ""), "sensitive:") {
		t.Errorf("no masked value: %q", a.Values)
	}
}

func TestPlanSummary(t *testing.T) {
	js := `{"resource_changes":[
 {"address":"a.x","change":{"actions":["create"]}},
 {"address":"a.y","change":{"actions":["update"]}},
 {"address":"a.z","change":{"actions":["delete"]}},
 {"address":"a.w","change":{"actions":["delete","create"]}},
 {"address":"a.v","change":{"actions":["no-op"]}}
]}`
	p, err := parsePlan([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	if p.Add != 1 || p.Change != 1 || p.Destroy != 1 || p.Replace != 1 {
		t.Errorf("%+v", p)
	}
	if s := p.String(); !strings.Contains(s, "1 to add, 1 to change, 1 to destroy, 1 to replace") {
		t.Errorf("%q", s)
	}
	if !slices.Equal(p.Gone, []string{"a.z (destroy)", "a.w (replace)"}) {
		t.Errorf("gone %v", p.Gone)
	}
}

// A FAIL that time does not fix stops the wait at once, also with a
// release CLI: gcp.installs, gcp.sa-controller, gcp.sa-runner, and
// gcp.run "not found". Other FAIL results wait.
func TestInstallWaitStopsOnLastingFail(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, tc := range []struct {
		id, reason string
		stop       bool
	}{
		{"gcp.installs", "env prod is used by install other", true},
		{"gcp.sa-controller", "jobvm-controller@p.iam.gserviceaccount.com not found", true},
		{"gcp.sa-runner", "CI jobs get broad roles: roles/owner", true},
		{"gcp.run", "service jobvm-controller not found in us-central1", true},
		{"gcp.run", "revision not ready", false},
		{"gcp.secrets", "no enabled version", false},
	} {
		t.Run(tc.id+" "+tc.reason, func(t *testing.T) {
			_, _, d := installFakes(t, "")
			d.deployed = []core.Doc{doc(rep("gcp.run-status", provider.Fail, "no answer"), rep(tc.id, provider.Fail, tc.reason))}
			var out bytes.Buffer
			code, _ := run(context.Background(), installArgs(shownPlan(t, t.TempDir()), "--yes", "--approve-apply"), &out)
			s := out.String()
			if code != 1 || !strings.Contains(s, "FAIL "+tc.id+": "+tc.reason+". Fix: fix "+tc.id) {
				t.Errorf("exit %d:\n%s", code, s)
			}
			polls := installPolls
			if tc.stop {
				polls = 1
				if !strings.Contains(s, "waiting does not fix "+tc.id) {
					t.Errorf("no stop text for %s:\n%s", tc.id, s)
				}
			}
			if d.n != polls {
				t.Errorf("%d polls, want %d", d.n, polls)
			}
		})
	}
}
