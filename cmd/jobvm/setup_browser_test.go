// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

const (
	setupTok  = "AbCdEfGhIjKlMnOpQrStUvWxYz012345"
	setupHost = "jobvm-controller-123.us-central1.run.app"
	setupOut  = "https://" + setupHost + "/setup#token=" + setupTok
)

// setupFake is a person at a terminal with a native browser, and an install
// with no GitHub App.
type setupFake struct {
	f      *initFake
	run    *outputRunner
	env    map[string]string
	opened []string // the pages that the browser got
	cache  string
	pause  func(n int) // the n-th wait
}

// outputRunner adds the output setup_url to fakeRunner.
type outputRunner struct {
	*fakeRunner
	out  string
	code int
}

func (r *outputRunner) Run(ctx context.Context, dir string, env []string, stdout, stderr io.Writer, name string, args ...string) (int, error) {
	if args[0] != "output" {
		return r.fakeRunner.Run(ctx, dir, env, stdout, stderr, name, args...)
	}
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	fmt.Fprint(stdout, r.out)
	if r.code != 0 {
		fmt.Fprint(stderr, "Error: a bad state "+setupTok)
	}
	return r.code, nil
}

const secretURL = "https://secretmanager.googleapis.com/v1/projects/acme-ci-123/secrets/jobvm-github-app/versions"

// setVersions sets the number of versions and the value of the App secret.
func (s *setupFake) setVersions(n int, value string) {
	var vs []any
	for k := n; k > 0; k-- {
		vs = append(vs, map[string]any{"name": fmt.Sprintf("projects/1/secrets/jobvm-github-app/versions/%d", k)})
	}
	s.f.get[secretURL+"?"] = map[string]any{"versions": vs}
	s.f.get[secretURL+"/latest:access"] = map[string]any{"payload": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte(value))}}
}

func (s *setupFake) setService() {
	env := []any{map[string]any{"name": "JOBVM_GITHUB_APP", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "jobvm-github-app", "version": "latest"}}}}
	for k, v := range s.env {
		env = append(env, map[string]any{"name": k, "value": v})
	}
	s.f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services/jobvm-controller"] = map[string]any{
		"name": "jobvm-controller", "uri": "https://jobvm-controller-abc-uc.a.run.app", "urls": []any{"https://" + setupHost},
		"template": map[string]any{"containers": []any{map[string]any{"env": env}}},
	}
}

func newSetupFake(t *testing.T, input string) *setupFake {
	t.Helper()
	f, r, d := installFakes(t, input)
	s := &setupFake{f: f, run: &outputRunner{fakeRunner: r, out: setupOut}, cache: privateCache(t),
		env: map[string]string{"JOBVM_SETUP_PAGE": "auto", "JOBVM_ALLOWED_OWNERS": "acme", "JOBVM_SETUP_TOKEN_EXPIRES": time.Now().Add(time.Hour).Format(time.RFC3339)}}
	installRunner = s.run
	installDoctor = func(ctx context.Context, args []string, out io.Writer) (int, error) {
		if strings.Contains(strings.Join(args, " "), "--stage github") {
			d.stages = append(d.stages, "github "+strings.Join(args, " "))
			return 0, core.WriteDoc(out, doc(rep("gh.auth", provider.Pass, "App jobvm-acme, 1 installations")))
		}
		return d.run(ctx, args, out)
	}
	s.setService()
	s.setVersions(1, "{}")
	for _, v := range append([]string{"SSH_CONNECTION", "SSH_TTY", "SNAP", "FLATPAK_ID", "JOBVM_GITHUB_HOST"}, agentVars...) {
		t.Setenv(v, "")
	}
	t.Setenv("DISPLAY", ":0")
	nativeBrowser(t)
	oldT, oldO, oldOpen, oldX, oldOS, oldP := atTerminal, stdoutIsTerminal, openFile, xdgDefault, browserOS, setupPause
	t.Cleanup(func() {
		atTerminal, stdoutIsTerminal, openFile, xdgDefault, browserOS, setupPause = oldT, oldO, oldOpen, oldX, oldOS, oldP
	})
	yes := func() bool { return true }
	atTerminal, stdoutIsTerminal, browserOS = yes, yes, "linux"
	xdgDefault = func(context.Context, string) (string, error) { return "browser.desktop", nil }
	openFile = func(p string) error {
		if strings.Contains(p, setupTok) || strings.Contains(p, "http") {
			t.Errorf("the arguments of the browser have the address: %s", p)
		}
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("the page: %v %v", fi, err)
		}
		if di, err := os.Stat(filepath.Dir(p)); err != nil || di.Mode().Perm() != 0o700 {
			t.Errorf("the folder of the page: %v %v", di, err)
		}
		b, _ := os.ReadFile(p)
		s.opened = append(s.opened, string(b))
		return nil
	}
	n := 0
	setupPause = func(ctx context.Context, _ time.Duration) error {
		n++
		if s.pause != nil {
			s.pause(n)
		}
		return ctx.Err()
	}
	return s
}

// privateCache is a cache folder that is not in /tmp.
func privateCache(t *testing.T) string {
	t.Helper()
	base := ""
	user, err := os.UserCacheDir()
	if err == nil {
		_ = os.MkdirAll(user, 0o700)
	}
	for _, d := range []string{user, "/run/user/" + fmt.Sprint(os.Getuid())} {
		if base, err = os.MkdirTemp(d, "jobvm-test-cache-"); err == nil {
			break
		}
	}
	if err != nil || base == "" {
		t.Skip("no folder outside of /tmp")
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	t.Setenv("XDG_CACHE_HOME", base)
	if _, err := privateBase(); err != nil {
		t.Skip("no private folder in this test place: ", err)
	}
	return base
}

func nativeBrowser(t *testing.T) (desktop, bin string) {
	t.Helper()
	d := t.TempDir()
	bin = filepath.Join(d, "browser")
	desktop = filepath.Join(d, "applications", "browser.desktop")
	if err := os.MkdirAll(filepath.Dir(desktop), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("\x7fELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(desktop, []byte("[Desktop Entry]\nExec="+bin+" %U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", d)
	return desktop, bin
}

func (s *setupFake) install(t *testing.T, extra ...string) (int, string) {
	t.Helper()
	dir := shownPlan(t, t.TempDir())
	setVersion(t, "0.2.0")
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(dir, append([]string{"--approve-apply"}, extra...)...), &out)
	txt := out.String()
	if err != nil {
		txt += err.Error()
	}
	if strings.Contains(txt, setupTok) {
		t.Errorf("the output has the setup token:\n%s", txt)
	}
	if left, _ := filepath.Glob(filepath.Join(s.cache, "jobvm", "*")); len(left) > 0 {
		t.Errorf("private files stay: %v", left)
	}
	return code, txt
}

const appJSON = `[{"app_id":77,"slug":"jobvm-acme","private_key":"KEY","owner":"Acme"}]`

// The full way: open the page, the App comes, one check, the first job.
func TestSetupOpensPage(t *testing.T) {
	s := newSetupFake(t, "y\ny\nbad name!\nacme/web\n")
	s.pause = func(n int) {
		switch n {
		case 2:
			s.setVersions(2, appJSON)
		case 4:
			s.f.logs["runner.started"] = []map[string]any{{"timestamp": time.Now().Format(time.RFC3339),
				"jsonPayload": map[string]any{"jobvm_event": 1, "message": "runner.started", "event": "runner.started", "job_id": "4242", "repo": "acme/web"}}}
		}
	}
	code, out := s.install(t)
	if code != 0 || len(s.opened) != 1 {
		t.Fatalf("%d, %d pages\n%s", code, len(s.opened), out)
	}
	page := s.opened[0]
	if !strings.Contains(page, `location.replace("`+setupOut+`")`) || !strings.Contains(page, "default-src 'none'; script-src 'sha256-") ||
		strings.Count(page, setupTok) != 1 {
		t.Errorf("page:\n%s", page)
	}
	for _, w := range []string{"GitHub App: jobvm-acme (ID 77) of Acme", "is not the name of a repository", "https://github.com/acme/web/new/HEAD?", "The job 4242 started"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in:\n%s", w, out)
		}
	}
	if strings.Contains(out, "KEY") {
		t.Error("the output has the App key")
	}
}

// Each case keeps the browser closed and prints the steps.
func TestSetupPageStaysClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		set   func(t *testing.T, s *setupFake)
		extra []string
		want  string
	}{
		"no terminal":    {set: func(*testing.T, *setupFake) { atTerminal = func() bool { return false } }},
		"output in file": {set: func(*testing.T, *setupFake) { stdoutIsTerminal = func() bool { return false } }},
		"--yes":          {extra: []string{"--yes"}},
		"--no-browser":   {extra: []string{"--no-browser"}, want: "--no-browser is given"},
		"variable":       {set: func(t *testing.T, _ *setupFake) { t.Setenv("JOBVM_NO_BROWSER", "1") }},
		"agent":          {set: func(t *testing.T, _ *setupFake) { t.Setenv("CLAUDECODE", "1") }},
		"ssh":            {set: func(t *testing.T, _ *setupFake) { t.Setenv("SSH_CONNECTION", "x") }, want: "another computer"},
		"no desktop":     {set: func(t *testing.T, _ *setupFake) { t.Setenv("DISPLAY", ""); t.Setenv("WAYLAND_DISPLAY", "") }, want: "no desktop"},
		"macOS":          {set: func(*testing.T, *setupFake) { browserOS = "darwin" }, want: "cannot check which program"},
		"editor for HTML": {set: func(*testing.T, *setupFake) {
			xdgDefault = func(_ context.Context, typ string) (string, error) {
				return strings.ReplaceAll(typ, "/", "-") + ".desktop", nil
			}
		}, want: "another program"},
		"page is on":      {set: func(_ *testing.T, s *setupFake) { s.env["JOBVM_SETUP_PAGE"] = "on"; s.setService() }, want: `not "auto"`},
		"no owners":       {set: func(_ *testing.T, s *setupFake) { s.env["JOBVM_ALLOWED_OWNERS"] = ""; s.setService() }, want: "allowed_owners"},
		"other owner":     {set: func(_ *testing.T, s *setupFake) { s.env["JOBVM_ALLOWED_OWNERS"] = "acme2"; s.setService() }, want: "allowed_owners"},
		"no token end":    {set: func(_ *testing.T, s *setupFake) { delete(s.env, "JOBVM_SETUP_TOKEN_EXPIRES"); s.setService() }, want: "not known"},
		"App not known":   {set: func(_ *testing.T, s *setupFake) { delete(s.f.get, secretURL+"?") }},
		"value not known": {set: func(_ *testing.T, s *setupFake) { delete(s.f.get, secretURL+"/latest:access") }},
		"other service":   {set: func(_ *testing.T, s *setupFake) { s.run.out = strings.Replace(setupOut, "jobvm-", "evil-", 1) }, want: "not an address of the controller"},
		"user part": {set: func(_ *testing.T, s *setupFake) {
			s.run.out = strings.Replace(setupOut, "https://", "https://"+setupHost+"@", 1)
		}, want: "not an address of a setup page"},
		"bad token":     {set: func(_ *testing.T, s *setupFake) { s.run.out = setupOut + `"` }, want: "no setup token"},
		"failed output": {set: func(_ *testing.T, s *setupFake) { s.run.code = 1 }, want: "cannot read the output setup_url"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSetupFake(t, "y\ny\ny\n")
			if tc.set != nil {
				tc.set(t, s)
			}
			// Code 1: the user waits, and no App comes.
			code, out := s.install(t, tc.extra...)
			if code > 1 || len(s.opened) != 0 || !strings.Contains(out, "output -raw setup_url") || !strings.Contains(out, tc.want) {
				t.Errorf("%d, %d pages, want %q\n%s", code, len(s.opened), tc.want, out)
			}
		})
	}
}

// The token expired: jobvm prints the command and never runs it.
func TestSetupTokenExpired(t *testing.T) {
	s := newSetupFake(t, "y\ny\n")
	s.env["JOBVM_SETUP_TOKEN_EXPIRES"] = time.Now().Add(-time.Hour).Format(time.RFC3339)
	s.setService()
	code, out := s.install(t)
	if code != 0 || len(s.opened) != 0 || !strings.Contains(out, "apply -replace='module.jobvm.random_password.setup_token[0]'") || s.run.count("tofu apply -replace") != 0 {
		t.Errorf("%d %d\n%s", code, len(s.opened), out)
	}
}

// A closed terminal deletes the file (install checks it), and the App of
// another owner stops the command.
func TestSetupEnds(t *testing.T) {
	s := newSetupFake(t, "y\ny\n")
	s.pause = func(int) {
		_ = syscall.Kill(os.Getpid(), syscall.SIGHUP)
		time.Sleep(200 * time.Millisecond)
	}
	if code, out := s.install(t); code != 1 || len(s.opened) != 1 || !strings.Contains(out, "the wait for the GitHub App ended") {
		t.Errorf("SIGHUP: %d\n%s", code, out)
	}
	s = newSetupFake(t, "y\ny\nweb\n")
	s.pause = func(int) { s.setVersions(2, strings.Replace(appJSON, "Acme", "evil", 1)) }
	if code, out := s.install(t); code != 1 || !strings.Contains(out, "is of evil, and this install is for acme") {
		t.Errorf("other owner: %d\n%s", code, out)
	}
	// 15 minutes with no App.
	s = newSetupFake(t, "y\ny\n")
	if code, out := s.install(t); code != 1 || !strings.Contains(out, "no GitHub App after 15 minutes") {
		t.Errorf("timeout: %d\n%s", code, out)
	}
	// The App is there from an earlier run: no page, and the wait goes on.
	s = newSetupFake(t, "y\n\n")
	s.setVersions(2, appJSON)
	if code, out := s.install(t); code != 0 || len(s.opened) != 0 || !strings.Contains(out, "GitHub App: jobvm-acme") {
		t.Errorf("resume: %d\n%s", code, out)
	}
}

func TestOldSetupFileGoes(t *testing.T) {
	c := privateCache(t)
	path, _, err := writeSetupPage(setupOut)
	if err != nil {
		t.Fatal(err)
	}
	removeOldPrivate(setupFilePrefix, setupFileLife)
	if _, err := os.Stat(path); err != nil {
		t.Error("a new file of another run is gone")
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(filepath.Dir(path), old, old); err != nil {
		t.Fatal(err)
	}
	removeOldPrivate(setupFilePrefix, setupFileLife)
	if _, err := os.Stat(path); err == nil {
		t.Error("the file of a crash stays")
	}
	// Not in a repository.
	if err := os.Mkdir(filepath.Join(c, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := privateBase(); err == nil {
		t.Error("a folder of a repository is good")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	if os.TempDir() == "/tmp" {
		if _, err := privateBase(); err == nil {
			t.Error("/tmp is good")
		}
	}
}

func TestNativeDesktopApp(t *testing.T) {
	desktop, bin := nativeBrowser(t)
	if !nativeDesktopApp("browser.desktop") {
		t.Error("a native browser is refused")
	}
	for name, change := range map[string]func(){
		"snap command": func() {
			_ = os.WriteFile(desktop, []byte("[Desktop Entry]\nExec=env X=1 /snap/bin/firefox %u\n"), 0o644)
		},
		"flatpak": func() {
			_ = os.WriteFile(desktop, []byte("[Desktop Entry]\nExec=/usr/bin/flatpak run org.mozilla.firefox\n"), 0o644)
		},
		"snap script": func() { _ = os.WriteFile(bin, []byte("#!/bin/sh\nexec /snap/bin/firefox\n"), 0o755) },
		"no program":  func() { _ = os.Remove(bin) },
		"no file":     func() { _ = os.Remove(desktop) },
	} {
		desktop, bin = nativeBrowser(t)
		change()
		if nativeDesktopApp("browser.desktop") {
			t.Errorf("%s: good", name)
		}
	}
	if nativeDesktopApp("../x.desktop") {
		t.Error("a path is good")
	}
}

// The page has no other program and no other address.
func TestSetupPageHTML(t *testing.T) {
	b := string(setupPageHTML(setupOut))
	if n := len(regexp.MustCompile(`(?i)<script`).FindAllString(b, -1)); n != 1 {
		t.Errorf("%d scripts", n)
	}
}
