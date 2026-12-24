// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

type noHTTP struct{ calls *[]string }

func (n noHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	*n.calls = append(*n.calls, r.Method+" "+r.URL.Host)
	return nil, errors.New("no network in this test")
}

// recordActions makes each way out of the CLI record a call: the targets
// of the commands that write, HTTP, and the programs on PATH (without ADC,
// each Google API client starts gcloud). The function that it returns
// gives the calls since the last call of it, and the files in the current
// folder. JOBVM_PROJECT is set, so no command stops for a missing project.
func recordActions(t *testing.T) func() []string {
	t.Helper()
	home, bin, work := t.TempDir(), t.TempDir(), t.TempDir()
	log := filepath.Join(home, "programs")
	for _, p := range []string{"gcloud", "git", "gh", "terraform", "tofu"} {
		script := fmt.Sprintf("#!/bin/sh\necho %s >> '%s'\nexit 1\n", p, log)
		if err := os.WriteFile(filepath.Join(bin, p), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", home)
	t.Setenv("CLOUDSDK_CONFIG", home)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(home, "none.json"))
	t.Setenv("JOBVM_PROJECT", "acme-ci-123")
	t.Chdir(work)

	var calls []string
	oldT, oldSpend, oldControl, oldUsage, oldOpt := http.DefaultTransport, spendTarget, controlTarget, usageTarget, optimizeTarget
	t.Cleanup(func() {
		http.DefaultTransport, spendTarget, controlTarget, usageTarget, optimizeTarget = oldT, oldSpend, oldControl, oldUsage, oldOpt
	})
	stop := errors.New("no install in this test")
	http.DefaultTransport = noHTTP{&calls}
	spendTarget = func(context.Context, common) (provider.StateStore, string, gcpdoctor.SpendSettings, error) {
		calls = append(calls, "spendTarget")
		return nil, "", gcpdoctor.SpendSettings{}, stop
	}
	controlTarget = func(context.Context, common) (provider.StateStore, string, error) {
		calls = append(calls, "controlTarget")
		return nil, "", stop
	}
	usageTarget = func(context.Context, common, string) (provider.StateStore, string, int64, error) {
		calls = append(calls, "usageTarget")
		return nil, "", 0, stop
	}
	optimizeTarget = func(context.Context, common, string) (*consoleAPI, error) {
		calls = append(calls, "optimizeTarget")
		return nil, stop
	}
	return func() []string {
		got := calls
		calls = nil
		if b, err := os.ReadFile(log); err == nil {
			got = append(got, strings.Fields(string(b))...)
			_ = os.Remove(log)
		}
		files, err := os.ReadDir(work)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			got = append(got, "file "+f.Name())
		}
		return got
	}
}

// TestHelpRunsNothing: no "jobvm help" line starts an action. Before,
// "jobvm help control set-mode paused --reason" set the mode, because the
// added -h was the value of --reason (security pass of 1.3.0, H1).
func TestHelpRunsNothing(t *testing.T) {
	actions := recordActions(t)
	const id = "f-0123456789ab"

	// The recorder works: the same lines without "help" reach the install.
	for _, args := range [][]string{
		{"control", "set-mode", "paused", "--reason", "-h"},
		{"spend", "resume", "now", "-h"},
		{"spend", "resume", "--by", "-h"},
		{"optimize", "accept", id, "done", "-h"},
		{"optimize", "accept", id, "--reason", "-h"},
		{"uninstall", "--dry-run"},
		{"init", "--yes", "--no-doctor", "--provider", "gcp", "--owner", "acme", "--dir", t.TempDir()},
	} {
		var out bytes.Buffer
		_, _ = run(context.Background(), args, &out)
		if got := actions(); len(got) == 0 && args[0] != "init" {
			t.Fatalf("%v: the recorder saw no call", args)
		}
	}

	check := func(args []string, wantOK bool) {
		t.Helper()
		var out bytes.Buffer
		code, err := run(context.Background(), args, &out)
		if got := actions(); len(got) != 0 {
			t.Errorf("%v: calls %v", args, got)
		}
		if wantOK && (code != 0 || err != nil) {
			t.Errorf("%v: code %d, err %v", args, code, err)
		}
		if !wantOK && (code != 2 || err == nil || out.Len() != 0) {
			t.Errorf("%v: code %d, err %v, want a refusal; output:\n%s", args, code, err, out.String())
		}
	}
	for _, h := range []string{"help", "-h", "--help"} {
		for _, cmd := range slices.Sorted(maps.Keys(helpCommands)) {
			lines := [][]string{{h, cmd}}
			for _, s := range helpCommands[cmd] {
				lines = append(lines, []string{h, cmd, s})
			}
			for _, l := range lines {
				check(l, true)
				for _, extra := range [][]string{
					{"now"}, {id}, {id, "done"}, {"paused", "--reason"}, {"--by"}, {"--reason"}, {"--project"}, {"--yes"}, {"--"}, {"-h"},
				} {
					check(append(slices.Clone(l), extra...), false)
				}
			}
		}
	}
	// The lines of the finding.
	for _, l := range []string{
		"help control set-mode paused --reason",
		"help control set-mode paused",
		"help spend resume now",
		"help spend resume --by",
		"help optimize accept " + id + " done",
		"help optimize accept " + id + " --reason",
		"help --project acme-ci-123 spend resume",
		"help help spend resume now",
	} {
		check(strings.Fields(l), false)
	}
}

// TestHelpKnowsEachCommand: helpCommands has the commands of dispatch and
// of the usage text, and the subcommands that TestCLIDocsMatchFlags checks.
func TestHelpKnowsEachCommand(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(string(src), "\nfunc dispatch(")
	if !ok {
		t.Fatal("no dispatch in main.go")
	}
	body, _, _ = strings.Cut(body, "\n}\n")
	var want []string
	for _, m := range regexp.MustCompile(`(?m)^\tcase "([a-z]+)"`).FindAllStringSubmatch(body, -1) {
		if m[1] != "help" {
			want = append(want, m[1])
		}
	}
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(helpCommands)); !slices.Equal(got, want) {
		t.Errorf("helpCommands %v\ndispatch     %v", got, want)
	}
	for cmd, subs := range cliSubs {
		if !slices.Equal(helpCommands[cmd], subs) {
			t.Errorf("%s: helpCommands %v, cliSubs %v", cmd, helpCommands[cmd], subs)
		}
	}
	for v := range statusVerbs {
		if !slices.Contains(helpCommands["optimize"], v) {
			t.Errorf("optimize: no %q in helpCommands", v)
		}
	}
}

// TestIaCVersionLimit: a wrapper script with a child process that keeps
// the pipe open does not make the version check longer than its limit.
func TestIaCVersionLimit(t *testing.T) {
	sleep := "/bin/sleep"
	if _, err := os.Stat(sleep); err != nil {
		t.Skip("no " + sleep)
	}
	bin := filepath.Join(t.TempDir(), "terraform")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+sleep+" 20\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := iacVersionLimit
	t.Cleanup(func() { iacVersionLimit = old })
	iacVersionLimit = 200 * time.Millisecond
	start := time.Now()
	if v := iacVersion(context.Background(), bin); v != "" {
		t.Errorf("version %q", v)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the check took %s", d)
	}
}
