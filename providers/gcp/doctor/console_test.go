// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestConsoleAccess(t *testing.T) {
	ctx := context.Background()
	o := provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg}
	// No console token in the service: the console is off.
	f := healthy("https://ctl.example.run.app")
	if _, _, err := ConsoleAccess(ctx, f, o); !errors.Is(err, ErrConsoleOff) {
		t.Fatalf("console off: %v", err)
	}
	f = healthy("https://ctl.example.run.app/", map[string]any{"name": "JOBVM_CONSOLE_TOKEN",
		"valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "jobvm-console-token", "version": "latest"}}})
	if _, _, err := ConsoleAccess(ctx, f, o); err == nil {
		t.Fatal("no secret version: no error")
	}
	f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-console-token/versions/latest:access",
		map[string]any{"payload": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte("tok\n"))}})
	u, tok, err := ConsoleAccess(ctx, f, o)
	if err != nil || u != "https://ctl.example.run.app" || tok != "tok" {
		t.Fatalf("url %q token set %v err %v", u, tok == "tok", err)
	}
	// The token goes only to an address of the same service.
	f = healthy("https://ctl.example.run.app/", map[string]any{"name": "JOBVM_CONSOLE_TOKEN",
		"valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "jobvm-console-token", "version": "latest"}}},
		map[string]any{"name": "JOBVM_CONSOLE_HOSTS", "value": "console.example.com, *.wild.example, user@own.example, http://plain.example,alt.example:8443,"})
	f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-console-token/versions/latest:access",
		map[string]any{"payload": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte("tok\n"))}})
	for want, base := range map[string]string{
		"https://ctl.example.run.app": "https://ctl.example.run.app", "https://CTL.example.run.app:443/": "https://ctl.example.run.app",
		"https://console.example.com": "https://console.example.com", "https://Console.example.com:443": "https://console.example.com",
		"https://alt.example:8443": "https://alt.example:8443", "https://alt.example": "",
		"https://other.example.run.app": "", "https://ctl.example.run.app.evil.example": "", "https://ctl.example.run.app:8443": "",
		"http://console.example.com": "", "https://user@console.example.com": "", "https://console.example.com@evil.example": "",
		"https://console.example.com/x": "", "https://console.example.com?x": "", "https://a.wild.example": "", "https://*.wild.example": "",
		"https://own.example": "", "https://plain.example": "", "http://127.0.0.1:8080": "", "https://": "",
	} {
		u, tok, err := ConsoleAccessAt(ctx, f, o, want)
		if base != "" && (err != nil || tok != "tok" || u != base) || base == "" && (tok != "" || !errors.Is(err, ErrOtherConsole)) {
			t.Errorf("address %s: %q, token set %v, %v", want, u, tok != "", err)
		}
	}
	// No service: the error names it.
	if _, _, err := ConsoleAccess(ctx, newFake(), o); err == nil {
		t.Fatal("no service: no error")
	}
	// IAP-only console: tells the operator about IAP and enable_console.
	fIAP := healthy("https://ctl.example.run.app", map[string]any{"name": "JOBVM_CONSOLE_IAP_URL", "value": "https://console.example.run.app"})
	if _, _, err := ConsoleAccess(ctx, fIAP, o); err == nil || errors.Is(err, ErrConsoleOff) {
		t.Fatalf("IAP-only console: %v", err)
	}
}

// The token of the usual secret counts only when the service names this secret.
func TestConsoleAccessOtherSecret(t *testing.T) {
	o := provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg}
	val := func(s string) map[string]any {
		return map[string]any{"payload": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte(s))}}
	}
	for _, c := range []struct{ secret, version, want string }{
		{"jobvm-console-token", "latest", "usual"},
		{"jobvm-console-token", "3", "third"},
		{"projects/p1/secrets/jobvm-console-token", "latest", "usual"},
		{"mine", "latest", "mine"},
	} {
		f := healthy("https://ctl.example.run.app", map[string]any{"name": "JOBVM_CONSOLE_TOKEN",
			"valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": c.secret, "version": c.version}}})
		f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-console-token/versions/latest:access", val("usual"))
		f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-console-token/versions/3:access", val("third"))
		f.set("GET", secretsAPI+"projects/p1/secrets/mine/versions/latest:access", val("mine"))
		if _, tok, err := ConsoleAccess(context.Background(), f, o); err != nil || tok != c.want {
			t.Errorf("%s version %s: token %q, err %v", c.secret, c.version, tok, err)
		}
	}
}
