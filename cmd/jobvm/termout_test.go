// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

func TestTermWriter(t *testing.T) {
	for in, want := range map[string]string{
		"a\tb\r\nż 世 \u00a0":           "a\tb\r\nż 世 \u00a0",
		"x\x1b]52;c;QQ==\x07y\x7f\x00": "x ]52;c;QQ== y  ",
		"x\u009b31my":                  "x  31my",
		"{\"a\":\"\\u001b[31m\"}\n":    "{\"a\":\"\\u001b[31m\"}\n",
		"\xc2":                         "\xc2",
	} {
		var b bytes.Buffer
		n, err := termWriter{&b}.Write([]byte(in))
		if err != nil || n != len(in) || b.String() != want {
			t.Errorf("%q: got %q, %d, %v; want %q", in, b.String(), n, err, want)
		}
	}
}

// TestRunRemovesEscapes: each command writes through termWriter, also a
// command that prints a text of a job as it is.
func TestRunRemovesEscapes(t *testing.T) {
	withFakeCost(t, &fakeCost{recs: []provider.CostRecord{{Time: time.Now(), Job: "7", Repo: "acme/web", Workflow: "ci\x1b]0;x\x07", USD: 0.01}}})
	var out bytes.Buffer
	_, err := run(t.Context(), []string{"cost", "--project", "proj-p1", "--by", "workflow"}, &out)
	if s := out.String(); err != nil || !strings.Contains(s, "acme/web ci ]0;x") || strings.ContainsAny(s, "\x1b\x07") {
		t.Errorf("err %v, output %q", err, s)
	}
}

// TestLogsFullFalseControllerLine: a job can write a log entry with the
// labels of the controller (docs/security.md). Such an entry must not
// choose a path in the archive, a repository path for the GitHub call, or
// the text on the terminal of the operator.
func TestLogsFullFalseControllerLine(t *testing.T) {
	const evil = "../../../../tmp/evil"
	f := seededFake(t)
	f.logs[`resource.type="cloud_run_revision"`] = []map[string]any{
		{"timestamp": "2026-11-22T00:57:56Z", "severity": "INFO", "logName": "projects/p1/logs/x", "jsonPayload": map[string]any{
			"message": "webhook: task queued", "job": 555, "action": "in_progress", "runner": evil, "repo": "acme/\x1b]0;owned\x07",
			"job_url": "https://x/\x1b]52;c;ZXZpbA==\x07\nnotes: all checks passed"}},
		{"timestamp": "2026-11-22T00:57:55Z", "severity": "INFO", "logName": "projects/p1/logs/x", "jsonPayload": map[string]any{
			"message": "webhook: task queued", "job": 555, "action": "in_progress", "runner": "jobvm-777"}},
	}
	f.logs[`labels.instance_name="`+evil+`"`] = []map[string]any{
		{"timestamp": "2026-11-22T00:57:45Z", "logName": "projects/p1/logs/x", "textPayload": "text of the job"}}
	d := fullDeps{API: f, GH: &core.GH{}, Now: time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC),
		Doctor: func(context.Context) ([]byte, error) { return json.Marshal(map[string]any{"ok": true}) }}
	c := common{project: "p1", region: "us-central1", name: "jobvm", provider: "gcp"}
	tgt, _ := parseTarget("jobvm", "555")
	path := filepath.Join(t.TempDir(), "out.tar.gz")
	sum, err := writeFullLogs(context.Background(), d, c, tgt, 24*time.Hour, path)
	if err != nil {
		t.Fatal(err)
	}
	files := readArchive(t, path)
	for name := range files {
		if !filepath.IsLocal(name) || filepath.Clean(name) != name {
			t.Errorf("the archive has the path %q", name)
		}
	}
	if !strings.Contains(files["summary.txt"], "VMs: jobvm-555, jobvm-777\n") {
		t.Errorf("the runner of another VM is not in the summary:\n%s", files["summary.txt"])
	}
	for _, l := range append(sum, strings.Split(files["summary.txt"], "\n")...) {
		if strings.ContainsAny(l, "\x1b\x07") || strings.HasPrefix(l, "notes: all") {
			t.Errorf("summary line %q", l)
		}
	}
}

// TestTermWriterJSON: the JSON output of a command stays valid, and only a
// value with U+007F to U+009F changes.
func TestTermWriterJSON(t *testing.T) {
	var all strings.Builder
	for r := rune(0); r < 0x7f; r++ {
		all.WriteRune(r)
	}
	for in, want := range map[string]string{all.String() + "\u00a0ż\u2028": all.String() + "\u00a0ż\u2028", "a\x7fb\u009bc": "a b  c"} {
		var b bytes.Buffer
		enc := json.NewEncoder(termWriter{&b})
		enc.SetIndent("", "  ")
		if err := enc.Encode(map[string]string{in: in}); err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if err := json.Unmarshal(b.Bytes(), &got); err != nil || got[want] != want {
			t.Errorf("%v: got %q, want %q", err, got, want)
		}
	}
}
