// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/scrub/scrubtest"
)

// Each token form × each separator × each file of the archive, with the
// encodings in turn. TestTextEncodedTokens has each encoding for each pair.
func TestLogsFullTokenTable(t *testing.T) {
	toks := scrubtest.Tokens(rand.New(rand.NewSource(7)))
	var lines []string
	for i, tok := range toks {
		for j, sep := range scrubtest.Separators {
			enc := scrubtest.Encodings[(i+j)%len(scrubtest.Encodings)]
			if j%2 == 0 {
				enc = scrubtest.Encodings[0]
			}
			lines = append(lines, "jobvm-cache[1]: "+enc.F(sep+tok.Text+scrubtest.Endings[(i+j)%len(scrubtest.Endings)])+" end")
		}
	}
	f := seededFake(t)
	f.get[computeAPI+"projects/p1/zones/us-central1-a/instances/jobvm-555/serialPort"] = map[string]any{
		"contents": "first line\n" + strings.Join(lines, "\n") + "\nthe last line"}
	var vm, ctl []map[string]any
	// One entry has two lines: the command reads at most 2000 entries of
	// the controller and 5000 of a VM.
	for i := 0; i+1 < len(lines); i += 2 {
		l, m := lines[i], lines[i+1]
		vm = append(vm, map[string]any{"timestamp": "2026-11-22T00:57:45Z", "logName": "projects/p1/logs/x", "textPayload": m},
			map[string]any{"timestamp": "2026-11-22T00:57:45Z", "logName": "projects/p1/logs/x",
				"jsonPayload": map[string]any{"message": "plain " + l, "nested": map[string]any{"list": []any{m}}}})
		ctl = append(ctl, map[string]any{"timestamp": "2026-11-22T00:57:50Z", "severity": "WARNING", "logName": "projects/p1/logs/y",
			"jsonPayload": map[string]any{"message": "no capacity", "err": m, "job_url": "https://github.com/a/b?" + l}})
	}
	f.logs[`labels.instance_name="jobvm-555"`] = vm
	f.logs[`resource.type="cloud_run_revision"`] = ctl
	d := fullDeps{API: f, GH: &core.GH{}, Now: time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC),
		Doctor: func(context.Context) ([]byte, error) { return nil, errors.New(strings.Join(lines, "\n")) }}
	c := common{project: "p1", region: "us-central1", name: "jobvm", provider: "gcp"}
	tgt, _ := parseTarget("jobvm", "555")
	path := filepath.Join(t.TempDir(), "out.tar.gz")
	sum, err := writeFullLogs(context.Background(), d, c, tgt, 24*time.Hour, path)
	if err != nil {
		t.Fatal(err)
	}
	files := readArchive(t, path)
	files["the terminal"] = strings.Join(sum, "\n")
	for name, body := range files {
		flat := scrubtest.Flat(body)
		for _, tok := range toks {
			if tok.KeptIn(flat) {
				t.Errorf("%s keeps a secret of the form %s", name, tok.Name)
			}
		}
		if strings.HasSuffix(name, ".jsonl") {
			for i, l := range strings.Split(strings.TrimSpace(body), "\n") {
				if !json.Valid([]byte(l)) {
					t.Fatalf("%s line %d is not JSON: %s", name, i+1, l)
				}
			}
		}
		if strings.HasSuffix(name, ".json") && !json.Valid([]byte(body)) {
			t.Errorf("%s is not JSON", name)
		}
	}
	for name, want := range map[string]int{"vm/jobvm-555/cloud-logging.jsonl": len(vm), "controller.jsonl": len(ctl)} {
		if got := strings.Count(files[name], "\n"); got != want {
			t.Errorf("%s has %d rows, want %d", name, got, want)
		}
	}
	if s := files["vm/jobvm-555/serial.log"]; !strings.HasPrefix(s, "first line\n") || !strings.HasSuffix(s, "\nthe last line") {
		t.Error("serial.log lost normal lines")
	}
}

// The guest agent writes each line of a private key as one entry.
func TestLogsFullKeyInManyEntries(t *testing.T) {
	f := seededFake(t)
	var vm []map[string]any
	// ReadLogs gives the newest entry first.
	for i, l := range []string{"after the key", "-----END RSA " + "PRIVATE KEY-----", "KEYLINE2shorT==", "KEYLINE1" + strings.Repeat("aB3d", 14),
		"-----BEGIN RSA " + "PRIVATE KEY-----", "before the key"} {
		vm = append(vm, map[string]any{"timestamp": fmt.Sprintf("2026-11-22T00:57:%02dZ", 50-i), "logName": "projects/p1/logs/x",
			"jsonPayload": map[string]any{"message": "startup-script: " + l, "copy": l}})
	}
	f.logs[`labels.instance_name="jobvm-555"`] = vm
	d := fullDeps{API: f, GH: &core.GH{}, Now: time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)}
	c := common{project: "p1", region: "us-central1", name: "jobvm", provider: "gcp"}
	tgt, _ := parseTarget("jobvm", "555")
	path := filepath.Join(t.TempDir(), "out.tar.gz")
	if _, err := writeFullLogs(context.Background(), d, c, tgt, 24*time.Hour, path); err != nil {
		t.Fatal(err)
	}
	body := readArchive(t, path)["vm/jobvm-555/cloud-logging.jsonl"]
	if strings.Contains(body, "KEYLINE") {
		t.Errorf("a line of the key stays:\n%s", body)
	}
	if !strings.Contains(body, "before the key") || !strings.Contains(body, "after the key") || strings.Count(body, "\n") != 6 {
		t.Errorf("normal entries are lost:\n%s", body)
	}
}

// The check of the archive does not use the rules of the scrub. It names
// the place and never the value.
func TestArchiveCheckNamesThePlace(t *testing.T) {
	for _, tok := range scrubtest.Tokens(rand.New(rand.NewSource(8))) {
		if tok.Name == "bearer" || tok.Name == "URL password" || strings.Contains(tok.Name, "cookie") {
			continue
		}
		b, _ := json.Marshal(map[string]string{"text": "\x1b[32m" + tok.Text})
		a := &archive{files: []archiveFile{{name: "x.jsonl", data: append([]byte("{}\n"), b...)}}}
		err := a.write(&strings.Builder{}, time.Now())
		if err == nil {
			t.Errorf("%s: the check finds nothing", tok.Name)
			continue
		}
		if !strings.Contains(err.Error(), "x.jsonl, line 2") || tok.Kept(err.Error()) {
			t.Errorf("%s: %v", tok.Name, err)
		}
	}
}

// The JSON of jobvm doctor and jobvm install, and the text of the
// installer, use the same scrub.
func TestJSONOutputTokenTable(t *testing.T) {
	for _, tok := range scrubtest.Tokens(rand.New(rand.NewSource(9))) {
		t.Run(tok.Name, func(t *testing.T) {
			t.Parallel() // slow with -race on one CPU
			for _, sep := range scrubtest.Separators {
				in := "the tool failed" + sep + tok.Text
				var b strings.Builder
				d := core.Doc{Next: in, Checks: []core.Report{{ID: "x", Reason: in, Details: []string{in}}}}
				if err := writeDoctorJSON(&b, d); err != nil {
					t.Fatal(err)
				}
				if err := json.NewEncoder(&b).Encode(scrubInstallDoc(installDoc{Reason: in, Details: []string{in}, Checks: d.Checks})); err != nil {
					t.Fatal(err)
				}
				fmt.Fprint(scrubWriter{&b}, in)
				if tok.Kept(b.String()) {
					t.Errorf("%s after %q: %s", tok.Name, sep, b.String())
				}
			}
		})
	}
}
