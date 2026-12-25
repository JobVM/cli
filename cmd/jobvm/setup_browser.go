// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The last step of "jobvm install" at a terminal: it opens the setup page of
// the GitHub App, waits for the App, and waits for the first job. The setup
// token is a secret. It goes only into a private file that lives 60 s, never
// into the output, an error or the arguments of a program.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/firstjob"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

const (
	setupFilePrefix = "jobvm-setup-"
	setupFileLife   = 60 * time.Second
	setupPoll       = 10 * time.Second
	setupPolls      = 90 // 15 minutes
)

// agentVars are variables that tell that a program, not a person, uses the
// terminal. The list is not complete: it prevents a question that nobody
// reads, and it is no protection.
var agentVars = []string{"JOBVM_NO_BROWSER", "CI", "GITHUB_ACTIONS", "AI_AGENT", "AGENT", "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT",
	"CODEX_SANDBOX", "CODEX_THREAD_ID", "CURSOR_AGENT", "GEMINI_CLI", "OPENCODE"}

// Tests replace these.
var (
	// openFile gives a file to the default program of its type.
	openFile = func(path string) error {
		cmd := exec.Command("xdg-open", path)
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
	// xdgDefault is the desktop file of the default program of a type.
	xdgDefault = func(ctx context.Context, typ string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, "xdg-mime", "query", "default", typ).Output()
		return strings.TrimSpace(string(b)), err
	}
	browserOS = runtime.GOOS
	// setupPause waits between two reads. It ends early with ctx.
	setupPause = func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
	stdoutIsTerminal = func() bool { _, ok := progress.Width(os.Stdout); return ok }
)

// personHere tells if a person can answer the questions of this step.
func (i *installer) personHere() bool {
	if i.json || i.o.Yes || !atTerminal() || !stdoutIsTerminal() {
		return false
	}
	return !slices.ContainsFunc(agentVars, func(v string) bool { return os.Getenv(v) != "" })
}

// browserFits tells why this command must not give an HTML file to the
// desktop. "" is good. The file goes to the default program for HTML. That can
// be an editor, which shows the token and keeps a copy. A browser in a snap or
// a flatpak cannot read the private folder. Not known counts as not good.
func browserFits(ctx context.Context) string {
	for _, v := range []string{"SSH_CONNECTION", "SSH_TTY"} {
		if os.Getenv(v) != "" {
			return "this terminal is on another computer"
		}
	}
	if browserOS != "linux" {
		return "jobvm cannot check which program opens the page on this system"
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return "there is no desktop"
	}
	if os.Getenv("SNAP") != "" || os.Getenv("FLATPAK_ID") != "" {
		return "this terminal runs in a snap or a flatpak"
	}
	html, err1 := xdgDefault(ctx, "text/html")
	web, err2 := xdgDefault(ctx, "x-scheme-handler/https")
	if err1 != nil || err2 != nil || html == "" || web == "" {
		return "jobvm does not know the default browser"
	}
	if html != web {
		return "another program than your browser opens HTML files"
	}
	if !nativeDesktopApp(html) {
		return "the default browser is in a snap or a flatpak, or jobvm cannot check it"
	}
	return ""
}

// nativeDesktopApp tells if a desktop file starts a program that can read
// each file of the user: no snap, no flatpak.
func nativeDesktopApp(id string) bool {
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+\.desktop$`).MatchString(id) {
		return false
	}
	sandbox := func(s string) bool {
		s = strings.ToLower(s)
		return strings.Contains(s, "snap") || strings.Contains(s, "flatpak")
	}
	home, _ := os.UserHomeDir()
	dirs := []string{firstEnv("XDG_DATA_HOME")}
	if dirs[0] == "" {
		dirs[0] = filepath.Join(home, ".local", "share")
	}
	data := os.Getenv("XDG_DATA_DIRS")
	if data == "" {
		data = "/usr/local/share:/usr/share"
	}
	for _, d := range append(dirs, filepath.SplitList(data)...) {
		p := filepath.Join(d, "applications", id)
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if real, err := filepath.EvalSymlinks(p); err != nil || sandbox(real) || sandbox(string(b)) {
			return false
		}
		m := regexp.MustCompile(`(?m)^Exec=(\S+)`).FindStringSubmatch(string(b))
		if m == nil {
			return false
		}
		bin, err := exec.LookPath(strings.Trim(m[1], `"`))
		if err != nil {
			return false
		}
		if bin, err = filepath.EvalSymlinks(bin); err != nil || sandbox(bin) {
			return false
		}
		f, err := os.Open(bin)
		if err != nil {
			return false
		}
		defer f.Close()
		// A small script can start a snap, for example /usr/bin/firefox.
		head, err := io.ReadAll(io.LimitReader(f, 64<<10))
		return err == nil && (!bytes.HasPrefix(head, []byte("#!")) || !sandbox(string(head)))
	}
	return false
}

// privateBase is the folder for the private files of jobvm: in the cache
// folder of the user, with mode 0700. It is never a temporary folder that
// others can list, a folder in a repository, or a sync folder.
func privateBase() (string, error) {
	c, err := os.UserCacheDir()
	if err != nil {
		return "", errors.New("no cache folder of the user")
	}
	if c, err = filepath.Abs(c); err != nil {
		return "", err
	}
	if err := os.MkdirAll(c, 0o700); err != nil {
		return "", errors.New("cannot make the cache folder of the user")
	}
	if c, err = filepath.EvalSymlinks(c); err != nil {
		return "", err
	}
	for _, t := range []string{"/tmp", "/var/tmp", "/dev/shm"} {
		if c == t || strings.HasPrefix(c, t+"/") {
			return "", errors.New("the cache folder of the user is in a temporary folder")
		}
	}
	for p := c; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return "", errors.New("the cache folder of the user is in a git repository")
		}
		name := strings.ToLower(filepath.Base(p))
		for _, s := range []string{"dropbox", "onedrive", "google drive", "googledrive", "nextcloud", "owncloud", "icloud", "mobile documents", "syncthing"} {
			if strings.Contains(name, s) {
				return "", errors.New("the cache folder of the user is in a sync folder")
			}
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	base := filepath.Join(c, "jobvm")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", errors.New("cannot make the folder jobvm in the cache folder")
	}
	fi, err := os.Lstat(base)
	if err != nil || !fi.IsDir() {
		return "", errors.New("the folder jobvm in the cache folder is not a folder")
	}
	if err := os.Chmod(base, 0o700); err != nil {
		return "", errors.New("the folder jobvm in the cache folder has another owner")
	}
	return base, nil
}

// removeOldPrivate deletes the private folders of a run that crashed.
func removeOldPrivate(prefix string, age time.Duration) {
	base, err := privateBase()
	if err != nil {
		return
	}
	es, _ := os.ReadDir(base)
	for _, e := range es {
		if fi, err := e.Info(); err == nil && strings.HasPrefix(e.Name(), prefix) && time.Since(fi.ModTime()) > age {
			_ = os.RemoveAll(filepath.Join(base, e.Name()))
		}
	}
}

// setupPageHTML is the private page. addr has only checked characters.
func setupPageHTML(addr string) []byte {
	js, _ := json.Marshal(addr) // it escapes <, > and &
	script := "location.replace(" + string(js) + ")"
	sum := sha256.Sum256([]byte(script))
	return []byte(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>JobVM setup</title>
<meta name="referrer" content="no-referrer">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'sha256-` + base64.StdEncoding.EncodeToString(sum[:]) + `'">
</head><body><p>The setup page of JobVM opens in your browser.</p>
<p>When you read this text, close this file. Use the command that your terminal shows.</p>
<script>` + script + `</script></body></html>
`)
}

// writeSetupPage writes the private page. remove deletes it; more than one
// call is good.
func writeSetupPage(addr string) (path string, remove func(), err error) {
	base, err := privateBase()
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp(base, setupFilePrefix) // mode 0700
	if err != nil {
		return "", nil, errors.New("cannot make a private folder")
	}
	var once sync.Once
	remove = func() { once.Do(func() { _ = os.RemoveAll(dir) }) }
	path = filepath.Join(dir, "setup.html")
	if err := os.WriteFile(path, setupPageHTML(addr), 0o600); err != nil {
		remove()
		return "", nil, errors.New("cannot write a private file")
	}
	return path, remove, nil
}

var (
	reSetupToken = regexp.MustCompile(`^[A-Za-z0-9]{32}$`)
	reRunHost    = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)*\.run\.app$`)
	reRepoName   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// setupAddress makes the address of the setup page. The token comes from the
// Terraform output. The host comes from the Cloud Run service of the install:
// each Google customer can have a run.app host, and a person who can write
// the state can change the output. An error never holds the output.
func setupAddress(output string, serviceURLs []string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(output))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "/setup" || u.RawQuery != "" {
		return "", errors.New("the output setup_url is not an address of a setup page")
	}
	tok, ok := strings.CutPrefix(u.Fragment, "token=")
	if !ok || !reSetupToken.MatchString(tok) {
		return "", errors.New("the output setup_url has no setup token")
	}
	for _, s := range serviceURLs {
		su, err := url.Parse(s)
		if err == nil && su.Scheme == "https" && su.Host == u.Host && reRunHost.MatchString(su.Host) {
			return "https://" + su.Host + "/setup#token=" + tok, nil
		}
	}
	return "", errors.New("the output setup_url is not an address of the controller of this install")
}

// readSetupURL reads the output. No text of the tool goes into the output of
// jobvm or into the error: it can hold the token.
func (i *installer) readSetupURL(ctx context.Context) (string, error) {
	var b bytes.Buffer
	code, err := i.runIaC(ctx, &b, io.Discard, "output", "-raw", "setup_url")
	if err != nil || code != 0 {
		return "", errors.New("cannot read the output setup_url")
	}
	return b.String(), nil
}

// setupOff tells why the setup page of the controller must not open. "" is
// good. The settings come from the running controller: it checks them.
func setupOff(f *gcpdoctor.Facts, owner string, now time.Time) string {
	if f.Service == nil {
		return "jobvm cannot read the controller service"
	}
	if f.Get("JOBVM_SETUP_PAGE", "") != "auto" {
		return `the setting setup_page is not "auto"`
	}
	if !slices.ContainsFunc(f.List("JOBVM_ALLOWED_OWNERS"), func(o string) bool { return strings.EqualFold(o, owner) }) {
		return "allowed_owners does not have " + owner
	}
	end, err := time.Parse(time.RFC3339, f.Get("JOBVM_SETUP_TOKEN_EXPIRES", ""))
	if err != nil {
		return "the end of the setup token is not known"
	}
	if !now.Add(time.Minute).Before(end) {
		return "the setup token expired"
	}
	return ""
}

// gitHubSteps is step 8. At a terminal it opens the setup page and waits for
// the App and for the first job. In each other case it prints the steps.
func (i *installer) gitHubSteps(ctx context.Context, api gcpdoctor.API) error {
	if !i.personHere() {
		i.printSteps(0)
		return nil
	}
	o := i.o
	f := gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: o.Name, Project: o.Project, Region: o.Region})
	was, err := gcpdoctor.NewestAppVersion(ctx, api, f)
	if err != nil || was < 1 {
		i.printSteps(0) // not known: do not open the page
		return nil
	}
	if was == 1 {
		// Terraform writes version 1 with an empty value. Look one time.
		apps, err := gcpdoctor.SetupApps(ctx, api, f)
		if err != nil {
			i.printSteps(0)
			return nil
		}
		if len(apps) > 0 {
			return i.firstJob(ctx, api, f)
		}
		done, err := i.makeApp(ctx, api, f, was)
		if err != nil || !done {
			return err
		}
	}
	return i.firstJob(ctx, api, f)
}

// makeApp opens the page, or prints the steps, and waits for a new version of
// the App secret. done is false when the user goes on alone.
func (i *installer) makeApp(ctx context.Context, api gcpdoctor.API, f *gcpdoctor.Facts, was int) (done bool, err error) {
	o := i.o
	why := setupOff(f, o.Owner, time.Now())
	if why == "the setup token expired" {
		i.say("The setup token expired. Make a new one (valid for 24 h), then run the same command again: %s -chdir=%s apply -replace='module.jobvm.random_password.setup_token[0]'", o.IaC, core.ShellQuote(o.Dir))
		return false, nil
	}
	if why != "" {
		i.say("jobvm does not open the setup page: %s.", why)
		i.printSteps(0)
		return false, nil
	}
	opened := false
	if why = i.noBrowser(ctx); why == "" {
		if i.confirm("Open the GitHub setup page in your browser now?") {
			// A closed terminal or a stop also deletes the private file.
			// After this point, no question comes while the file is there.
			sctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP, syscall.SIGTERM)
			defer stop()
			remove, err := i.openSetupPage(sctx, f)
			if err != nil {
				stop()
				i.say("jobvm did not open the page: %v.", err)
			} else {
				defer remove()
				t := time.AfterFunc(setupFileLife, remove)
				defer t.Stop()
				ctx, opened = sctx, true
				i.say("The page opens in your browser. When it does not open: %s", i.setupURLCmd())
				i.say("%s", i.nextSteps()[1])
			}
		}
	} else {
		i.say("jobvm does not open the setup page here: %s.", why)
	}
	if !opened {
		i.printSteps(0)
		if !i.confirm("Wait here until the GitHub App is there (at most 15 minutes)?") {
			return false, nil
		}
	}
	i.say("Waiting for the GitHub App. Ctrl-C is safe: run the same command to go on.")
	pctx, _ := progress.Begin(ctx, "waits for the GitHub App", 0)
	for range setupPolls {
		if err := setupPause(pctx, setupPoll); err != nil {
			return false, errStop{"the wait for the GitHub App ended"}
		}
		n, err := gcpdoctor.NewestAppVersion(pctx, api, f)
		if err == nil && n > was {
			return true, nil
		}
	}
	return false, errStop{"there is no GitHub App after 15 minutes. Open the setup page: " + i.setupURLCmd()}
}

// noBrowser tells why no browser opens. "": it can open.
func (i *installer) noBrowser(ctx context.Context) string {
	if i.noOpen {
		return "--no-browser is given"
	}
	if _, err := privateBase(); err != nil {
		return err.Error()
	}
	return browserFits(ctx)
}

func (i *installer) openSetupPage(ctx context.Context, f *gcpdoctor.Facts) (remove func(), err error) {
	raw, err := i.readSetupURL(ctx)
	if err != nil {
		return nil, err
	}
	var urls []string
	if f.Service != nil { // only the URLs of the Cloud Run API, no setting
		urls = append(append(urls, f.Service.URLs...), f.Service.URI)
	}
	addr, err := setupAddress(raw, urls)
	if err != nil {
		return nil, err
	}
	path, remove, err := writeSetupPage(addr)
	if err != nil {
		return nil, err
	}
	if err := openFile(path); err != nil {
		remove()
		return nil, errors.New("the desktop did not start the browser")
	}
	return remove, nil
}

// firstJob shows the App, checks the GitHub side one time, and waits for the
// first job of a repository that the user names. It only reads.
func (i *installer) firstJob(ctx context.Context, api gcpdoctor.API, f *gcpdoctor.Facts) error {
	o := i.o
	apps, err := gcpdoctor.SetupApps(ctx, api, f)
	if err != nil {
		i.say("jobvm cannot read the GitHub App: %s", core.Trunc(textcut.Printable(err.Error()), 200))
		i.printSteps(2)
		return nil
	}
	for _, a := range apps {
		i.say("GitHub App: %s (ID %d) of %s", textcut.Printable(a.Slug), a.ID, textcut.Printable(a.Owner))
	}
	for _, a := range apps {
		if !strings.EqualFold(a.Owner, o.Owner) {
			return errStop{fmt.Sprintf("the GitHub App %s is of %s, and this install is for %s. When you did not make this App, delete it on GitHub and read https://jobvm.dev/docs/github-apps", textcut.Printable(a.Slug), textcut.Printable(a.Owner), o.Owner)}
		}
	}
	if len(apps) == 0 {
		return errStop{"the GitHub App secret has a new version, but no App. Open the setup page again: " + i.setupURLCmd()}
	}
	i.say("Install the App on one private repository: the setup page has the link.")
	repo := i.askRepo()
	if repo == "" {
		i.printSteps(2)
		return nil
	}
	d, err := i.doctorDoc(ctx, "github", "--repo", o.Owner+"/"+repo)
	if err != nil {
		return err
	}
	i.printDoc(d)
	if !d.OK {
		return errStop{"fix the FAIL lines above"}
	}
	if web := i.gitHubWeb(); web != "" {
		i.say("Open this link, read the test workflow, and commit it on GitHub: %s", firstjob.URL(web, o.Owner, repo, o.Env))
	} else {
		i.say("Add a workflow with runs-on: %s to the repository, and run it.", o.runsOn())
	}
	since := time.Now().Add(-time.Minute)
	i.say("Waiting for the first job. Ctrl-C is safe.")
	pctx, _ := progress.Begin(ctx, "waits for the first job", 0)
	for range setupPolls {
		if err := setupPause(pctx, setupPoll); err != nil {
			return errStop{"the wait for the first job ended"}
		}
		if r, ok, err := gcpdoctor.FirstStart(pctx, api, f, o.Owner+"/"+repo, since); err == nil && ok {
			i.say("The job %s started. Your install works. For your own jobs, use runs-on: %s", textcut.Printable(r.JobID), o.runsOn())
			return nil
		}
	}
	i.say("No job started in 15 minutes. Check it: %s", o.doctorCmd("first-job", "--repo "+o.Owner+"/"+repo))
	return nil
}

// askRepo asks for the name of a repository. "": later.
func (i *installer) askRepo() string {
	for range 3 {
		fmt.Fprintf(i.out, "  The repository for the first job, after the App is installed on it (Enter: later): %s/", i.o.Owner)
		line, err := i.o.in.ReadString('\n')
		v := strings.TrimSpace(line)
		if owner, name, ok := strings.Cut(v, "/"); ok && strings.EqualFold(owner, i.o.Owner) {
			v = name
		}
		if v == "" || err != nil {
			return ""
		}
		if reRepoName.MatchString(v) && v != "." && v != ".." {
			return v
		}
		i.say("%q is not the name of a repository of %s", core.Trunc(textcut.Printable(v), 100), i.o.Owner)
	}
	return ""
}

// setupURLCmd prints the address of the setup page in the terminal of the user.
func (i *installer) setupURLCmd() string {
	return i.o.IaC + " -chdir=" + core.ShellQuote(i.o.Dir) + " output -raw setup_url"
}

// gitHubWeb is the address of GitHub of the install. "": not known.
func (i *installer) gitHubWeb() string {
	b, err := os.ReadFile(filepath.Join(i.o.Dir, "main.tf"))
	if err != nil {
		return "https://github.com" // no main.tf yet: the default
	}
	a := tfAttrOf(moduleBlock(string(b)), "github_host")
	if a.Set && !a.Literal {
		return ""
	}
	h, err := cliHost(a.Value)
	if err != nil {
		return ""
	}
	return h.Web()
}
