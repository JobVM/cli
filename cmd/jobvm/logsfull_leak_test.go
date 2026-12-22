// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/scrub/scrubtest"
)

// When the last check finds a text, the command removes this text and
// writes the archive. Before, the user got no archive.
func TestLogsFullLastCheckRemovesTheText(t *testing.T) {
	tok := scrubtest.Tokens(rand.New(rand.NewSource(21)))[0]
	missed := tok.Text[:4] + "''" + tok.Text[4:] // the scrub does not know this form
	if scrub(missed) != missed || leak(missed) == "" {
		t.Skip("the scrub knows the form now: use another one")
	}
	f := seededFake(t)
	f.get[computeAPI+"projects/p1/zones/us-central1-a/instances/jobvm-555/serialPort"] = map[string]any{
		"contents": "line one\nx " + missed + "\nline three"}
	f.logs[`labels.instance_name="jobvm-555"`] = []map[string]any{
		{"timestamp": "2026-11-22T00:57:46Z", "logName": "projects/p1/logs/x", "textPayload": "row two"},
		{"timestamp": "2026-11-22T00:57:45Z", "logName": "projects/p1/logs/x", "jsonPayload": map[string]any{"message": "row one", "n": 1234567890123, "a": []any{missed, "stays"}}}}
	d := fullDeps{API: f, GH: &core.GH{}, Now: time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC),
		Doctor: func(context.Context) ([]byte, error) { return json.Marshal(map[string]any{"ok": true, "next": missed}) }}
	c := common{project: "p1", region: "us-central1", name: "jobvm", provider: "gcp"}
	tgt, _ := parseTarget("jobvm", "555")
	path := filepath.Join(t.TempDir(), "out.tar.gz")
	sum, err := writeFullLogs(context.Background(), d, c, tgt, 24*time.Hour, path)
	if err != nil {
		t.Fatal(err)
	}
	files := readArchive(t, path)
	for name, body := range files {
		if tok.Kept(body) {
			t.Errorf("%s keeps the token", name)
		}
	}
	if s := files["vm/jobvm-555/serial.log"]; s != "line one\n"+leakMark("GitHub token")+"\nline three" {
		t.Errorf("serial.log: %q", s)
	}
	rows := strings.Split(strings.TrimSpace(files["vm/jobvm-555/cloud-logging.jsonl"]), "\n")
	if len(rows) != 2 || !json.Valid([]byte(rows[0])) || !strings.Contains(rows[0], `"row one"`) || !strings.Contains(rows[0], `"stays"`) ||
		!strings.Contains(rows[0], "1234567890123") || !strings.Contains(rows[0], "the last check") {
		t.Errorf("cloud-logging.jsonl: %q", rows)
	}
	if s := files["doctor.json"]; !json.Valid([]byte(s)) || !strings.Contains(s, `"ok": true`) || !strings.Contains(s, "the last check") {
		t.Errorf("doctor.json: %s", s)
	}
	var term strings.Builder
	printSummary(&term, sum)
	if s := term.String(); strings.Count(s, lastCheck) != 3 || strings.Contains(s, "files:") || !strings.HasPrefix(s, "jobvm logs --full\n") {
		t.Errorf("the terminal shows:\n%s", s)
	}
	text := strings.Join(sum, "\n")
	for _, want := range []string{"vm/jobvm-555/serial.log: the last check found a GitHub token after the scrub in line 2 (1 lines in all)",
		"vm/jobvm-555/cloud-logging.jsonl: the last check", "doctor.json: the last check"} {
		if !strings.Contains(text, want) {
			t.Errorf("the summary has no %q:\n%s", want, text)
		}
	}
}

func TestRemoveLeaksOtherPlaces(t *testing.T) {
	r := rand.New(rand.NewSource(22))
	tok := scrubtest.Tokens(r)[0]
	var docker string
	for _, k := range scrubtest.Tokens(r) {
		if k.Name == "npm config" {
			_, docker, _ = strings.Cut(k.Text, "=")
		}
	}
	a := &archive{files: []archiveFile{
		{name: "vm/" + tok.Text + ".log", data: []byte("x")},
		{name: "yaml.log", data: []byte("auth:\n  " + docker + "\nnext")}, // the value is on the next line
		{name: "bad.json", data: []byte("{" + tok.Text)},
		{name: "keys.json", data: []byte(`{"` + tok.Text + `":1,"b":2}`)},
	}}
	a.removeLeaks()
	for i, f := range a.files {
		if leak(f.name) != "" || leak(string(f.data)) != "" || !f.checked {
			t.Errorf("file %d still has a secret", i)
		}
	}
	if n := a.files[0].name; n != "file-1.log" {
		t.Errorf("the name is %q", n)
	}
	if s := string(a.files[1].data); !strings.HasPrefix(s, "auth:\n") || !strings.HasSuffix(s, "\nnext") {
		t.Errorf("yaml.log: %q", s)
	}
	if s := string(a.files[3].data); !strings.Contains(s, `"b": 2`) {
		t.Errorf("keys.json: %q", s)
	}
	if err := a.write(&strings.Builder{}, time.Now()); err != nil {
		t.Error(err)
	}
}

// One entry has the text of a begin line and no key. The entries after the
// limit keep their text.
func TestScrubRowsOpenKeyLimit(t *testing.T) {
	rows := []logRow{{Text: "rule -----BEGIN RSA " + "PRIVATE KEY-----"}}
	for range 400 {
		rows = append(rows, logRow{Text: "the log"})
	}
	n := 0
	for _, r := range scrubRows(rows) {
		if r.Text == "the log" {
			n++
		}
	}
	if n < 140 || n > 160 {
		t.Errorf("%d of 400 entries keep their text", n)
	}
}
