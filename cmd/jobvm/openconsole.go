// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// "jobvm console": opens the web console of the install. The login page asks
// for a passkey or for the console token. The token is a secret: the command
// reads it only for --show-token, and it is never in an address, in an
// argument of a program or in an error.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

const consoleUsage = `usage: jobvm console --project P [--no-browser] [--show-token] [--json]

Opens the console of the install in your browser. When the console has a
passkey for its address, the page asks for the passkey, and you need no token.
Else the page asks for the console token. The command prints the token only
with --show-token: a terminal and an AI agent keep what they print.

Examples:
  jobvm console --project my-project
  jobvm console --project my-project --show-token

`

// The ways to log in.
const (
	loginPasskey = "passkey"
	loginToken   = "token"
	loginGoogle  = "google"
)

// openReport is the JSON output of jobvm console.
type openReport struct {
	URL       string `json:"console_url"`
	Login     string `json:"login"`           // passkey, token or google
	LoginNote string `json:"login_note"`      // for a person
	Token     string `json:"token,omitempty"` // only with --show-token
}

// Tests replace these.
var (
	openConsoleAPI = func(ctx context.Context, project string) (gcpdoctor.API, error) {
		return gcpdoctor.NewHTTPAPI(ctx, project)
	}
	// openURL gives an address with no secret to the browser.
	openURL = func(addr string) error {
		name, args := "xdg-open", []string{addr}
		switch browserOS {
		case "darwin":
			name = "open"
		case "windows":
			name, args = "rundll32", []string{"url.dll,FileProtocolHandler", addr}
		}
		cmd := exec.Command(name, args...)
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
	// loginPageClient reads the public login page. It follows no redirect.
	loginPageClient = &http.Client{Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
)

func consoleCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("console", flag.ContinueOnError)
	var c common
	c.bindInstall(fs)
	noBrowser := fs.Bool("no-browser", false, "print the address and open no browser")
	show := fs.Bool("show-token", false, "print the console token (a secret: each person who sees it can log in)")
	asJSON := fs.Bool("json", false, "print JSON, and open no browser")
	consoleURL := fs.String("console-url", "", "the controller URL (default: JOBVM_CONSOLE_URL, or the Cloud Run service URL)")
	if err := parseFlags(fs, args, out, consoleUsage); err != nil {
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("console: unexpected argument %q", fs.Arg(0))
	}
	base := strings.TrimSuffix(strings.TrimRight(firstNonEmpty(*consoleURL, firstEnv("JOBVM_CONSOLE_URL")), "/"), "/console")
	if base != "" {
		if err := checkConsoleURL(base); err != nil {
			return 2, err
		}
	}
	if c.provider == "gcp" {
		// With an address, only --show-token needs the project.
		if err := c.check(); err != nil && (base == "" || *show && firstEnv("JOBVM_CONSOLE_TOKEN") == "") {
			return 2, err
		}
	} else if base == "" {
		return 2, errors.New("console: set --console-url (or JOBVM_CONSOLE_URL)")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	r, err := findConsole(ctx, c, base)
	if err != nil {
		return 1, err
	}
	if *show {
		if r.Login == loginGoogle {
			return 2, errors.New("console: --show-token: this console has no token. Log in " + r.LoginNote)
		}
		a, err := optimizeTarget(ctx, c, base)
		if err != nil {
			return targetCode(err), err
		}
		r.Token = a.Token
	}
	if *asJSON {
		e := json.NewEncoder(out)
		e.SetEscapeHTML(false)
		e.SetIndent("", "  ")
		return 0, e.Encode(r)
	}
	fmt.Fprintf(out, "Console: %s\n  log in: %s\n", textcut.Printable(r.URL), r.LoginNote)
	switch {
	case r.Token != "":
		fmt.Fprintf(out, "Token (a secret): %s\n", r.Token)
	case r.Login == loginToken:
		fmt.Fprintf(out, "To print the token in this terminal: %s\n", strings.TrimSpace("jobvm console --show-token "+c.install().Flags()))
		fmt.Fprintln(out, "After the login, make a passkey: then you need no token.")
	}
	why := "--no-browser is given"
	if !*noBrowser {
		why = webBrowserFits()
	}
	if why == "" {
		if openURL(r.URL) == nil {
			fmt.Fprintln(out, "The page opens in your browser.")
			return 0, nil
		}
		why = "the desktop did not start the browser"
	}
	fmt.Fprintf(out, "Open the address in a browser. jobvm does not open it: %s.\n", why)
	return 0, nil
}

// webBrowserFits tells why this command must not start a browser. "" is
// good. The address has no secret, so each default browser is good.
func webBrowserFits() string {
	if !stdoutIsTerminal() || slices.ContainsFunc(agentVars, func(v string) bool { return os.Getenv(v) != "" }) {
		return "a program uses this terminal, not a person"
	}
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return "this terminal is on another computer"
	}
	if browserOS != "darwin" && browserOS != "windows" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return "there is no desktop"
	}
	return ""
}

// findConsole finds the address of the console and the way to log in. base
// is the address that the user gave; "" reads the install.
func findConsole(ctx context.Context, c common, base string) (*openReport, error) {
	bases := []string{base}
	secret := ""
	if base == "" {
		api, err := openConsoleAPI(ctx, c.project)
		if err != nil {
			return nil, err
		}
		f := gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
		if f.Service == nil {
			return nil, fmt.Errorf("controller service %s in %s: %w", f.ServiceName(), f.Region, f.ServiceErr)
		}
		page, note := f.ConsolePage()
		if page == "" {
			return nil, errConsoleOff{gcpdoctor.ErrConsoleOff}
		}
		if f.ConsoleIAPURL() != "" {
			return &openReport{URL: page, Login: loginGoogle, LoginNote: note}, nil
		}
		secret = " (the secret " + f.ConsoleSecret() + ")"
		// A passkey works for one address, and a service can have two.
		bases = []string{strings.TrimSuffix(page, "/console")}
		for _, u := range f.Service.URLs {
			if u = strings.TrimRight(u, "/"); !slices.Contains(bases, u) && checkConsoleURL(u) == nil {
				bases = append(bases, u)
			}
		}
	}
	for _, b := range bases {
		if hasPasskey(ctx, b) {
			return &openReport{URL: b + "/console", Login: loginPasskey, LoginNote: "with your passkey. The console token also works"}, nil
		}
	}
	return &openReport{URL: bases[0] + "/console", Login: loginToken, LoginNote: "with the console token" + secret}, nil
}

// hasPasskey tells if the login page offers a passkey. The page is public;
// the request has no token. A page that it cannot read counts as no.
func hasPasskey(ctx context.Context, base string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/console/login", nil)
	if err != nil {
		return false
	}
	res, err := loginPageClient.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return err == nil && res.StatusCode == http.StatusOK && bytes.Contains(b, []byte(`data-passkey="login"`))
}
