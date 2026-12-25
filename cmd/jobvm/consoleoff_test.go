// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/consoleapi"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// TestNotServed: a 404 names the old controller, or the console that is off.
func TestNotServed(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" || answer == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"version":%q}`, answer)
	}))
	defer srv.Close()
	c := &consoleAPI{Base: srv.URL, Token: "tok-not-printed", HTTP: srv.Client()}
	for _, x := range []struct{ cli, controller, want, not string }{
		{"1.3.0", "1.2.1", "jobvm upgrade --to 1.3.0", "enable_console"},
		{"1.3.0", "1.3.0", "enable_console = true", "jobvm upgrade"},
		{"1.3.0", "", "version: not known", "jobvm upgrade"},
		{"dev", "1.2.1", "version: 1.2.1", "jobvm upgrade"},
	} {
		version, answer = x.cli, x.controller
		_, err := c.Call(context.Background(), "list_findings", map[string]any{})
		if err == nil || !strings.Contains(err.Error(), x.want) || strings.Contains(err.Error(), x.not) || strings.Contains(err.Error(), c.Token) {
			t.Errorf("%+v: %v", x, err)
		}
	}
}

func TestConsoleOffText(t *testing.T) {
	err := error(errConsoleOff{gcpdoctor.ErrConsoleOff})
	if !errors.Is(err, gcpdoctor.ErrConsoleOff) {
		t.Error("not ErrConsoleOff")
	}
	for _, w := range []string{"1. Set enable_console = true", "2. Run terraform apply", "jobvm logs JOB"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("no %q in: %v", w, err)
		}
	}
}

// TestOldController: the CLI sends only the parameters that the user gave, so
// a new parameter does not break a command with an older controller. When the
// user gives one, the error names it.
func TestOldController(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			fmt.Fprint(w, `{"version":"1.3.0"}`)
			return
		}
		got = r.URL.Query()
		if got.Has("canary") {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"code":"invalid_argument","message":"no parameter \"canary\": the parameters are view, repo"}}`)
			return
		}
		fmt.Fprint(w, `{"api":"jobvm","data":{}}`)
	}))
	defer srv.Close()
	c := &consoleAPI{Base: srv.URL, Token: "t", HTTP: srv.Client()}
	for _, s := range consoleapi.Specs {
		in := url.Values{}
		required := 0
		for _, p := range s.Params {
			if p.Required && s.Scope == consoleapi.ScopeRead {
				in.Set(p.Name, map[string]string{"id": "123456789", "repo": "acme/web"}[p.Name])
				if s.Name == "marker" {
					in.Set("id", "m-0123456789ab")
				}
				required++
			}
		}
		if s.Scope != consoleapi.ScopeRead {
			continue
		}
		q, err := s.Parse(in)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		if _, err := c.feature(context.Background(), s, q, "cli"); err != nil || len(got) != required {
			t.Errorf("%s: err %v, sent %v; want only the required parameters", s.Name, err, got)
		}
	}
	q, err := consoleapi.JobsSpec.Parse(url.Values{"canary": {"show"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.feature(context.Background(), consoleapi.JobsSpec, q, "cli")
	if err == nil || !strings.Contains(err.Error(), "(version: 1.3.0) does not know the option --canary") || !strings.Contains(err.Error(), "Leave it out") {
		t.Errorf("%v", err)
	}
}

// TestUsageHasEachCommand: "jobvm help" has each command one time, and each
// line fits in a terminal of 80 columns.
func TestUsageHasEachCommand(t *testing.T) {
	seen := map[string]int{}
	for _, m := range regexp.MustCompile(`(?m)^  ([a-z]+) {2,}\S`).FindAllStringSubmatch(usage, -1) {
		seen[m[1]]++
	}
	for cmd := range helpCommands {
		if seen[cmd] != 1 {
			t.Errorf("%s: %d lines in the help", cmd, seen[cmd])
		}
		delete(seen, cmd)
	}
	if len(seen) > 0 {
		t.Errorf("the help has unknown commands: %v", seen)
	}
	for _, l := range strings.Split(usage, "\n") {
		if len(l) > 78 {
			t.Errorf("%d characters: %s", len(l), l)
		}
	}
}
