// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package migrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRewriteGolden rewrites each file in testdata/before and compares
// the result with the file of the same name in testdata/after.
func TestRewriteGolden(t *testing.T) {
	files, err := filepath.Glob("testdata/before/*")
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, f := range files {
		in, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join("testdata/after", filepath.Base(f)))
		if err != nil {
			t.Fatal(err)
		}
		r := Rewrite(filepath.Base(f), in, Options{})
		if string(r.New) != string(want) {
			t.Errorf("%s: got\n%s\nwant\n%s", f, r.New, want)
		}
	}
}

func TestRewriteReport(t *testing.T) {
	in, err := os.ReadFile("testdata/before/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	r := Rewrite("ci.yml", in, Options{})
	var got []string
	for _, c := range r.Changes {
		got = append(got, c.Old+"->"+c.New)
	}
	want := []string{
		"ubuntu-latest->jobvm/cpu=2",
		`"ubuntu-22.04"->jobvm/cpu=2`,
		"'ubuntu-24.04-arm'->jobvm/arch=arm64/cpu=2",
		"ubuntu-latest-16-cores->jobvm/cpu=16",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("changes:\n got %q\nwant %q", got, want)
	}
	if r.Changes[0].Line != 6 || r.Changes[0].File != "ci.yml" || r.Changes[0].Source != SourceGitHub {
		t.Errorf("first change: %+v", r.Changes[0])
	}
	if len(r.Skips) != 2 || r.Skips[0].Line != 23 || !strings.Contains(r.Skips[0].Reason, "expression") ||
		r.Skips[1].Value != "macos-14" {
		t.Errorf("skips: %+v", r.Skips)
	}
}

func TestRewriteVendorsSkips(t *testing.T) {
	in, err := os.ReadFile("testdata/before/vendors.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := Rewrite("vendors.yaml", in, Options{})
	if len(r.Changes) != 5 {
		t.Errorf("got %d changes: %+v", len(r.Changes), r.Changes)
	}
	var reasons []string
	for _, s := range r.Skips {
		reasons = append(reasons, s.Reason)
	}
	if len(r.Skips) != 3 || !strings.Contains(reasons[0], "group") || !strings.Contains(reasons[1], "group") ||
		!strings.Contains(reasons[2], "profile") {
		t.Errorf("skips: %q", reasons)
	}
}

func TestRewriteCRLFAndNoFinalNewline(t *testing.T) {
	in := "jobs:\r\n  a:\r\n    runs-on: buildjet-4vcpu-ubuntu-2204\r\n    steps:\r\n      - run: make"
	want := "jobs:\r\n  a:\r\n    runs-on: jobvm/cpu=4\r\n    steps:\r\n      - run: make"
	r := Rewrite("x.yml", []byte(in), Options{})
	if string(r.New) != want {
		t.Errorf("got %q", r.New)
	}
}

func TestRewriteBlockListSameIndent(t *testing.T) {
	in := "jobs:\n  a:\n    runs-on:\n    - runs-on=${{ github.run_id }}\n    - cpu=8\n    steps: []\n"
	want := "jobs:\n  a:\n    runs-on:\n    - jobvm/cpu=8\n    steps: []\n"
	r := Rewrite("x.yml", []byte(in), Options{})
	if string(r.New) != want {
		t.Errorf("got %q", r.New)
	}
}

func TestRewriteNoChange(t *testing.T) {
	in := []byte("jobs:\n  a:\n    runs-on: jobvm/cpu=2\n")
	r := Rewrite("x.yml", in, Options{})
	if len(r.Changes) != 0 || string(r.New) != string(in) || r.Diff() != "" {
		t.Errorf("got %+v", r)
	}
}

func TestDiff(t *testing.T) {
	in := "a\nb\nc\nd\nruns-on: ubuntu-latest\ne\nf\ng\nh\ni\nj\nk\nl\nruns-on: depot-ubuntu-24.04-4\nm\n"
	r := Rewrite("w.yml", []byte(in), Options{})
	want := `--- a/w.yml
+++ b/w.yml
@@ -2,7 +2,7 @@
 b
 c
 d
-runs-on: ubuntu-latest
+runs-on: jobvm/cpu=2
 e
 f
 g
@@ -11,5 +11,5 @@
 j
 k
 l
-runs-on: depot-ubuntu-24.04-4
+runs-on: jobvm/cpu=4
 m
`
	if got := r.Diff(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestDiffDeleteAndMerge(t *testing.T) {
	in := "runs-on:\n  - self-hosted\n  - blacksmith-8vcpu-ubuntu-2404\nx\n"
	r := Rewrite("w.yml", []byte(in), Options{})
	want := `--- a/w.yml
+++ b/w.yml
@@ -1,4 +1,3 @@
 runs-on:
-  - self-hosted
-  - blacksmith-8vcpu-ubuntu-2404
+  - jobvm/cpu=8
 x
`
	if got := r.Diff(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestDiffNoFinalNewline(t *testing.T) {
	r := Rewrite("w.yml", []byte("runs-on: ubuntu-latest"), Options{})
	want := "--- a/w.yml\n+++ b/w.yml\n@@ -1 +1 @@\n-runs-on: ubuntu-latest\n\\ No newline at end of file\n+runs-on: jobvm/cpu=2\n\\ No newline at end of file\n"
	if got := r.Diff(); got != want {
		t.Errorf("got %q", got)
	}
}

func TestScanAndWrite(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(wf, name), []byte(s), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	write("b.yaml", "jobs:\n  a:\n    runs-on: ubuntu-latest\n")
	write("a.yml", "jobs:\n  a:\n    runs-on: jobvm/cpu=2\n")
	write("notes.txt", "runs-on: ubuntu-latest\n")
	rs, err := Scan(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 || rs[0].Rel != ".github/workflows/a.yml" || rs[1].Rel != ".github/workflows/b.yaml" {
		t.Fatalf("got %+v", rs)
	}
	if err := WriteFiles(rs); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(wf, "b.yaml"))
	if string(b) != "jobs:\n  a:\n    runs-on: jobvm/cpu=2\n" {
		t.Errorf("b.yaml: %q", b)
	}
	if st, _ := os.Stat(filepath.Join(wf, "b.yaml")); st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", st.Mode())
	}
	if _, err := Scan(filepath.Join(dir, "missing"), Options{}); err == nil {
		t.Error("want an error for a folder without workflows")
	}
}
