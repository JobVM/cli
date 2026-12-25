// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// Tests of the fixes of the CLI security audit of 2026-12-19 (findings
// A-01 to A-05, A-07). Each test was first a proof of the weak behavior;
// now it asserts the fixed behavior.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// A-01: the operator's GITHUB_TOKEN must not go to a GitHub host that
// only the install names (JOBVM_GITHUB_HOST of the controller or of the
// homelab env file). The same applies to GH_ENTERPRISE_TOKEN (review
// M2). For such a host, the CLI uses only "gh auth token --hostname". A
// host that the operator sets gets the shell token or the enterprise
// token.
func TestAuditCLITokenGoesToInstallHost(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	t.Setenv("PATH", t.TempDir()) // no gh
	t.Setenv("GITHUB_API_URL", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "operator-dotcom-token")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "")

	call := func(operatorHost, enterpriseToken string) string {
		t.Helper()
		t.Setenv("JOBVM_GITHUB_HOST", operatorHost)
		t.Setenv("GH_ENTERPRISE_TOKEN", enterpriseToken)
		got = ""
		// The install says that its GitHub host is the server (loopback
		// is the only http host that ParseHost accepts).
		h, err := cliHost(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		tok := githubToken(context.Background(), h)
		if tok == "" {
			return ""
		}
		if _, err := cliGH(h).Get(context.Background(), tok, "/user", nil); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if g := call("", ""); strings.Contains(g, "operator-dotcom-token") {
		t.Fatalf("the install host got the operator token: %q", g)
	}
	if g := call("", "ghes-token"); g != "" {
		t.Fatalf("the install host got %q; want no token (GH_ENTERPRISE_TOKEN is for an operator host only)", g)
	}
	t.Setenv("GH_ENTERPRISE_TOKEN", "")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "ghes-token-2")
	if g := call("", ""); g != "" {
		t.Fatalf("the install host got %q; want no token (GITHUB_ENTERPRISE_TOKEN is for an operator host only)", g)
	}
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "")
	if g := call(srv.URL, ""); g != "Bearer operator-dotcom-token" {
		t.Fatalf("the operator host got %q; want the operator token", g)
	}
	t.Setenv("GITHUB_TOKEN", "")
	if g := call(srv.URL, "ghes-token"); g != "Bearer ghes-token" {
		t.Fatalf("the operator host got %q; want the GH_ENTERPRISE_TOKEN", g)
	}
	t.Setenv("GITHUB_TOKEN", "operator-dotcom-token")
	// An install-only host gets the token that gh keeps for that host.
	bin := t.TempDir()
	argsFile := filepath.Join(bin, "args")
	script := "#!/bin/sh\necho \"$@\" > " + argsFile + "\necho gh-host-token\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if g := call("", "ghes-token"); g != "Bearer gh-host-token" {
		t.Fatalf("the install host got %q; want the gh token of the host", g)
	}
	h0, _ := cliHost(srv.URL)
	if a, _ := os.ReadFile(argsFile); strings.TrimSpace(string(a)) != "auth token --hostname "+h0.Name() {
		t.Fatalf("gh args %q", a)
	}
	t.Setenv("PATH", t.TempDir())
	// github.com gets the shell token.
	t.Setenv("JOBVM_GITHUB_HOST", "")
	h, _ := cliHost("")
	if tok := githubToken(context.Background(), h); tok != "operator-dotcom-token" {
		t.Fatalf("github.com token %q", tok)
	}
}

// A-02: writeFiles must not follow a symlink. It refuses a symlink
// with and without --force, and the target stays as it was.
func TestAuditWriteFilesFollowsDanglingSymlink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "install")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outside, "victim")
	if err := os.Symlink(target, filepath.Join(dir, "main.tf")); err != nil {
		t.Fatal(err)
	}
	if err := writeFiles(dir, []genFile{{"main.tf", 0o644, "written"}}, false); err == nil {
		t.Fatal("writeFiles wrote through a dangling symlink")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("target exists: %v", err)
	}

	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFiles(dir, []genFile{{"main.tf", 0o644, "again"}}, true); err == nil {
		t.Fatal("writeFiles --force wrote through a symlink")
	}
	fi, _ := os.Stat(target)
	b, _ := os.ReadFile(target)
	if string(b) != "old" || fi.Mode().Perm() != 0o600 {
		t.Fatalf("target %q mode %o changed", b, fi.Mode().Perm())
	}

	// A folder that is a symlink is refused.
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := writeFiles(link, []genFile{{"main.tf", 0o644, "x"}}, true); err == nil {
		t.Fatal("writeFiles wrote into a symlink folder")
	}

	// A real file: --force replaces it, with the mode of the file.
	real := filepath.Join(root, "real")
	if err := writeFiles(real, []genFile{{"jobvm.env", 0o600, "a"}}, false); err != nil {
		t.Fatal(err)
	}
	if err := writeFiles(real, []genFile{{"jobvm.env", 0o600, "b"}}, false); err == nil {
		t.Fatal("no --force: want an error for an existing file")
	}
	if err := writeFiles(real, []genFile{{"jobvm.env", 0o600, "b"}}, true); err != nil {
		t.Fatal(err)
	}
	fi, _ = os.Stat(filepath.Join(real, "jobvm.env"))
	b, _ = os.ReadFile(filepath.Join(real, "jobvm.env"))
	if string(b) != "b" || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %q mode %o", b, fi.Mode().Perm())
	}
	if ents, _ := os.ReadDir(real); len(ents) != 1 {
		t.Fatalf("temporary files stay: %v", ents)
	}
}

// A-03: jobvm upgrade must not write a raw --controller-image into
// main.tf. The flag check refuses a value that is not an image
// reference, and rewriteMainTF writes the line with the HCL escape.
func TestAuditUpgradeImageNotEscaped(t *testing.T) {
	src := "module \"jobvm\" {\n  source = \"git::https://x/m.git?ref=v1.0.0\"\n  controller_image = \"r/i:1.0.0\"\n}\n"
	img := `r/i:1.1.0" # ${file("/etc/hostname")}`
	nt, _, notes := rewriteMainTF(src, "1.1.0", img)
	if strings.Contains(nt, `${file(`) || strings.Contains(nt, "1.1.0\" #") {
		t.Fatalf("main.tf:\n%s", nt)
	}
	if len(notes) == 0 {
		t.Fatal("no note for a bad image")
	}
	nt, _, _ = rewriteMainTF(src, "1.1.0", "r/i:1.1.0")
	if !strings.Contains(nt, `controller_image = "r/i:1.1.0"`) {
		t.Fatalf("main.tf:\n%s", nt)
	}
	code, err := upgradeCmd(context.Background(), []string{"--to", "1.1.0", "--project", "my-proj-1", "--controller-image", img}, io.Discard)
	if code != 2 || err == nil || !strings.Contains(err.Error(), "--controller-image") {
		t.Fatalf("upgrade accepted the image: %d %v", code, err)
	}
	for _, ok := range []string{"us-central1-docker.pkg.dev/p/jobvm/controller:1.1.0", "ghcr.io/jobvm/controller@sha256:" + strings.Repeat("a", 64), "localhost:5000/c:v1"} {
		if err := checkImageRef("--controller-image", ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

// A-04: jobvm init --provider homelab must refuse an --app-key-file
// value with a new line: it would add a setting to jobvm.env.
func TestAuditHomelabEnvLineInjection(t *testing.T) {
	for _, k := range []string{"/etc/jobvm/k.pem\nJOBVM_ALLOWED_PUBLIC_REPOS=evil/repo", "/etc/jobvm/k.pem\r", "k.pem"} {
		o := &initOpts{Provider: "homelab", Owner: "acme", Auth: "app", InstanceType: "virtual-machine", AppKeyFile: k}
		if err := o.complete(); err == nil {
			t.Fatalf("%q: complete accepted it", k)
		}
	}
	o := &initOpts{Provider: "homelab", Owner: "acme", Auth: "app", InstanceType: "virtual-machine", AppKeyFile: "/etc/jobvm/github-app.pem"}
	if err := o.complete(); err != nil {
		t.Fatal(err)
	}
}

// A-05: --token-secret and --controller-image must not go raw into a
// next step command, which docs/ai tells an agent to run.
func TestAuditNextStepUnquotedTokenSecret(t *testing.T) {
	o := &initOpts{Provider: "gcp", Project: "my-proj-1", Owner: "acme", Auth: "token",
		Name: "jobvm", IaC: "tofu", Dir: "jobvm-install", NoDoctor: true,
		TokenSecret: "s;touch${IFS}/tmp/pwned;#"}
	if err := o.complete(); err == nil || !strings.Contains(err.Error(), "--token-secret") {
		t.Fatalf("complete accepted the token secret: %v", err)
	}
	o = &initOpts{Provider: "gcp", Project: "my-proj-1", Owner: "acme", Auth: "app",
		Name: "jobvm", IaC: "tofu", Dir: "jobvm-install", NoDoctor: true,
		ControllerImage: "r.example/a/b:1;touch${IFS}/tmp/pwned"}
	if err := o.complete(); err == nil || !strings.Contains(err.Error(), "--controller-image") {
		t.Fatalf("complete accepted the image: %v", err)
	}
	o = &initOpts{Provider: "gcp", Project: "my-proj-1", Owner: "acme", Auth: "token",
		Name: "jobvm", IaC: "tofu", Dir: "jobvm-install", NoDoctor: true, TokenSecret: "my_secret-1"}
	if err := o.complete(); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range o.nextSteps() {
		if strings.Contains(s, "gcloud secrets create my_secret-1 --data-file=- --project=my-proj-1") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no token secret step: %q", o.nextSteps())
	}
}

// A-07: jobvm doctor --json puts its output through the secret scrub.
func TestAuditDoctorJSONScrub(t *testing.T) {
	tok := "ghp_" + strings.Repeat("A", 36)
	d := core.Doc{Checks: []core.Report{{ID: "x.y", Result: provider.Result{Status: provider.Fail,
		Reason: "token " + tok + " at https://u:pw123456@proxy.example:3128"}}}}
	var b strings.Builder
	if err := writeDoctorJSON(&b, d); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), tok) || strings.Contains(b.String(), "pw123456") {
		t.Fatalf("doctor JSON has a secret:\n%s", b.String())
	}
	var back map[string]any
	if err := json.Unmarshal([]byte(b.String()), &back); err != nil {
		t.Fatalf("scrubbed JSON does not parse: %v", err)
	}
}

// Review M1: the scrub works on the strings, not on the encoded JSON.
// On the encoded text, `key=abcdef\"` lost its backslash, and the JSON
// did not parse.
func TestAuditDoctorJSONScrubKeepsEscapes(t *testing.T) {
	d := core.Doc{Next: `retry: GET "https://x/n?key=nextsecret1": 403`,
		Checks: []core.Report{{ID: "x.y", Title: "t", Result: provider.Result{Status: provider.Fail,
			Reason:  `GET "https://x/a?key=abcdef": 403`,
			Fix:     `set secret=abcd" again`,
			Details: []string{`secret=abcd"`, "plain line"}}}}}
	var b strings.Builder
	if err := writeDoctorJSON(&b, d); err != nil {
		t.Fatal(err)
	}
	var back core.Doc
	if err := json.Unmarshal([]byte(b.String()), &back); err != nil {
		t.Fatalf("scrubbed JSON does not parse: %v\n%s", err, b.String())
	}
	for _, sec := range []string{"abcdef", "abcd", "nextsecret1"} {
		if strings.Contains(b.String(), sec) {
			t.Errorf("doctor JSON has the secret %q:\n%s", sec, b.String())
		}
	}
	r := back.Checks[0]
	if !strings.Contains(r.Reason, "key=[REDACTED]") || r.Details[1] != "plain line" {
		t.Errorf("unexpected scrub result: %+v", r)
	}
	if d.Checks[0].Reason != `GET "https://x/a?key=abcdef": 403` {
		t.Error("scrubDoc changed the input document")
	}
}

// The short form of a check goes through the scrub too, each text field.
func TestAuditDoctorJSONScrubShortForm(t *testing.T) {
	tok := "ghp_" + strings.Repeat("B", 36)
	x := "x " + tok
	in := provider.Item{Name: x, Where: x, ID: x, Problem: x, Now: x, Want: x, Command: x, Note: x}
	d := core.Doc{Checks: []core.Report{{ID: "x.y", Result: provider.Result{Status: provider.Fail, Headline: x, Impact: x, Steps: []string{x}, Items: []provider.Item{in}}}}}
	var b strings.Builder
	if err := writeDoctorJSON(&b, d); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), tok) || strings.Count(b.String(), "x [") != 11 {
		t.Errorf("a field has the token, or a field is not there:\n%s", b.String())
	}
	if d.Checks[0].Items[0].Name != x || d.Checks[0].Steps[0] != x {
		t.Error("scrubDoc changed the input document")
	}
}
