// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// runInstallJSON runs the command and decodes stdout. stdout must hold
// one JSON object and nothing else.
func runInstallJSON(t *testing.T, args ...string) (doc installDoc, code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	old := installStderr
	t.Cleanup(func() { installStderr = old })
	installStderr = &errOut
	code, _ = run(context.Background(), args, &out)
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.String())
	}
	if _, err := dec.Token(); err != io.EOF {
		t.Errorf("more than one JSON object on stdout:\n%s", out.String())
	}
	if doc.ExitCode != code || doc.OK != (code == 0) || doc.ExitMeaning != exitMeanings[code] || doc.ExitMeaning == "" {
		t.Errorf("exit %d, JSON %+v", code, doc)
	}
	// Only the approval stop has approve_command. It has no next_command,
	// and a refusal has none too: the same command stops again.
	stop := code == exitApproval
	none := stop || (code == 2 && strings.HasPrefix(doc.Reason, "refused: "))
	if stop != (doc.ApproveCommand != "") || none != (doc.NextCommand == "") || none != !strings.Contains(out.String(), `"next_command"`) {
		t.Errorf("exit %d, next_command %q, approve_command %q", code, doc.NextCommand, doc.ApproveCommand)
	}
	// The JSON stands alone: it does not point to lines of the text output.
	for _, s := range append([]string{doc.Reason, doc.Next}, doc.Details...) {
		if strings.Contains(s, " above") {
			t.Errorf("%q points to the text output", s)
		}
	}
	return doc, code, out.String(), errOut.String()
}

func TestInstallJSONDone(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	dir := shownPlan(t, t.TempDir())
	d, code, stdout, stderr := runInstallJSON(t, installArgs(dir, "--yes", "--approve-apply", "--json")...)
	if code != 0 || d.Status != "done" || d.Step != (installStep{8, 8, "github-app", "the GitHub App (in your browser)"}) {
		t.Errorf("exit %d, %+v", code, d)
	}
	if d.Provider != "gcp" || d.Name != "jobvm" || d.Plan != nil {
		t.Errorf("%+v", d)
	}
	if d.NextCommand != "jobvm doctor --provider gcp --project acme-ci-123 --region us-central1 --stage github --repo acme/REPO --json" {
		t.Errorf("next_command %q", d.NextCommand)
	}
	for _, w := range []string{"For the user", "output -raw setup_url", "Create the GitHub App"} {
		if !strings.Contains(d.Next, w) {
			t.Errorf("no %q in next_step %q", w, d.Next)
		}
	}
	// The WARN of the preflight is in checks, in the doctor format.
	if len(d.Checks) != 1 || d.Checks[0].ID != "pre.gcp.billing" || d.Checks[0].Status != provider.Warn {
		t.Errorf("checks %+v", d.Checks)
	}
	if strings.Contains(stdout, "Step 1/8") || !strings.Contains(stderr, "Step 1/8") || !strings.Contains(stderr, "Step 8/8") {
		t.Errorf("the text is not on stderr only:\n%s\n---\n%s", stdout, stderr)
	}
}

func TestInstallJSONApproval(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	r.showJSON = `{"resource_changes":[
	 {"address":"a.x","change":{"actions":["create"]}},
	 {"address":"a.y","change":{"actions":["update"]}},
	 {"address":"a.z","change":{"actions":["delete"]}},
	 {"address":"a.w","change":{"actions":["delete","create"]}}]}`
	dir := filepath.Join(t.TempDir(), "my install")
	args := installArgs(dir, "--yes", "--json", "--fit-quotas=nat", "--iac", "tofu")
	d, code, _, _ := runInstallJSON(t, args...)
	if code != exitApproval || d.Status != "approval_required" || d.Step.ID != "apply" || d.Step.Number != 6 {
		t.Fatalf("exit %d, %+v", code, d)
	}
	if d.Plan == nil {
		t.Fatal("no plan")
	}
	if d.Plan.File != filepath.Join(dir, "tfplan") {
		t.Errorf("plan file %q", d.Plan.File)
	}
	for k, n := range map[string]int{"add": 1, "change": 1, "destroy": 1, "replace": 1} {
		if got, ok := d.Plan.Summary[k]; !ok || got != n {
			t.Errorf("plan summary %v, want %s = %d", d.Plan.Summary, k, n)
		}
	}
	if strings.Join(d.Plan.Cautions, ";") != "a.z (destroy);a.w (replace)" {
		t.Errorf("cautions %q", d.Plan.Cautions)
	}
	want := "jobvm install --project acme-ci-123 --region us-central1 --owner acme --dir '" + dir + "' --fit-quotas=nat --iac tofu --yes --json --approve-apply"
	if d.ApproveCommand != want {
		t.Errorf("approve_command\n%s, want\n%s", d.ApproveCommand, want)
	}
	if !strings.Contains(d.Next, "Only after a clear yes") {
		t.Errorf("next_step %q", d.Next)
	}
	if r.count("tofu apply") != 0 {
		t.Error("applied")
	}

	// A plan that differs is an approval stop too. The flag is there one time.
	r.showJSON = planJSON
	d, code, _, _ = runInstallJSON(t, append(args, "--approve-apply")...)
	if code != exitApproval || d.Plan == nil || d.Plan.Summary["add"] != 3 || len(d.Plan.Cautions) != 0 ||
		strings.Count(d.ApproveCommand, "--approve-apply") != 1 || !strings.Contains(d.Reason, "differs") {
		t.Errorf("exit %d, %+v", code, d)
	}
}

// A plan that jobvm install cannot read is a stop: the plan check did not
// run. The next step for a person names plain Terraform.
func TestInstallJSONPlanNotRead(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "yes\n")
	r.showJSON = "not JSON"
	for _, extra := range [][]string{nil, {"--approve-apply"}} {
		dir := t.TempDir()
		d, code, stdout, _ := runInstallJSON(t, installArgs(dir, append(extra, "--yes", "--json")...)...)
		if code != 2 || d.Plan != nil || d.ApproveCommand != "" || d.NextCommand != "" ||
			!strings.Contains(d.Reason, "cannot read the plan") || !strings.Contains(d.Next, "tofu -chdir="+dir+" apply") {
			t.Errorf("exit %d:\n%s", code, stdout)
		}
	}
	if r.count("tofu apply") != 0 {
		t.Error("applied")
	}
}

func TestInstallJSONStopped(t *testing.T) {
	setVersion(t, "dev")
	_, _, f := installFakes(t, "")
	f.pre = doc(rep("pre.gcp.apis", provider.Pass, "on"), rep("pre.gcp.controller-image", provider.Fail, "no image"))
	d, code, _, _ := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...)
	if code != 1 || d.Status != "stopped" || d.Step.ID != "preflight" || len(d.Checks) != 1 || d.Checks[0].Fix == "" {
		t.Errorf("exit %d, %+v", code, d)
	}
	if !strings.Contains(strings.Join(d.Details, "\n"), "Build and push the controller image") {
		t.Errorf("details %q", d.Details)
	}
	if strings.Contains(d.NextCommand, "--approve-apply") || !strings.HasPrefix(d.NextCommand, "jobvm install ") {
		t.Errorf("next_command %q", d.NextCommand)
	}

	// A FAIL of the deployed stage.
	setVersion(t, "0.2.0")
	_, _, f = installFakes(t, "")
	f.deployed = []core.Doc{doc(rep("gcp.installs", provider.Fail, "same env"))}
	d, code, _, _ = runInstallJSON(t, installArgs(shownPlan(t, t.TempDir()), "--yes", "--approve-apply", "--json")...)
	if code != 1 || d.Step.ID != "wait" || d.Checks[len(d.Checks)-1].ID != "gcp.installs" || !strings.Contains(d.Reason, "gcp.installs") {
		t.Errorf("exit %d, %+v", code, d)
	}
}

// Each error is JSON too, also an error before step 1.
func TestInstallJSONErrors(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, tc := range []struct {
		name   string
		args   []string
		bins   []string
		reason string
	}{
		{"unknown flag before --json", []string{"install", "--nope", "--json"}, []string{"tofu"}, "-nope"},
		{"argument", []string{"install", "--json", "extra"}, []string{"tofu"}, "unexpected argument"},
		{"no owner", []string{"install", "--json=true", "--project", "acme-ci-123"}, []string{"tofu"}, "--owner is required"},
		{"no tool", []string{"install", "-json", "--project", "acme-ci-123", "--owner", "acme"}, nil, "no terraform or tofu"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakes(t, "")
			onPath(t, tc.bins...)
			d, code, _, _ := runInstallJSON(t, tc.args...)
			if code != 2 || d.Status != "error" || d.Step.ID != "start" || !strings.Contains(d.Reason, tc.reason) || d.NextCommand != "jobvm install -h" {
				t.Errorf("exit %d, %+v", code, d)
			}
		})
	}

	_, r, _ := installFakes(t, "")
	r.applyExit = 1
	d, code, _, _ := runInstallJSON(t, installArgs(shownPlan(t, t.TempDir()), "--yes", "--approve-apply", "--json")...)
	if code != 2 || d.Status != "error" || d.Step.ID != "apply" || d.Plan != nil || !strings.Contains(strings.Join(d.Details, "\n"), "Error 403") {
		t.Errorf("exit %d, %+v", code, d)
	}
}

// leakRunner is a tool that fails in one command and prints secrets.
type leakRunner struct {
	*fakeRunner
	cmd, text string
}

func (l leakRunner) Run(ctx context.Context, dir string, env []string, stdout, stderr io.Writer, name string, args ...string) (int, error) {
	if args[0] == l.cmd {
		_, _ = io.WriteString(stderr, l.text)
		return 1, nil
	}
	return l.fakeRunner.Run(ctx, dir, env, stdout, stderr, name, args...)
}

// No token, key or secret value is on stdout or on stderr, whatever the
// source is: the plan, the tool output, a check, an error or a flag.
func TestInstallJSONNoSecret(t *testing.T) {
	setVersion(t, "0.2.0")
	const (
		ghToken  = "ghp_0123456789abcdefABCDEF0123456789abcd"
		gcpToken = "ya29.a0AfB_byC-secretsecretsecret"
		password = "hunter2hunter2"
	)
	keyLine := strings.Repeat("MIIEvQIBADANBg9w", 4)
	// The key is longer than the lines that the CLI prints: the BEGIN
	// line is cut off.
	key := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat(keyLine+"\n", 40) + "-----END PRIVATE KEY-----\n"
	leak := "Error: token " + gcpToken + "\nurl https://user:" + password + "@example.com/x\nsetup_token = \"" + password + "\"\n" + key + "Error: the end\n"
	check := func(t *testing.T, stdout, stderr string) {
		t.Helper()
		for _, s := range []string{ghToken, gcpToken, password, keyLine} {
			if strings.Contains(stdout, s) {
				t.Errorf("%q on stdout:\n%s", s, stdout)
			}
			if strings.Contains(stderr, s) {
				t.Errorf("%q on stderr:\n%s", s, stderr)
			}
		}
	}
	for _, cmd := range []string{"init", "plan", "apply"} {
		t.Run("tool output of "+cmd, func(t *testing.T) {
			_, r, _ := installFakes(t, "")
			installRunner = leakRunner{r, cmd, leak}
			d, code, stdout, stderr := runInstallJSON(t, installArgs(shownPlan(t, t.TempDir()), "--yes", "--approve-apply", "--json")...)
			if code != 2 || !strings.Contains(strings.Join(d.Details, "\n"), "Error: the end") {
				t.Errorf("exit %d, details %q", code, d.Details)
			}
			check(t, stdout, stderr)
		})
	}
	t.Run("gcloud token and plan values", func(t *testing.T) {
		_, r, _ := installFakes(t, "")
		fakeCreds(t, false, gcpToken, nil)
		r.showJSON = `{"resource_changes":[{"address":"a.x[\"` + ghToken + `\"]","change":{"actions":["delete"],
		 "before":{"secret_data":"` + password + `"},"before_sensitive":{"secret_data":true}}}]}`
		_, code, stdout, stderr := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...)
		if code != exitApproval {
			t.Errorf("exit %d", code)
		}
		check(t, stdout, stderr)
	})
	t.Run("a check", func(t *testing.T) {
		_, _, f := installFakes(t, "")
		c := rep("pre.gcp.apis", provider.Fail, "bad credential "+ghToken)
		c.Fix, c.Details = "use "+gcpToken, []string{"password=" + password}
		f.pre = doc(c)
		_, code, stdout, stderr := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...)
		if code != 1 {
			t.Errorf("exit %d", code)
		}
		check(t, stdout, stderr)
	})
	t.Run("a flag", func(t *testing.T) {
		installFakes(t, "")
		args := []string{"install", "--json", "--project", "acme-ci-123", "--owner", ghToken + "/x"}
		_, code, stdout, stderr := runInstallJSON(t, args...)
		if code != 2 {
			t.Errorf("exit %d", code)
		}
		check(t, stdout, stderr)
		// The error that main prints on stderr.
		if _, err := run(context.Background(), args, io.Discard); err == nil || strings.Contains(err.Error(), ghToken) {
			t.Errorf("error %v", err)
		}
		// The next command repeats the flags.
		_, _, stdout, stderr = runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json",
			"--module-source", "git::https://user:"+password+"@example.com/m.git?ref=v1")...)
		check(t, stdout, stderr)
	})
}

// Without --json, stdout has the text and stderr has nothing.
func TestInstallTextOnStdout(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	var out, errOut bytes.Buffer
	old := installStderr
	t.Cleanup(func() { installStderr = old })
	installStderr = &errOut
	code, err := run(context.Background(), installArgs(t.TempDir(), "--yes", "--json=false"), &out)
	if code != exitApproval || err != nil || errOut.Len() != 0 || !strings.Contains(out.String(), "Stopped at step 6/8 for approval") || strings.Contains(out.String(), `"exit_code"`) {
		t.Errorf("exit %d %v\n%s\n---\n%s", code, err, out.String(), errOut.String())
	}
}

// -h with --json: the help is on stderr, and it is not an error.
func TestInstallJSONHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	old := installStderr
	t.Cleanup(func() { installStderr = old })
	installStderr = &errOut
	code, err := run(context.Background(), []string{"install", "--json", "-h"}, &out)
	if code != 0 || err != nil || out.Len() != 0 || !strings.Contains(errOut.String(), "Exit codes:") {
		t.Errorf("exit %d %v\n%s\n---\n%s", code, err, out.String(), errOut.String())
	}
}

// blockedStdin is an open stdin that never gives a line, for example the
// stdin that an agent inherits.
type blockedStdin struct{ t *testing.T }

func (b blockedStdin) Read([]byte) (int, error) {
	b.t.Error("jobvm install --json reads stdin")
	return 0, io.EOF
}

// --json asks no question: it does not wait for input.
func TestInstallJSONNoPrompt(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	stdin = blockedStdin{t}
	if _, code, _, _ := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...); code != exitApproval {
		t.Errorf("with --yes: exit %d", code)
	}
	for _, args := range [][]string{{"--json"}, {"--json", "--state-bucket", "acme-state"}} {
		installFakes(t, "")
		stdin = blockedStdin{t}
		d, code, _, _ := runInstallJSON(t, installArgs(t.TempDir(), args...)...)
		if code != 1 || !strings.Contains(d.Next, "--yes") {
			t.Errorf("%v: exit %d, %+v", args, code, d)
		}
	}
	// An answer on stdin does not approve the plan.
	_, r, _ := installFakes(t, "yes\nyes\n")
	if _, code, _, _ := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...); code != exitApproval || r.count("tofu apply") != 0 {
		t.Errorf("exit %d, applies %d", code, r.count("tofu apply"))
	}
}

// panicRunner is a bug in a step.
type panicRunner struct{}

func (panicRunner) Run(context.Context, string, []string, io.Writer, io.Writer, string, ...string) (int, error) {
	panic("broken ghp_0123456789abcdefABCDEF0123456789abcd")
}

// A panic is an error in the JSON, with the scrub.
func TestInstallJSONPanic(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	installRunner = panicRunner{}
	d, code, stdout, stderr := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...)
	if code != 2 || d.Status != "error" || d.Step.ID != "plan" || !strings.Contains(d.Reason, "internal error: broken") {
		t.Errorf("exit %d, %+v", code, d)
	}
	if strings.Contains(stdout+stderr, "ghp_") || !strings.Contains(stderr, "goroutine") {
		t.Errorf("a secret, or no stack:\n%s\n---\n%s", stdout, stderr)
	}
}

// A resource that leaves the state without a delete ("removed" blocks) is
// in no count, so it must be in the cautions.
func TestInstallJSONForget(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	r.showJSON = `{"resource_changes":[
	 {"address":"a.f","change":{"actions":["forget"]}},
	 {"address":"a.g","change":{"actions":["create","forget"]}},
	 {"address":"a.n","change":{"actions":["no-op"]}},
	 {"address":"data.r","change":{"actions":["read"]}}]}`
	d, _, _, _ := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...)
	if d.Plan == nil || strings.Join(d.Plan.Cautions, ";") != "a.f (forget);a.g (create,forget)" {
		t.Errorf("%+v", d.Plan)
	}
}

// main.tf of another install: the same flags give the same error, so
// next_command does not repeat them.
func TestInstallJSONOtherFolder(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	dir := t.TempDir()
	runInstallJSON(t, installArgs(dir, "--yes", "--json")...)
	d, code, _, _ := runInstallJSON(t, installArgs(dir, "--yes", "--json", "--region", "europe-west1")...)
	if code != 2 || d.Step.ID != "start" || d.NextCommand != "jobvm install -h" || !strings.Contains(d.Next, "fix the flags") {
		t.Errorf("exit %d, %+v", code, d)
	}
}

// The commands work in a shell for a folder with a space, a quote or "~".
func TestInstallJSONQuote(t *testing.T) {
	setVersion(t, "0.2.0")
	t.Chdir(t.TempDir())
	for dir, quoted := range map[string]string{"my 'x' $(id)": `'my '\''x'\'' $(id)'`, "~/jobvm": "'~/jobvm'"} {
		installFakes(t, "")
		d, _, _, _ := runInstallJSON(t, installArgs(dir, "--yes", "--json")...)
		if !strings.Contains(d.ApproveCommand, "--dir "+quoted+" ") || !strings.Contains(d.Next, "-chdir="+quoted+" show") {
			t.Errorf("%s: %s\n%s", dir, d.ApproveCommand, d.Next)
		}
		// The doctor command of the wait.
		_, _, f := installFakes(t, "")
		installDoctor = func(ctx context.Context, args []string, out io.Writer) (int, error) {
			if slices.Contains(args, "deployed") {
				return 2, errors.New("no answer")
			}
			return f.run(ctx, args, out)
		}
		d, code, _, _ := runInstallJSON(t, installArgs(shownPlan(t, dir), "--yes", "--approve-apply", "--json")...)
		if code != 1 || !strings.HasSuffix(d.Reason, "--tf "+quoted) {
			t.Errorf("%s: exit %d, %s", dir, code, d.Reason)
		}
	}
}

// The scrub can remove a part of a command. The JSON tells it.
func TestInstallJSONScrubbedCommand(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	d, _, _, _ := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json",
		"--module-source", "git::https://user:hunter2hunter2@example.com/m.git?ref=v1")...)
	if !strings.Contains(d.ApproveCommand, "[REDACTED]") || !strings.Contains(d.Next, "replace [REDACTED]") {
		t.Errorf("%s\n%s", d.ApproveCommand, d.Next)
	}
}
