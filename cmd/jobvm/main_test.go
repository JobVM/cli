// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestAgentLines(t *testing.T) {
	serial := "Nov 21 08:19:14 jobvm-9 google_metadata_script_runner[812]: startup-script: 2026-11-21T08:19:14Z jobvm-agent: boot: 4.63s since kernel start\r\n" +
		"[   1.2] kernel line\n" +
		"startup-script: 2026-11-21T08:19:20Z jobvm-agent: runner exit code 0 after 12s\n"
	got := agentLines(serial, false)
	want := []string{
		"2026-11-21T08:19:14Z jobvm-agent: boot: 4.63s since kernel start",
		"2026-11-21T08:19:20Z jobvm-agent: runner exit code 0 after 12s",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q", got)
	}
	if n := len(agentLines(serial, true)); n != 3 {
		t.Errorf("all: %d lines", n)
	}
}

// TestHelpExitCode: -h gives exit code 0 and no error for each command.
// Until 2026-11-27 most commands gave "flag: help requested" and code 2.
func TestHelpExitCode(t *testing.T) {
	for _, args := range [][]string{{"cost", "-h"}, {"events", "-h"}, {"doctor", "-h"}, {"status", "-h"},
		{"timeline", "--help"}, {"rightsize", "-h"}, {"insights", "-h"}, {"version", "-h"}, {"install", "-h"},
		{"license", "-h"}, {"spend", "--help"}, {"control", "-h"}, {"cache", "-h"}, {"telemetry", "-h"}, {"setup", "-h"},
		{"help", "install"}, {"help", "quota", "plan"}, {"help", "license"}} {
		var out bytes.Buffer
		if code, err := run(context.Background(), args, &out); code != 0 || err != nil {
			t.Errorf("%v: code %d, err %v", args, code, err)
		}
	}
}

// TestDoctorUsage: doctor -h prints the stages in order with an example
// for each stage, to the given writer. A wrong flag gives one short line
// that names -h, not the full flag list (also for init and install).
func TestDoctorUsage(t *testing.T) {
	var out bytes.Buffer
	if code, err := run(context.Background(), []string{"doctor", "-h"}, &out); code != 0 || err != nil {
		t.Fatalf("code %d, err %v", code, err)
	}
	s := out.String()
	last := -1
	for _, w := range []string{"--project is required",
		"--stage preflight", "--stage deployed --tf DIR", "--stage github --repo OWNER/REPO", "--stage first-job --repo OWNER/REPO",
		"-only"} {
		i := strings.Index(s, w)
		if i < 0 || i < last {
			t.Errorf("no %q, or not in order, in:\n%s", w, s)
		}
		last = i
	}
	for _, cmd := range []string{"doctor", "init", "install"} {
		out.Reset()
		code, err := run(context.Background(), []string{cmd, "--no-such-flag"}, &out)
		if code != 2 || err == nil || !strings.HasSuffix(err.Error(), "For the flags, run: jobvm "+cmd+" -h") {
			t.Errorf("%s: code %d, err %v", cmd, code, err)
		}
		if out.Len() != 0 {
			t.Errorf("%s: a flag error printed:\n%s", cmd, out.String())
		}
	}
}

func TestVMName(t *testing.T) {
	if n, j := vmName("jobvm", "136785847660"); n != "jobvm-136785847660" || j != "136785847660" {
		t.Error(n, j)
	}
	if n, j := vmName("jobvm", "jobvm-42"); n != "jobvm-42" || j != "42" {
		t.Error(n, j)
	}
	if n, j := vmName("jobvm-byo", "42"); n != "jobvm-byo-42" || j != "42" {
		t.Error(n, j)
	}
	if n, j := vmName("jobvm-byo", "jobvm-byo-42-a2"); n != "jobvm-byo-42-a2" || j != "42" {
		t.Error(n, j)
	}
	if quoteNum("42") != "42" || quoteNum("s1-x") != `"s1-x"` {
		t.Error("quoteNum")
	}
}

func TestRunCommands(t *testing.T) {
	var b bytes.Buffer
	if code, err := run(context.Background(), []string{"version"}, &b); code != 0 || err != nil || !strings.HasPrefix(b.String(), "jobvm ") {
		t.Errorf("version: %d %v %q", code, err, b.String())
	}
	if code, err := run(context.Background(), []string{"nope"}, &b); code != 2 || err == nil {
		t.Error("unknown command accepted")
	}
	if _, err := run(context.Background(), []string{"doctor", "--project", "", "--repo", "bad"}, &b); err == nil {
		t.Error("bad --repo accepted")
	}
}

func TestDoctorAWSPreview(t *testing.T) {
	t.Setenv("JOBVM_AWS_PREVIEW", "")
	var b bytes.Buffer
	if code, err := run(context.Background(), []string{"doctor", "--provider", "aws", "--stage", "preflight"}, &b); code != 2 || err == nil || !strings.Contains(err.Error(), "JOBVM_AWS_PREVIEW") {
		t.Fatalf("without opt-in: code=%d err=%v", code, err)
	}
	t.Setenv("JOBVM_AWS_PREVIEW", "true")
	b.Reset()
	code, err := run(context.Background(), []string{"doctor", "--provider", "aws", "--region", "us-east-1", "--stage", "preflight", "--json"}, &b)
	if code != 0 || err != nil {
		t.Fatalf("offline preview: code=%d err=%v out=%s", code, err, b.String())
	}
	if !strings.Contains(b.String(), `"provider": "aws"`) || !strings.Contains(b.String(), `"pre.aws.credentials"`) {
		t.Fatalf("unexpected json output: %s", b.String())
	}
}

// TestHelpCommand: "jobvm help COMMAND" is "jobvm COMMAND -h", not the
// list of all commands. An unknown command is an error.
func TestHelpCommand(t *testing.T) {
	for _, tc := range []struct {
		help, dash []string
	}{
		{[]string{"help", "install"}, []string{"install", "-h"}},
		{[]string{"help", "cache", "report"}, []string{"cache", "report", "-h"}},
		{[]string{"help"}, []string{"-h"}},
		{[]string{"help", "-h"}, []string{"-h"}},
		{[]string{"help", "help"}, []string{"-h"}},
	} {
		var a, b bytes.Buffer
		if code, err := run(context.Background(), tc.help, &a); code != 0 || err != nil {
			t.Errorf("%v: code %d, err %v", tc.help, code, err)
		}
		if _, err := run(context.Background(), tc.dash, &b); err != nil {
			t.Fatal(err)
		}
		if a.String() != b.String() || a.Len() == 0 {
			t.Errorf("%v differs from %v:\n%s", tc.help, tc.dash, a.String())
		}
	}
	var out bytes.Buffer
	if code, err := run(context.Background(), []string{"help", "nope"}, &out); code != 2 || err == nil {
		t.Errorf("help nope: code %d, err %v", code, err)
	}
}
