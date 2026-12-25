// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jobvm/cli/provider"
)

func TestHeadline(t *testing.T) {
	long := strings.Repeat("word ", 40)
	for in, want := range map[string]string{
		"short":  "short",
		"a\n  b": "a b",
		"the queue is paused and jobs wait; " + long: "the queue is paused and jobs wait",
		"no: " + long: "no: " + strings.TrimSpace(strings.Repeat("word ", 16)) + "...",
		// A cut inside of quotes makes a title such as: App a has no "checks
		`App jobvm-acme-ci has no "checks: write": a job gets no check run; ` + long: `App jobvm-acme-ci has no "checks: write": a job gets no check run`,
		"the account has no role on the queue (" + long + ")":                        "the account has no role on the queue",
	} {
		got := headline(in)
		if got != want || utf8.RuneCountInString(got) > provider.MaxHeadline {
			t.Errorf("headline(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitFix(t *testing.T) {
	for in, want := range map[string][]string{
		"": nil,
		"run jobvm quota plan; then ask Google. Wait 1 day":            {"Run jobvm quota plan", "Ask Google.", "Wait 1 day"},
		`gcloud x --justification="a; b. C" --email=E; wait`:           {`gcloud x --justification="a; b. C" --email=E`, "Wait"},
		"set max_vms (in main.tf; not here); runner_scope = x":         {"Set max_vms (in main.tf; not here)", "runner_scope = x"},
		"wait for `jobvm quota status; x`; see https://jobvm.dev/a.b.": {"Wait for `jobvm quota status; x`", "See https://jobvm.dev/a.b."},
	} {
		if got := splitFix(in); !reflect.DeepEqual(got, want) {
			t.Errorf("splitFix(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestComplete(t *testing.T) {
	r := Report{ID: "gcp.quota", Result: provider.Result{Status: provider.Warn, Reason: "small; " + strings.Repeat("x ", 90),
		Details: []string{"ok a", "WARN N2D: fits 8 of 10", "FAIL C4D: no job fits"}}}
	Complete(&r)
	if utf8.RuneCountInString(r.Headline) > provider.MaxHeadline || r.Impact == "" {
		t.Errorf("headline %q, impact %q", r.Headline, r.Impact)
	}
	want := []provider.Item{{Name: "C4D", Problem: "no job fits", Severity: provider.High}, {Name: "N2D", Problem: "fits 8 of 10", Severity: provider.Medium}}
	if !reflect.DeepEqual(r.Items, want) {
		t.Errorf("items %+v", r.Items)
	}
	again := r
	Complete(&again)
	if !reflect.DeepEqual(again, r) {
		t.Errorf("a second call changes the report: %+v", again)
	}
	p := Report{ID: "gcp.quota", Result: provider.Result{Status: provider.Pass, Reason: "fine"}}
	Complete(&p)
	if p.Headline != "" || p.Impact != "" || p.Items != nil {
		t.Errorf("pass: %+v", p)
	}
}

// Each check of each provider tells what its result means for the jobs. The
// IDs come from the source, because the provider packages import this one.
func TestEachCheckHasImpact(t *testing.T) {
	re := regexp.MustCompile(`\bID: +"((?:pre\.)?(?:gcp|hl|aws|gh|gitlab)\.[a-z0-9_-]+)", Title:`)
	n := 0
	for _, dir := range []string{".", "../../providers/gcp/doctor", "../../providers/aws/doctor", "../../providers/homelab/doctor"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range re.FindAllSubmatch(b, -1) {
				n++
				if i, ok := impacts[string(m[1])]; !ok || i.fail == "" && i.warn == "" {
					t.Errorf("%s: check %s has no line in impacts (impact.go)", f, m[1])
				}
			}
		}
	}
	if n < 100 {
		t.Errorf("%d checks found: the pattern is wrong", n)
	}
	for id, i := range impacts {
		for _, s := range []string{i.fail, i.warn} {
			if utf8.RuneCountInString(s) > 110 {
				t.Errorf("%s: %q is longer than two lines of a phone", id, s)
			}
		}
	}
}

// The short text output names the effect and counts the lines that it leaves out:
// a reason that the headline cut has its own line.
func TestWriteTextItems(t *testing.T) {
	var b bytes.Buffer
	WriteText(&b, "", []Report{
		{ID: "a", Result: provider.Result{Status: provider.Warn, Reason: "long", Headline: "3 jobs waited", Impact: "They started later.", Fix: "ask",
			Items:   []provider.Item{{Name: "IP addresses", Where: "us-central1", Now: "50", Want: "75", Problem: "Full at times."}},
			Details: []string{"WARN us-central1 IN_USE_ADDRESSES: peak 49", "console: x"}}},
		{ID: "b", Result: provider.Result{Status: provider.Fail, Reason: "no role on the queue; more", Headline: "no role on the queue"}},
	}, false)
	want := `Result: 1 check failed, 1 warning. Fix the FAIL lines first.
FAIL b: no role on the queue
  - no role on the queue; more
WARN a: 3 jobs waited
  means: They started later.
  (2 more lines: add -v)
  fix: ask
0 pass, 1 warn, 1 fail, 0 skip
`
	if b.String() != want {
		t.Errorf("text:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestProblemLines(t *testing.T) {
	r := provider.Result{Headline: "h", Reason: "h", Impact: "Jobs wait.", Items: []provider.Item{{Name: "Disks", Where: "us", Now: "5", Want: "9", Problem: "Full."}}, Steps: []string{"ask", "wait"}}
	if got := strings.Join(ProblemLines(r), "|"); got != "For your jobs: Jobs wait.|- Disks us: now 5, wanted 9. Full.|1. Ask|2. Wait" {
		t.Error(got)
	}
	if got := strings.Join(ProblemLines(provider.Result{Fix: "do it"}), "|"); got != "What to do: Do it" {
		t.Error(got)
	}
}
