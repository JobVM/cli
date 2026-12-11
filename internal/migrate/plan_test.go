// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNewPlan: the engine takes files as bytes and gives a patch for each
// file and a summary (the input of the CLI now, and of a console page
// and the PR-writing App later).
func TestNewPlan(t *testing.T) {
	files := []File{
		{Path: ".github/workflows/a.yml", Data: []byte("jobs:\n  a:\n    runs-on: ubuntu-latest\n  b:\n    runs-on: ubuntu-latest\n  c:\n    runs-on: macos-latest\n")},
		{Path: ".github/workflows/b.yml", Data: []byte("jobs:\n  a:\n    runs-on: blacksmith-8vcpu-ubuntu-2404\n")},
		{Path: ".github/workflows/c.yml", Data: []byte("jobs:\n  a:\n    runs-on: jobvm/cpu=2\n")},
	}
	p := NewPlan(files, Options{})
	s := p.Summary
	if len(p.Files) != 3 || s.Files != 3 || s.FilesChanged != 2 || s.Changes != 3 || s.NotMapped != 1 {
		t.Fatalf("summary %+v", s)
	}
	if s.LabelsFound["ubuntu-latest"] != 2 || s.LabelsFound["macos-latest"] != 1 || s.Sizes["jobvm/cpu=2"] != 2 || s.Sizes["jobvm/cpu=8"] != 1 {
		t.Errorf("labels %v sizes %v", s.LabelsFound, s.Sizes)
	}
	if s.BySource["github"] != 2 || s.BySource["blacksmith"] != 1 {
		t.Errorf("by source %v", s.BySource)
	}
	if len(s.Mappings) != 2 || s.Mappings[0] != (Mapping{Old: "ubuntu-latest", New: "jobvm/cpu=2", Source: "github", Count: 2}) {
		t.Errorf("mappings %+v", s.Mappings)
	}
	var mac bool
	for _, w := range s.Warnings {
		mac = mac || strings.HasPrefix(w, "not mapped: macos-latest")
	}
	if !mac {
		t.Errorf("warnings %q", s.Warnings)
	}
	if p.Files[2].Changed() || len(p.Changes()) != 3 || len(p.Skips()) != 1 {
		t.Errorf("changes %v skips %v", p.Changes(), p.Skips())
	}
	if d := p.Files[1].Diff(); !strings.Contains(d, "+    runs-on: jobvm/cpu=8") {
		t.Errorf("diff %q", d)
	}
	body := PRBody(s)
	if !strings.Contains(body, "| `ubuntu-latest` | `jobvm/cpu=2` | github | 2 |") || !strings.Contains(body, "macos-latest") {
		t.Errorf("PR body %q", body)
	}
}

func TestLocalDir(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(wf, "ci.yml"), []byte("x: 1\n"), 0o644)
	var r WorkflowReader = LocalDir{Dir: dir}
	fs, err := r.Workflows(context.Background())
	if err != nil || len(fs) != 1 || fs[0].Path != ".github/workflows/ci.yml" || string(fs[0].Data) != "x: 1\n" {
		t.Errorf("files %+v %v", fs, err)
	}
}
