// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// The text output puts the problems first and hides what is fine. The
// JSON output keeps the order of the checks and each detail.
func TestWriteTextShort(t *testing.T) {
	many := []string{"limits read 20m ago", "ok   us-central1 INSTANCES: peak 1", "PASS CPUS us-central1: need 2 vCPU",
		"INFO GPUS-ALL-REGIONS: limit 0", "ask for N2D-CPUS us-central1 = 75: gcloud quotas preferences create --project=p1"}
	for i := range 12 {
		many = append(many, fmt.Sprintf("line %d", i))
	}
	rs := []Report{
		{ID: "a.ok", Result: provider.Result{Status: provider.Pass, Reason: "fine"}},
		{ID: "b.warn", Result: provider.Result{Status: provider.Warn, Reason: "a very long reason", Headline: "short", Fix: `run the gcloud command of each "ask for" line`, Details: many}},
		{ID: "c.skip", Result: provider.Result{Status: provider.Skip, Reason: "none"}},
		{ID: "d.fail", Result: provider.Result{Status: provider.Fail, Reason: "broken", Fix: "do d", Details: []string{"why"}}},
		{ID: "e.warn", Result: provider.Result{Status: provider.Warn, Reason: "e"}},
	}
	var b bytes.Buffer
	WriteText(&b, "", rs, false)
	want := `Result: 1 check failed, 2 warnings. Fix the FAIL lines first.
FAIL d.fail: broken
  - why
  fix: do d
WARN b.warn: short
  - ask for N2D-CPUS us-central1 = 75: gcloud quotas preferences create --project=p1
  (16 more lines: add -v)
  fix: run the gcloud command of each "ask for" line
WARN e.warn: e
SKIP c.skip: none
PASS a.ok: fine
1 pass, 2 warn, 1 fail, 1 skip
`
	if b.String() != want {
		t.Errorf("text:\n%s\nwant:\n%s", b.String(), want)
	}
	// The input keeps its order, because the JSON output uses it too.
	if rs[0].ID != "a.ok" || rs[3].ID != "d.fail" {
		t.Error("WriteText changed the order of the reports")
	}
	b.Reset()
	WriteText(&b, "", rs, true)
	for _, w := range []string{"a very long reason", "ok   us-central1", "gcloud quotas preferences create", "line 11"} {
		if !strings.Contains(b.String(), w) {
			t.Errorf("-v has no %q", w)
		}
	}
	if strings.Contains(b.String(), "add -v") {
		t.Error("-v tells to add -v")
	}
	b.Reset()
	if err := WriteJSON(&b, nil, rs); err != nil {
		t.Fatal(err)
	}
	if s := b.String(); !strings.Contains(s, `"reason": "a very long reason"`) || !strings.Contains(s, `"headline": "short"`) || strings.Index(s, "a.ok") > strings.Index(s, "d.fail") {
		t.Errorf("json changed:\n%s", s)
	}
}

// What the fix names and what fails is visible, also after line 8.
func TestTextDetailsPriority(t *testing.T) {
	var ds []string
	for i := range 9 {
		ds = append(ds, fmt.Sprintf("WARN %d", i))
	}
	for i := range 13 {
		ds = append(ds, fmt.Sprintf("ask for Q%d = 5: gcloud quotas x", i))
	}
	var errs provider.ReadErrors
	ds = append(ds, errs.Line("list tasks: HTTP 403"), "FAIL us-west1: no subnet")
	lines, note := textDetails(provider.Result{Details: ds, ReadErrors: errs, Fix: `run the gcloud command of each "ask for" line`})
	if len(lines) != 8 || lines[0] != "list tasks: HTTP 403" || lines[1] != "FAIL us-west1: no subnet" ||
		lines[2] != "ask for Q0 = 5: gcloud quotas x" || lines[7] != "ask for Q5 = 5: gcloud quotas x" {
		t.Errorf("lines %q", lines)
	}
	if note != `16 more lines, 7 of them "ask for" lines with their commands` {
		t.Errorf("note %q", note)
	}
	// Each FAIL line shows, also when there are more than 8.
	var fails []string
	for i := range 10 {
		fails = append(fails, fmt.Sprintf("FAIL %d", i))
	}
	if lines, note := textDetails(provider.Result{Details: append(fails, "x")}); len(lines) != 10 || note != "1 more line" {
		t.Errorf("fails: %q, note %q", lines, note)
	}
	// The other lines that a fix names.
	for fix, d := range map[string]string{
		"ask for more of the quota in the QUOTA_EXCEEDED lines": "24h: 5x QUOTA_EXCEEDED CPUS (limit 8)",
		"ask again for the denied quota (request b-1, b-2)":     "request b-2: denied, asked 9, granted 1",
	} {
		if lines, _ := textDetails(provider.Result{Details: []string{"a", "request b: granted", d}, Fix: fix}); lines[0] != d {
			t.Errorf("fix %q: %q", fix, lines)
		}
	}
}
