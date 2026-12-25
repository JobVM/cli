// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

const consoleTok = "not-a-real-console-token"

type consoleFake struct {
	opened   []string
	tokens   int // reads of the token
	passkeys map[string]bool
	hosts    []string
}

func (f *consoleFake) RoundTrip(r *http.Request) (*http.Response, error) {
	f.hosts = append(f.hosts, r.URL.Host)
	if r.URL.Path != "/console/login" || r.Header.Get("Authorization") != "" {
		return nil, errors.New("not the public login page")
	}
	w := httptest.NewRecorder()
	if f.passkeys[r.URL.Host] {
		_, _ = w.WriteString(`<form data-passkey="login">`)
	}
	return w.Result(), nil
}

// openConsole runs jobvm console for an install with two addresses.
func openConsole(t *testing.T, f *consoleFake, env map[string]any, args ...string) (string, int, error) {
	t.Helper()
	for _, v := range append([]string{"SSH_CONNECTION", "SSH_TTY", "JOBVM_CONSOLE_URL", "JOBVM_CONSOLE_TOKEN"}, agentVars...) {
		t.Setenv(v, "")
	}
	t.Setenv("DISPLAY", ":0")
	a, o, c, term, os, tgt := openConsoleAPI, openURL, loginPageClient.Transport, stdoutIsTerminal, browserOS, optimizeTarget
	t.Cleanup(func() {
		openConsoleAPI, openURL, loginPageClient.Transport, stdoutIsTerminal, browserOS, optimizeTarget = a, o, c, term, os, tgt
	})
	stdoutIsTerminal, browserOS = func() bool { return true }, "linux"
	api := newFakeAPI()
	svc := controllerSvc("us-central1", "jobvm", "x", "")
	svc["uri"] = "https://one.a.run.app"
	svc["urls"] = []string{"https://two.us-central1.run.app", "https://one.a.run.app"}
	ct := svc["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	if env != nil {
		ct["env"] = append(ct["env"].([]any), env)
	}
	api.get[runUS+"/jobvm-controller"] = svc
	openConsoleAPI = func(context.Context, string) (gcpdoctor.API, error) { return api, nil }
	openURL = func(u string) error { f.opened = append(f.opened, u); return nil }
	loginPageClient.Transport = f
	optimizeTarget = func(context.Context, common, string) (*consoleAPI, error) {
		f.tokens++
		return &consoleAPI{Token: consoleTok}, nil
	}
	var out bytes.Buffer
	code, err := run(context.Background(), append([]string{"console", "--project", "acme-ci-123"}, args...), &out)
	return out.String(), code, err
}

var consoleOn = map[string]any{"name": "JOBVM_CONSOLE_TOKEN", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "jobvm-console-token", "version": "latest"}}}

func TestConsoleOpens(t *testing.T) {
	f := &consoleFake{}
	s, code, err := openConsole(t, f, consoleOn)
	if code != 0 || err != nil || len(f.opened) != 1 || f.opened[0] != "https://one.a.run.app/console" {
		t.Fatalf("%d %v %v\n%s", code, err, f.opened, s)
	}
	for _, w := range []string{"with the console token (the secret jobvm-console-token)", "jobvm console --show-token --project acme-ci-123", "The page opens in your browser."} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	if f.tokens != 0 || strings.Contains(s, consoleTok) {
		t.Errorf("the token was read %d times:\n%s", f.tokens, s)
	}
}

// The address with a passkey wins, and the text names no token command.
func TestConsolePasskey(t *testing.T) {
	f := &consoleFake{passkeys: map[string]bool{"two.us-central1.run.app": true}}
	s, _, err := openConsole(t, f, consoleOn)
	if err != nil || len(f.opened) != 1 || f.opened[0] != "https://two.us-central1.run.app/console" || strings.Contains(s, "--show-token") || !strings.Contains(s, "with your passkey") {
		t.Errorf("%v %v\n%s", err, f.opened, s)
	}
}

func TestConsoleShowToken(t *testing.T) {
	f := &consoleFake{}
	s, _, err := openConsole(t, f, consoleOn, "--show-token", "--no-browser")
	if err != nil || strings.Count(s, consoleTok) != 1 || len(f.opened) != 0 {
		t.Errorf("%v %v\n%s", err, f.opened, s)
	}
	s, _, err = openConsole(t, f, consoleOn, "--json")
	var r openReport
	if err != nil || json.Unmarshal([]byte(s), &r) != nil || r.Token != "" || r.Login != loginToken || r.URL != "https://one.a.run.app/console" || len(f.opened) != 0 {
		t.Errorf("%v %v\n%s", err, f.opened, s)
	}
}

func TestConsoleOther(t *testing.T) {
	f := &consoleFake{}
	// Off.
	if _, code, err := openConsole(t, f, nil); code != 1 || err == nil || !strings.Contains(err.Error(), "enable_console = true") {
		t.Errorf("off: %d %v", code, err)
	}
	// Google does the login: no request, no token.
	iap := map[string]any{"name": "JOBVM_CONSOLE_IAP_URL", "value": "https://iap.a.run.app"}
	if s, _, err := openConsole(t, f, iap); err != nil || !strings.Contains(s, "with your Google account") || len(f.hosts) != 0 {
		t.Errorf("IAP: %v %v\n%s", err, f.hosts, s)
	}
	if _, code, err := openConsole(t, f, iap, "--show-token"); code != 2 || err == nil {
		t.Errorf("IAP with --show-token: %d %v", code, err)
	}
	// Given address: no read of the install.
	f.opened = nil
	if _, _, err := openConsole(t, f, nil, "--console-url", "https://my.example/console/"); err != nil || len(f.opened) != 1 || f.opened[0] != "https://my.example/console" {
		t.Errorf("--console-url: %v %v", err, f.opened)
	}
	if _, code, err := openConsole(t, f, nil, "--console-url", "http://my.example"); code != 2 || err == nil {
		t.Errorf("http: %d %v", code, err)
	}
}

func TestWebBrowserFits(t *testing.T) {
	f := &consoleFake{}
	_, _, _ = openConsole(t, f, consoleOn) // sets the doubles
	if why := webBrowserFits(); why != "" {
		t.Errorf("a person at a desktop: %s", why)
	}
	for _, v := range []string{"CLAUDECODE", "CI", "SSH_TTY"} {
		t.Setenv(v, "1")
		if webBrowserFits() == "" {
			t.Errorf("%s: a browser opens", v)
		}
		t.Setenv(v, "")
	}
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if webBrowserFits() == "" {
		t.Error("no desktop: a browser opens")
	}
	browserOS = "darwin"
	if why := webBrowserFits(); why != "" {
		t.Errorf("macOS: %s", why)
	}
}
