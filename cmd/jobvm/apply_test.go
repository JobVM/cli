// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const applyMainTF = `terraform {
  backend "gcs" {
    bucket = "acme-state"
  }
}

module "jobvm" {
  source         = "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.2.0"
  project_id     = "acme-ci-123"
  allowed_owners = ["acme"]
  jobvm_version  = "0.2.0"
}
`

const controllerState = `{"format_version":"1.0","values":{"root_module":{"child_modules":[{"address":"module.jobvm","resources":[
 {"address":"module.jobvm.google_cloud_run_v2_service.run[\"controller\"]","type":"google_cloud_run_v2_service","values":{"name":"%s-controller","project":"%s","location":"us-central1"}}]}]}}}`

const envUpdate = `{"address":"module.jobvm.google_cloud_run_v2_service.run[\"controller\"]","change":{"actions":["update"],"before":{"name":"jobvm-controller"},"after":{"name":"jobvm-controller","x":%d}}}`

// applyRunner adds the modules and the state to fakeRunner.
type applyRunner struct {
	*fakeRunner
	modules   []string
	state     string
	stateExit int
	planPaths []string
}

func (r *applyRunner) Run(ctx context.Context, dir string, env []string, stdout, stderr io.Writer, name string, args ...string) (int, error) {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	call := strings.Join(args, " ")
	last := args[len(args)-1]
	switch {
	case args[0] == "init":
		p := filepath.Join(dir, ".terraform", "modules")
		if err := os.MkdirAll(p, 0o755); err != nil {
			return 1, err
		}
		s := `{"Modules":[{"Key":"","Source":"","Dir":"."},{"Key":"jobvm.inner"}`
		for _, m := range r.modules {
			s += `,{"Key":"` + m + `"}`
		}
		return 0, os.WriteFile(filepath.Join(p, "modules.json"), []byte(s+"]}"), 0o644)
	case call == "show -json":
		fmt.Fprint(stdout, r.state)
		return r.stateExit, nil
	case args[0] == "show":
		fmt.Fprint(stdout, r.showJSON)
	case args[0] == "plan":
		p, ok := strings.CutPrefix(last, "-out=")
		fi, err := os.Stat(filepath.Dir(p))
		if !ok || !filepath.IsAbs(p) || err != nil || fi.Mode().Perm() != 0o700 {
			r.t.Errorf("the plan file %q: %v", last, err)
		}
		r.planPaths = append(r.planPaths, p)
		if r.during != nil {
			r.during(ctx, "plan")
		}
		if r.planExit == 2 {
			return 2, os.WriteFile(p, []byte("plan"), 0o600)
		}
		return r.planExit, nil
	case args[0] == "apply":
		if r.during != nil {
			r.during(ctx, "apply")
		}
		if last != r.planPaths[len(r.planPaths)-1] {
			r.t.Errorf("another plan file: %s", last)
		}
		fmt.Fprintln(stdout, "Apply complete! Resources: 0 added, 1 changed, 0 destroyed.")
	default:
		r.t.Errorf("not expected: %s", call)
	}
	return 0, nil
}

type noNetwork struct{}

func (noNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no network")
}

func applyFakes(t *testing.T, input string) (*applyRunner, *fakeDoctor, string) {
	t.Helper()
	setVersion(t, "0.2.0")
	f, r, d := installFakes(t, input)
	a := &applyRunner{fakeRunner: r, modules: []string{"jobvm"}, state: fmt.Sprintf(controllerState, "jobvm", ownProject)}
	a.showJSON = planOf(fmt.Sprintf(envUpdate, 1))
	installRunner = a
	oldT, oldH := atTerminal, applyHTTP
	t.Cleanup(func() { atTerminal, applyHTTP = oldT, oldH })
	atTerminal = func() bool { return true }
	applyHTTP = &http.Client{Transport: noNetwork{}}
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services/jobvm-controller"] = map[string]any{
		"name": "jobvm-controller", "uri": "https://jobvm-controller-abc-uc.a.run.app",
		"template": map[string]any{"containers": []any{map[string]any{"image": "ghcr.io/jobvm/controller:v0.2.0", "env": []any{map[string]any{"name": "JOBVM_VERSION", "value": "0.2.0"}}}}},
	}
	dir := t.TempDir()
	writeTF(t, dir, "main.tf", applyMainTF)
	return a, d, dir
}

func writeTF(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runApply(dir string, extra ...string) (int, string) {
	var out bytes.Buffer
	code, err := run(context.Background(), append([]string{"apply", "--dir", dir}, extra...), &out)
	if err != nil {
		out.WriteString("ERR " + err.Error())
	}
	return code, out.String()
}

func plansLeft(dir string) int {
	l, _ := filepath.Glob(filepath.Join(dir, ".terraform", planPrefix+"*"))
	return len(l)
}

var reFP = regexp.MustCompile(`[0-9a-f]{64}`)

func TestApplyAsks(t *testing.T) {
	r, d, dir := applyFakes(t, "yes\n")
	code, out := runApply(dir)
	if code != 0 || r.count("tofu apply") != 1 || len(d.stages) != 1 || plansLeft(dir) != 0 {
		t.Fatalf("%d, stages %v, %d plans left\n%s", code, d.stages, plansLeft(dir), out)
	}
	for _, w := range []string{"Step 4/4", "Apply this plan to jobvm in acme-ci-123? Type yes:", "state: gcs bucket=acme-state",
		`module "jobvm": git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.2.0`, "GitHub owners: acme", "installed version: 0.2.0, module version: 0.2.0"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in:\n%s", w, out)
		}
	}
	// What the folder is comes before init runs.
	if strings.Index(out, "state: gcs") > strings.Index(out, "tofu init") {
		t.Error("the folder comes after init")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "main.tf")); string(b) != applyMainTF {
		t.Error("main.tf changed")
	}
	// y, an empty line and no terminal are not an approval.
	for _, in := range []string{"y\n", "\n", ""} {
		r, _, dir := applyFakes(t, in)
		if code, out := runApply(dir); code != exitApproval || r.count("tofu apply") != 0 || !strings.Contains(out, "--approve-apply=FINGERPRINT") {
			t.Errorf("%q: %d\n%s", in, code, out)
		}
	}
	r, _, dir = applyFakes(t, "yes\n")
	atTerminal = func() bool { return false }
	if code, out := runApply(dir); code != exitApproval || r.count("tofu apply") != 0 || plansLeft(dir) != 0 {
		t.Errorf("no terminal: %d\n%s", code, out)
	}
}

func TestApplyFingerprint(t *testing.T) {
	r, _, dir := applyFakes(t, "")
	atTerminal = func() bool { return false }
	_, out := runApply(dir)
	fp := reFP.FindString(out)
	if fp == "" {
		t.Fatalf("no fingerprint:\n%s", out)
	}
	if code, out := runApply(dir, "--approve-apply="+strings.Repeat("0", 64)); code != exitApproval || r.count("tofu apply") != 0 {
		t.Errorf("a wrong fingerprint: %d\n%s", code, out)
	}
	r.showJSON = planOf(fmt.Sprintf(envUpdate, 2)) // another value after the approval
	for range 2 {                                  // a loop does not approve it
		if code, out := runApply(dir, "--approve-apply="+fp); code != exitApproval || r.count("tofu apply") != 0 {
			t.Errorf("another plan: %d\n%s", code, out)
		}
	}
	r.showJSON = planOf(fmt.Sprintf(envUpdate, 1))
	if code, out := runApply(dir, "--approve-apply="+fp); code != 0 || r.count("tofu apply") != 1 || plansLeft(dir) != 0 {
		t.Errorf("the plan: %d, %d plans left\n%s", code, plansLeft(dir), out)
	}
	for _, a := range []string{"--approve-apply=yes", "--yes", "--approve-apply="} {
		if code, _ := runApply(dir, a); code != 2 {
			t.Errorf("%s: %d", a, code)
		}
	}
}

func TestApplyJSON(t *testing.T) {
	r, _, dir := applyFakes(t, "yes\n")
	doc := func(extra ...string) (d installDoc, code int, text string) {
		var out, errOut bytes.Buffer
		old := installStderr
		defer func() { installStderr = old }()
		installStderr = &errOut
		code, _ = run(context.Background(), append([]string{"apply", "--dir", dir, "--json"}, extra...), &out)
		if err := json.Unmarshal(out.Bytes(), &d); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		return d, code, errOut.String()
	}
	d, code, text := doc()
	if code != exitApproval || d.Plan == nil || !reFP.MatchString(d.Plan.Fingerprint) || d.NextCommand != "" || d.Step.Total != 4 ||
		d.ApproveCommand != "jobvm apply --dir "+dir+" --json --approve-apply="+d.Plan.Fingerprint {
		t.Fatalf("%d %+v\n%s", code, d, text)
	}
	if d.Plan.File != "" || plansLeft(dir) != 0 {
		t.Errorf("a plan with secret values stays: %q, %d", d.Plan.File, plansLeft(dir))
	}
	if d, code, text = doc("--approve-apply=" + d.Plan.Fingerprint); code != 0 || !d.OK || strings.Contains(d.Next+d.ExitMeaning, "GitHub") {
		t.Errorf("%d %+v\n%s", code, d, text)
	}
	r.planExit = 0
	if d, code, _ = doc(); code != 0 || !strings.Contains(d.Reason, "no changes") {
		t.Errorf("%d %+v", code, d)
	}
	writeTF(t, dir, "main.tf", "")
	if d, code, _ = doc(); code != 2 || d.NextCommand != "jobvm apply -h" {
		t.Errorf("%d %+v", code, d)
	}
}

// Each stop is before the apply, also with the correct fingerprint.
func TestApplyStops(t *testing.T) {
	const other = `{"address":"google_sql_database_instance.mine","change":{"actions":[%s],"before":{"name":"a"},"after":null}}`
	for name, tc := range map[string]struct {
		set    func(t *testing.T, r *applyRunner, dir string)
		args   []string
		want   string
		noInit bool
	}{
		"another project": {args: []string{"--project", "other-ci-123"}, want: `it has project "acme-ci-123"`, noInit: true},
		"another name":    {args: []string{"--name", "ci"}, want: `it has name "jobvm"`, noInit: true},
		"no folder":       {args: []string{"--dir", "/nonexistent-jobvm"}, want: "jobvm install", noInit: true},
		"an expression": {set: func(t *testing.T, _ *applyRunner, dir string) {
			writeTF(t, dir, "main.tf", strings.Replace(applyMainTF, `"acme-ci-123"`, "var.p", 1))
		}, want: "Give --project", noInit: true},
		"no module": {set: func(t *testing.T, _ *applyRunner, dir string) { writeTF(t, dir, "main.tf", "# x\n") }, want: `no module "jobvm"`, noInit: true},
		"override":  {set: func(t *testing.T, _ *applyRunner, dir string) { writeTF(t, dir, "a_override.tf", "") }, want: "does not read", noInit: true},
		"json":      {set: func(t *testing.T, _ *applyRunner, dir string) { writeTF(t, dir, "x.tf.json", "{}") }, want: "does not read", noInit: true},
		"empty state": {set: func(_ *testing.T, r *applyRunner, _ string) { r.state = `{"format_version":"1.0"}` },
			want: "state is empty"},
		"failed state read": {set: func(_ *testing.T, r *applyRunner, _ string) { r.state, r.stateExit = "", 1 }, want: "cannot read the Terraform state"},
		"state with no controller": {set: func(_ *testing.T, r *applyRunner, _ string) {
			r.state = strings.Replace(r.state, "google_cloud_run_v2_service\",\"values", "x\",\"values", 1)
		}, want: "no controller jobvm-controller"},
		"state of another install": {set: func(_ *testing.T, r *applyRunner, _ string) {
			r.state = fmt.Sprintf(controllerState, "ci", "other-ci-123")
		},
			want: `is of the install "ci" in other-ci-123/us-central1`},
		"a module that no file shows": {set: func(_ *testing.T, r *applyRunner, _ string) { r.modules = []string{"jobvm", "x"} }, want: "installed the modules"},
		"removed outside":             {set: func(_ *testing.T, r *applyRunner, _ string) { r.showJSON = planOf(fmt.Sprintf(other, `"delete"`)) }, want: "outside of the JobVM module: google_sql_database_instance.mine"},
		"replaced outside": {set: func(_ *testing.T, r *applyRunner, _ string) {
			r.showJSON = planOf(fmt.Sprintf(other, `"delete","create"`))
		}, want: "outside of the JobVM module"},
		"forgotten outside": {set: func(_ *testing.T, r *applyRunner, _ string) { r.showJSON = planOf(fmt.Sprintf(other, `"forget"`)) }, want: "outside of the JobVM module"},
		"install destroyed": {set: func(_ *testing.T, r *applyRunner, _ string) {
			r.showJSON = planOf(saChange("module.jobvm", `"delete"`, ownProject, "jobvm", "", ""))
		}, want: "this plan destroys"},
		"lower version": {set: func(t *testing.T, _ *applyRunner, dir string) {
			writeTF(t, dir, "main.tf", strings.ReplaceAll(applyMainTF, "0.2.0", "0.1.0"))
		}, want: "give --allow-downgrade", noInit: true},
		"two versions": {set: func(t *testing.T, _ *applyRunner, dir string) {
			writeTF(t, dir, "main.tf", strings.Replace(applyMainTF, `"0.2.0"`, `"0.1.0"`, 1))
		}, want: "The two must be the same", noInit: true},
		"a branch": {set: func(t *testing.T, _ *applyRunner, dir string) {
			writeTF(t, dir, "main.tf", strings.Replace(applyMainTF, "ref=v0.2.0", "ref=main", 1))
		}, want: "no release version", noInit: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, dir := applyFakes(t, "yes\nyes\n")
			if tc.set != nil {
				tc.set(t, r, dir)
			}
			code, out := runApply(dir, tc.args...)
			if code == 0 || !strings.Contains(out, tc.want) || (r.count("tofu init") == 0) != tc.noInit {
				t.Errorf("%d, want %q\n%s", code, tc.want, out)
			}
			// The fingerprint of the same plan does not pass the stop.
			if p, err := parsePlan([]byte(r.showJSON)); err == nil {
				_, _ = runApply(dir, append(tc.args, "--approve-apply="+p.Sum())...)
			}
			if r.count("tofu apply") != 0 || plansLeft(dir) != 0 {
				t.Errorf("%d applies, %d plans left", r.count("tofu apply"), plansLeft(dir))
			}
		})
	}
}

// A created or changed resource outside of the module has a line.
func TestApplyNamesOtherChanges(t *testing.T) {
	r, _, dir := applyFakes(t, "yes\n")
	r.showJSON = planOf(fmt.Sprintf(envUpdate, 1), `{"address":"null_resource.x","change":{"actions":["create"],"after":{}}}`)
	if code, out := runApply(dir); code != 0 || !strings.Contains(out, "outside of the JobVM module: create null_resource.x") {
		t.Errorf("%d\n%s", code, out)
	}
	r, d, dir := applyFakes(t, "")
	r.planExit = 0
	if code, out := runApply(dir); code != 0 || !strings.Contains(out, "nothing to do") || len(d.stages) != 0 || plansLeft(dir) != 0 {
		t.Errorf("%d\n%s", code, out)
	}
}

// Each signal, in the plan, at the question and in the apply: the plan goes
// away, and the tool gets no kill.
func TestApplySignals(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		for _, at := range []string{"plan", "question", "apply"} {
			r, d, dir := applyFakes(t, "yes\n")
			send := func() {
				if n := plansLeft(dir); n != 1 {
					t.Errorf("%v %s: %d plans before the signal", sig, at, n)
				}
				_ = syscall.Kill(os.Getpid(), sig)
				time.Sleep(100 * time.Millisecond)
			}
			if at == "question" {
				pr, pw := io.Pipe() // no answer comes
				defer pw.Close()
				stdin = readFunc(func(b []byte) (int, error) { send(); return pr.Read(b) })
			} else {
				r.during = func(ctx context.Context, cmd string) {
					if cmd == at {
						send()
						if ctx.Err() != nil {
							t.Errorf("%v %s: the tool gets a kill", sig, at)
						}
					}
				}
			}
			code, out := runApply(dir)
			applies := map[string]int{"apply": 1}[at]
			if code != 1 || !strings.Contains(out, "a signal stopped the command") || r.count("tofu apply") != applies || plansLeft(dir) != 0 || len(d.stages) != 0 {
				t.Errorf("%v %s: %d, %d plans left\n%s", sig, at, code, plansLeft(dir), out)
			}
		}
	}
}

// The same for jobvm install: Terraform gets no kill, and the command stops
// after it.
func TestInstallSignals(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		for _, at := range []string{"init", "plan", "question", "apply"} {
			_, r, d := installFakes(t, "yes\n")
			dir := t.TempDir()
			send := func() {
				_ = syscall.Kill(os.Getpid(), sig)
				time.Sleep(100 * time.Millisecond)
			}
			if at == "question" {
				pr, pw := io.Pipe() // no answer comes
				defer pw.Close()
				stdin = readFunc(func(b []byte) (int, error) { send(); return pr.Read(b) })
			}
			r.during = func(ctx context.Context, cmd string) {
				if cmd == at {
					send()
					if ctx.Err() != nil {
						t.Errorf("%v %s: the tool gets a kill", sig, at)
					}
				}
			}
			code, out, err := installWith(t, dir)
			applies := map[string]int{"apply": 1}[at]
			_, left := os.Stat(filepath.Join(dir, "tfplan"))
			if code != 1 || err != nil || !strings.Contains(out, "a signal stopped the command") || r.count("tofu apply") != applies || left == nil || slices.Contains(d.stages, "deployed") {
				t.Errorf("%v %s: %d %v, plan %v, stages %v\n%s", sig, at, code, err, left, d.stages, out)
			}
		}
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(b []byte) (int, error) { return f(b) }

func TestReadRoot(t *testing.T) {
	dir := t.TempDir()
	writeTF(t, dir, "main.tf", "/* module \"no\" {} */\n"+applyMainTF+"  module other {\n  source = \"./x\"\n}\n")
	writeTF(t, dir, "b.tf", "locals {\n  a = <<EOT\nmodule \"text\" {\nEOT\n}\nmodule \"reg\" {\n  source  = var.s\n  version = \"1.0\"\n}\n")
	r, err := readRoot(dir)
	want := []tfModule{{"jobvm", "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.2.0", ""}, {"other", "./x", ""}, {"reg", "(an expression)", "1.0"}}
	if err != nil || fmt.Sprint(r.Modules) != fmt.Sprint(want) || r.moduleVersion() != "0.2.0" {
		t.Errorf("%v %+v", err, r)
	}
}

// jobvm install deletes its plan after the apply: it holds secret values.
func TestInstallDeletesPlan(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	dir := shownPlan(t, t.TempDir())
	if code, s, err := installWith(t, dir, "--yes", "--approve-apply"); code != 0 || r.count("tofu apply") != 1 {
		t.Fatalf("%d %v\n%s", code, err, s)
	}
	if _, err := os.Stat(filepath.Join(dir, "tfplan")); err == nil {
		t.Error("tfplan stays after the apply")
	}
}
