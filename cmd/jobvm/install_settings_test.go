// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

const secondSA = "https://iam.googleapis.com/v1/projects/acme-ci-123/serviceAccounts/"

// installWith runs jobvm install up to the approval stop in dir.
func installWith(t *testing.T, dir string, extra ...string) (code int, text string, err error) {
	t.Helper()
	var out bytes.Buffer
	code, err = run(context.Background(), installArgs(dir, append([]string{"--yes"}, extra...)...), &out)
	return code, out.String(), err
}

func readMain(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// editMain replaces text of main.tf, as a user does.
func editMain(t *testing.T, dir, old, new string) {
	t.Helper()
	s := readMain(t, dir)
	if !strings.Contains(s, old) {
		t.Fatalf("no %q in main.tf:\n%s", old, s)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(strings.Replace(s, old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// One command makes a second install: --name, --env, --max-vms and
// --egress are normal lines of main.tf, and the last steps have the env.
func TestInstallSecond(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	dir := shownPlan(t, t.TempDir())
	code, s, err := installWith(t, dir, "--approve-apply", "--name", "jobvm-test", "--env", "test", "--max-vms", "2", "--egress", "nat")
	if code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, s)
	}
	main := readMain(t, dir)
	for _, w := range []string{
		"\n  name           = \"jobvm-test\"\n",
		"\n  env            = \"test\"\n",
		"\n  max_vms          = 2\n",
		"\n  egress           = \"nat\"\n",
	} {
		if !strings.Contains(main, w) {
			t.Errorf("no %q in main.tf:\n%s", w, main)
		}
	}
	for _, w := range []string{"runs-on: jobvm/cpu=2/env=test ", "settings: env test, max_vms 2, max_vcpus 0 (no cap), egress nat"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
}

// Wrong values stop before a call to Google Cloud, also with --json.
func TestInstallSettingsWrong(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, bad := range [][]string{{"--env", "Bad_Env"}, {"--max-vms", "-1"}, {"--max-vms", "many"}, {"--egress", "vpn"}} {
		f, r, _ := installFakes(t, "")
		dir := t.TempDir()
		d, code, _, _ := runInstallJSON(t, installArgs(dir, append([]string{"--yes", "--json"}, bad...)...)...)
		if code != 2 || !strings.Contains(d.Reason, strings.TrimLeft(bad[0], "-")) || d.Settings != nil {
			t.Errorf("%v: exit %d, %+v", bad, code, d)
		}
		if len(f.calls)+len(f.enabled)+len(r.calls) != 0 {
			t.Errorf("%v: calls %v %v %v", bad, f.calls, f.enabled, r.calls)
		}
		if _, err := os.Stat(filepath.Join(dir, "main.tf")); err == nil {
			t.Errorf("%v: main.tf written", bad)
		}
	}
}

// A second run with another value stops with exit code 2, names the line
// of main.tf, and changes nothing.
func TestInstallSettingsDiffer(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, tc := range []struct {
		name          string
		first, second []string
		edit          [2]string
		want          []string // in the error; empty: the run goes on
	}{
		{"env", []string{"--env", "test"}, []string{"--env", "dev"}, [2]string{}, []string{`main.tf has env = "test"`, "--env dev", `set env = "dev" in main.tf`, "leave out --env"}},
		{"env not set", nil, []string{"--env", "dev"}, [2]string{}, []string{"main.tf has no env line (the default is production)", "--env dev"}},
		{"env default", nil, []string{"--env", "production"}, [2]string{}, nil},
		{"env same", []string{"--env", "test"}, []string{"--env", "TEST"}, [2]string{}, nil},
		{"env expression", []string{"--env", "test"}, []string{"--env", "test"}, [2]string{`"test"`, "var.env"}, []string{"main.tf sets env with an expression", "leave out --env"}},
		{"max_vms", []string{"--max-vms", "2"}, []string{"--max-vms", "50"}, [2]string{}, []string{"main.tf has max_vms = 2", "--max-vms 50", "set max_vms = 50 in main.tf"}},
		{"max_vms edited", nil, []string{"--max-vms", "10"}, [2]string{"= 10\n", "= 40 # more\n"}, []string{"main.tf has max_vms = 40"}},
		{"max_vms no cap", []string{"--max-vms", "0"}, []string{"--max-vms", "0"}, [2]string{}, nil},
		{"max_vms no line", []string{"--max-vms", "0"}, []string{"--max-vms", "5"}, [2]string{}, []string{"main.tf has no max_vms line (the default is 0)"}},
		{"egress", []string{"--egress", "nat"}, []string{"--egress", "self_nat"}, [2]string{}, []string{`main.tf has egress = "nat"`, `set egress = "self_nat" in main.tf`}},
		{"egress default", nil, []string{"--egress", "external_ip"}, [2]string{}, nil},
		{"egress of a subnet", nil, []string{"--egress", "external_ip"}, [2]string{"  vendor_telemetry = true", "  vendor_telemetry = true\n  existing_subnetwork = \"projects/p/regions/r/subnetworks/s\""}, []string{"main.tf has no egress line (the default is existing)"}},
		{"no flags", []string{"--env", "test", "--max-vms", "2", "--egress", "nat"}, nil, [2]string{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, r, _ := installFakes(t, "")
			dir := t.TempDir()
			if code, s, err := installWith(t, dir, tc.first...); code != exitApproval || err != nil {
				t.Fatalf("run 1: %d %v\n%s", code, err, s)
			}
			if tc.edit[0] != "" {
				editMain(t, dir, tc.edit[0], tc.edit[1])
			}
			before, calls := readMain(t, dir), len(r.calls)
			code, s, err := installWith(t, dir, tc.second...)
			if readMain(t, dir) != before {
				t.Error("run 2 changed main.tf")
			}
			if tc.want == nil {
				if code != exitApproval || err != nil {
					t.Errorf("run 2: %d %v\n%s", code, err, s)
				}
				return
			}
			if code != 2 || err == nil {
				t.Fatalf("run 2: %d %v\n%s", code, err, s)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("no %q in %v", w, err)
				}
			}
			if len(r.calls) != calls {
				t.Errorf("run 2 made calls: %v", r.calls[calls:])
			}
		})
	}
}

// --fit-quotas writes a smaller max_vms than --max-vms. The same command
// (also approve_command) must work again, and it keeps the number of the
// user.
func TestInstallFitMaxVMsAgain(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	dir := t.TempDir()
	args := installArgs(dir, "--yes", "--json", "--max-vms", "100", "--fit-quotas")
	d, code, _, _ := runInstallJSON(t, args...)
	if code != exitApproval || !strings.Contains(d.ApproveCommand, "--max-vms 100") {
		t.Fatalf("run 1: exit %d, %+v", code, d)
	}
	if strings.Contains(readMain(t, dir), "= 100\n") || d.Settings == nil || d.Settings.MaxVMs == nil || *d.Settings.MaxVMs >= 100 {
		t.Errorf("not fitted: %+v\n%s", d.Settings, readMain(t, dir))
	}
	if d, code, _, _ := runInstallJSON(t, args...); code != exitApproval {
		t.Errorf("run 2: exit %d, %s", code, d.Reason)
	}
}

// The JSON has the settings of the install: of main.tf when it exists.
func TestInstallJSONSettings(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	dir := t.TempDir()
	check := func(d installDoc, env string, vms int, egress string) {
		t.Helper()
		s := d.Settings
		if s == nil || s.Env == nil || s.MaxVMs == nil || s.Egress == nil || *s.Env != env || *s.MaxVMs != vms || *s.Egress != egress {
			t.Errorf("settings %+v, want %s %d %s", s, env, vms, egress)
		}
	}
	d, _, _, _ := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...)
	check(d, "production", 10, "external_ip")
	d, _, _, _ = runInstallJSON(t, installArgs(dir, "--yes", "--json", "--env", "test", "--max-vms", "2", "--egress", "nat")...)
	check(d, "test", 2, "nat")
	if !strings.Contains(d.ApproveCommand, " --egress nat --env test --max-vms 2 ") {
		t.Errorf("approve_command %q", d.ApproveCommand)
	}
	d, _, _, _ = runInstallJSON(t, installArgs(dir, "--yes", "--json")...)
	check(d, "test", 2, "nat")
	editMain(t, dir, "= 2\n", "= var.cap\n")
	d, _, stdout, _ := runInstallJSON(t, installArgs(dir, "--yes", "--json")...)
	if d.Settings == nil || d.Settings.MaxVMs != nil || !strings.Contains(stdout, `"max_vms": null`) {
		t.Errorf("max_vms of an expression: %s", stdout)
	}
	d, _, _, _ = runInstallJSON(t, installArgs(dir, "--yes", "--json", "--env", "dev")...)
	if d.Settings != nil || !strings.Contains(d.Reason, `main.tf has env = "test"`) {
		t.Errorf("%+v", d)
	}
}

// egress proxy and existing need one more value that only the user has.
// main.tf has the line to set, and jobvm install stops before the plan.
func TestInstallEgressNeedsValue(t *testing.T) {
	setVersion(t, "0.2.0")
	for mode, line := range map[string]string{"proxy": "http_proxy", "existing": "existing_subnetwork"} {
		_, r, _ := installFakes(t, "")
		dir := t.TempDir()
		code, s, err := installWith(t, dir, "--egress", mode)
		if code != 1 || err != nil || !strings.Contains(s, "set "+line+" in ") || r.count("tofu plan") != 0 {
			t.Errorf("%s: %d %v\n%s", mode, code, err, s)
		}
		if !strings.Contains(readMain(t, dir), "\n  # "+line+" = \"") {
			t.Errorf("%s: no line in main.tf:\n%s", mode, readMain(t, dir))
		}
		// Still not set: the same stop. Then set: the run goes on.
		if code, s, _ := installWith(t, dir, "--egress", mode); code != 1 {
			t.Errorf("%s run 2: %d\n%s", mode, code, s)
		}
		editMain(t, dir, "  # "+line, "  "+line)
		if code, s, _ := installWith(t, dir, "--egress", mode); code != exitApproval {
			t.Errorf("%s run 3: %d\n%s", mode, code, s)
		}
	}
}

// The name of an install in the project is not free, in any region: the
// service account of its controller exists. Both commands stop with exit
// code 2 before main.tf.
func TestNameOfOtherInstall(t *testing.T) {
	setVersion(t, "0.2.0")
	f, r, _ := installFakes(t, "")
	f.get[secondSA+"jobvm-controller@"] = map[string]any{"email": "jobvm-controller@acme-ci-123.iam.gserviceaccount.com"}
	for _, args := range [][]string{installArgs(t.TempDir(), "--yes", "--env", "test"), initArgs(t.TempDir(), "--env", "test")} {
		var out bytes.Buffer
		code, err := run(context.Background(), args, &out)
		if code != 2 || err == nil {
			t.Fatalf("%s: %d %v\n%s", args[0], code, err, out.String())
		}
		for _, w := range []string{"jobvm-controller", "--name", "--env", "--dir", "jobvm init --force"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: no %q in %v", args[0], w, err)
			}
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("calls %v", r.calls)
	}
	// Another name is free. A folder with a state is the folder of the
	// install: a deleted main.tf is written again.
	r.showJSON = planOf(saChange("module.jobvm", `"create"`, "", "", ownProject, "jobvm-test"))
	if code, s, err := installWith(t, t.TempDir(), "--name", "jobvm-test", "--env", "test"); code != exitApproval {
		t.Errorf("another name: %d %v\n%s", code, err, s)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.showJSON = planOf(saChange("module.jobvm", `"update"`, ownProject, "jobvm", ownProject, "jobvm"))
	if code, s, err := installWith(t, dir); code != exitApproval {
		t.Errorf("own folder: %d %v\n%s", code, err, s)
	}
	var out bytes.Buffer
	if code, err := run(context.Background(), initArgs(t.TempDir(), "--force"), &out); code != 0 || err != nil {
		t.Errorf("init --force: %d %v\n%s", code, err, out.String())
	}
}

// jobvm init refuses an existing main.tf before a call to Google Cloud.
func TestInitExistingMainTF(t *testing.T) {
	f := newInitFake(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code, err := run(context.Background(), initArgs(dir, "--env", "test"), &out)
	if code != 2 || err == nil {
		t.Fatalf("%d %v", code, err)
	}
	for _, w := range []string{"main.tf exists", "edit", "--force", "--dir"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("no %q in %v", w, err)
		}
	}
	if len(f.calls)+len(f.enabled) != 0 {
		t.Errorf("calls %v, APIs %v", f.calls, f.enabled)
	}
}

// A BigQuery dataset ID is unique in a project: --production of an
// install with another name writes another dataset.
func TestProductionDatasetOfSecondInstall(t *testing.T) {
	for name, want := range map[string]string{"jobvm": "jobvm_billing", "jobvm-test": "jobvm_test_billing"} {
		dir := t.TempDir()
		var out bytes.Buffer
		if code, err := run(context.Background(), initArgs(dir, "--no-doctor", "--production", "--name", name), &out); code != 0 || err != nil {
			t.Fatalf("%d %v", code, err)
		}
		if !strings.Contains(readMain(t, dir), "billing_export_dataset = \""+want+"\"") {
			t.Errorf("%s: no dataset %s", name, want)
		}
	}
}

// A main.tf that jobvm did not write as it is now: comments, nested
// blocks, expressions, another module name. The settings are the values
// of the module block, or not known. They are never a wrong value.
func TestInstallSettingsOfEditedMainTF(t *testing.T) {
	setVersion(t, "0.2.0")
	const env = "  env            = \"test\"\n"
	for _, tc := range []struct {
		name, old, new string
		env            string // the env in the JSON; "": null
		flag           string // --env
		ok             bool
	}{
		{"comment after the value", env, "  env = \"dev\" # was \"test\"\n", "dev", "dev", true},
		{"block comment", env, "  /* env = \"test\"\n  env = \"x\" */\n  env = \"dev\"\n", "dev", "dev", true},
		{"nested block", env, "  worker_pools = {\n    a = {\n      env = \"test\"\n    }\n  }\n", "production", "production", true},
		{"heredoc", env, "  prerun = <<-EOT\n    env = \"test\"\n  EOT\n", "production", "production", true},
		{"null", env, "  env = null\n", "production", "production", true},
		{"capitals", env, "  env = \"Test\"\n", "test", "test", true},
		{"template", env, "  env = \"${var.stage}\"\n", "", "test", false},
		{"parentheses", env, "  env = (var.stage)\n", "", "test", false},
		{"condition", env, "  env = \"a\" == var.a ? \"test\" : \"dev\"\n", "", "test", false},
		{"function", env, "  env = lower(\"TEST\")\n", "", "test", false},
		{"windows lines", env, "  env = \"dev\"\r\n", "dev", "dev", true},
		// No module "jobvm" block: jobvm cannot read the settings.
		{"another module name", "module \"jobvm\" {", "module \"ci\" {", "", "test", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, r, _ := installFakes(t, "")
			dir := t.TempDir()
			if code, s, err := installWith(t, dir, "--env", "test"); code != exitApproval {
				t.Fatalf("run 1: %d %v\n%s", code, err, s)
			}
			editMain(t, dir, tc.old, tc.new)
			d, code, stdout, _ := runInstallJSON(t, installArgs(dir, "--yes", "--json")...)
			if code != exitApproval || d.Settings == nil {
				t.Fatalf("no flag: exit %d\n%s", code, stdout)
			}
			got := ""
			if d.Settings.Env != nil {
				got = *d.Settings.Env
			}
			if got != tc.env {
				t.Errorf("env %q, want %q", got, tc.env)
			}
			calls := len(r.calls)
			d, code, _, _ = runInstallJSON(t, installArgs(dir, "--yes", "--json", "--env", tc.flag)...)
			if tc.ok && code != exitApproval {
				t.Errorf("--env %s: exit %d, %s", tc.flag, code, d.Reason)
			}
			if !tc.ok && (code != 2 || d.Settings != nil || len(r.calls) != calls || !strings.Contains(d.Reason, "leave out --env")) {
				t.Errorf("--env %s: exit %d, %+v", tc.flag, code, d)
			}
		})
	}
}

// A stopped install goes on with the same command, also when the first
// apply failed in the middle and the service account exists already.
func TestInstallAgainAfterFailedApply(t *testing.T) {
	setVersion(t, "0.2.0")
	f, r, _ := installFakes(t, "")
	r.applyExit = 1
	dir := shownPlan(t, t.TempDir())
	args := []string{"--approve-apply", "--env", "test", "--max-vms", "2", "--egress", "nat"}
	if code, s, err := installWith(t, dir, args...); code != 2 || err == nil || !strings.Contains(err.Error(), "apply failed") {
		t.Fatalf("run 1: %d %v\n%s", code, err, s)
	}
	f.get[secondSA+"jobvm-controller@"] = map[string]any{"email": "jobvm-controller@acme-ci-123.iam.gserviceaccount.com"}
	r.applyExit, r.state = 0, []string{"module.jobvm.google_service_account.controller"}
	// The new plan has only the rest, so the user approves it again.
	r.showJSON = `{"resource_changes":[{"address":"module.jobvm.google_storage_bucket.artifacts","change":{"actions":["create"]}}]}`
	if code, s, err := installWith(t, dir, args...); code != exitApproval || err != nil {
		t.Errorf("the plan of the rest: %d %v\n%s", code, err, s)
	}
	if code, s, err := installWith(t, dir, args...); code != 0 || err != nil {
		t.Errorf("run 2: %d %v\n%s", code, err, s)
	}
	// The user deletes main.tf in the same folder (the quota text says
	// so): the folder is still the folder of the install.
	if err := os.Remove(filepath.Join(dir, "main.tf")); err != nil {
		t.Fatal(err)
	}
	ignore := filepath.Join(dir, ".gitignore")
	if err := os.WriteFile(ignore, []byte("mine\ntfplan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, s, err := installWith(t, dir, "--env", "test"); code != exitApproval {
		t.Errorf("run 3: %d %v\n%s", code, err, s)
	}
	b, err := os.ReadFile(ignore)
	if want := "mine\ntfplan\n.terraform/\n*.tfstate\n*.tfstate.*\n"; err != nil || string(b) != want {
		t.Errorf(".gitignore %q, want %q (%v)", b, want, err)
	}
}

// Without the permission to read service accounts, the command writes
// main.tf and tells the user what to check. It stops after the plan
// (TestInstallPlanNameNotKnown).
func TestNameCheckNoPermission(t *testing.T) {
	setVersion(t, "0.2.0")
	f, _, _ := installFakes(t, "")
	f.get[secondSA] = &gcpdoctor.HTTPError{Code: 403, Msg: "Permission 'iam.serviceAccounts.get' denied"}
	dir := t.TempDir()
	code, s, err := installWith(t, dir)
	if code != 1 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, s)
	}
	readMain(t, dir)
	for _, w := range []string{"name check: not done", "403", "iam.serviceAccounts.get", "make sure that no install of the project has the name \"jobvm\""} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
}

// An error before step 1 has no step number.
func TestInstallErrorBeforeStep1(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	dir := t.TempDir()
	installWith(t, dir)
	if _, _, err := installWith(t, dir, "--env", "dev"); err == nil || strings.Contains(err.Error(), "step 0") {
		t.Errorf("%v", err)
	}
}
