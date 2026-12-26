// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const notesChangelog = `# Changelog

## [0.3.0] - 2026-12-20

### Highlights

- Big C.

### Upgrade notes

- Before the apply: read this.

### Known issues

- Known C.

### Added

- Feature C.
  Its second line.
- Feature D.

### Fixed

- Bug E.

## [0.2.0] - 2026-12-10

### Known issues

- Known B.

### Added

- Feature B.
`

// The result, the problems and the steps come before the notes. The notes
// are only what a user must do or know, one time. --notes gives all.
func TestUpgradeOutputOrder(t *testing.T) {
	f, srv := upgradeFake(t, "0.1.0", "0.1.0", "0.3.0")
	o := upOpts("0.3.0")
	o.Changelog = notesChangelog
	run := func() string {
		var out bytes.Buffer
		if code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out); err != nil || code != 0 {
			t.Fatalf("exit %d %v:\n%s", code, err, out.String())
		}
		return out.String()
	}
	s := run()
	at := -1
	for _, w := range []string{"You can change this install", "\nChecks:\n  WARN  ", "\n  OK    ", "\nSteps (in this order):", "\nRollback: ", "\nInstalled parts:",
		"\nRead before the apply:", "0.3.0 upgrade notes:", "Before the apply: read this.", "0.3.0 known issues:", "Known C.",
		"\n  5 other changes are not shown. To read all, add --notes", "Dry run: nothing was changed."} {
		i := strings.Index(s, w)
		if i <= at {
			t.Errorf("%q is at %d, after %d:\n%s", w, i, at, s)
		}
		at = i
	}
	// After the last OK line there is no WARN line.
	if strings.LastIndex(s, "\n  WARN  ") > strings.Index(s, "\n  OK    ") {
		t.Errorf("the problems are not first:\n%s", s)
	}
	if strings.Contains(s, "Feature") || strings.Contains(s, "Known B.") || strings.Count(s, "read this.") != 1 {
		t.Errorf("the short notes:\n%s", s)
	}
	o.Notes = true
	s = run()
	for _, w := range []string{"Big C.", "read this.", "Known C.", "Feature C.", "Its second line.", "Feature D.", "Bug E.", "Known B.", "Feature B."} {
		if strings.Count(s, w) != 1 {
			t.Errorf("--notes: %d times %q in:\n%s", strings.Count(s, w), w, s)
		}
	}
	if strings.Contains(s, "not shown") || strings.Index(s, "Steps (in") > strings.Index(s, "Big C.") {
		t.Errorf("--notes:\n%s", s)
	}
}

// A rollback takes the versions away: their notes are nothing to do now.
func TestUpgradeNotesOfRollback(t *testing.T) {
	f, srv := upgradeFake(t, "0.3.0", "0.2.0")
	o := upOpts("0.2.0")
	o.Changelog, o.AllowDowngrade = notesChangelog, true
	var out bytes.Buffer
	if code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out); err != nil || code != 0 ||
		!strings.Contains(out.String(), "The rollback takes away these versions. Their notes:\n\n  0.3.0 upgrade notes:") || strings.Contains(out.String(), "Read before the apply") {
		t.Errorf("exit %d %v:\n%s", code, err, out.String())
	}
}

// A folder with no install: the error names the file and the two ways.
func TestUpgradeNoFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	setVersion(t, "0.2.0")
	for _, k := range []string{"JOBVM_PROJECT", "GOOGLE_CLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT"} {
		t.Setenv(k, "")
	}
	_, err := parseUpgrade(nil, io.Discard)
	if err == nil {
		t.Fatal("no error")
	}
	for _, w := range []string{"./jobvm-install/main.tf", "--dir DIR", "--project PROJECT"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("no %q in: %v", w, err)
		}
	}
	// A --dir with no main.tf: the error names that file.
	if _, err := parseUpgrade([]string{"--dir", "other"}, io.Discard); err == nil || !strings.Contains(err.Error(), filepath.Join("other", "main.tf")) {
		t.Errorf("--dir: %v", err)
	}
	// The file is there, and it has the project in an expression: the error
	// is about the expression.
	writeUp(t, "module \"jobvm\" {\n  project_id = var.p\n}\n")
	if _, err := parseUpgrade(nil, io.Discard); err == nil || !strings.Contains(err.Error(), "project_id with an expression") {
		t.Errorf("an expression: %v", err)
	}
}

func writeUp(t *testing.T, main string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(installDir, 0o755), os.WriteFile(filepath.Join(installDir, "main.tf"), []byte(main), 0o644)); err != nil {
		t.Fatal(err)
	}
}

// A main.tf that the command cannot change is not a success. A main.tf that has
// the version already is one, also before the apply.
func TestUpgradeExitByHand(t *testing.T) {
	const head = "module \"jobvm\" {\n  source = "
	for name, tc := range map[string]struct {
		main      string
		from      string
		dry       bool
		code      int
		untouched bool
	}{
		"no ref":            {main: head + "\"../src\"\n  jobvm_version = \"0.2.0\"\n}\n", code: exitApproval, untouched: true},
		"no module":         {main: "module \"ci\" {\n}\n", code: exitApproval, untouched: true},
		"no module, dry":    {main: "module \"ci\" {\n}\n", dry: true, untouched: true},
		"has the version":   {main: head + "\"git::https://x/y?ref=v0.2.0\"\n  jobvm_version = \"0.2.0\"\n}\n", untouched: true},
		"installed already": {main: head + "\"../src\"\n  jobvm_version = \"0.2.0\"\n}\n", from: "0.2.0", untouched: true},
		"changed":           {main: head + "\"git::https://x/y?ref=v0.1.0\"\n  jobvm_version = \"0.1.0\"\n}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f, srv := upgradeFake(t, cmp.Or(tc.from, "0.1.0"), "0.2.0")
			o := upOpts("0.2.0")
			o.Dir, o.DryRun = t.TempDir(), tc.dry
			path := filepath.Join(o.Dir, "main.tf")
			if err := os.WriteFile(path, []byte(tc.main), 0o644); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out)
			b, _ := os.ReadFile(path)
			if err != nil || code != tc.code || (string(b) == tc.main) != tc.untouched || (code == exitApproval) != strings.Contains(out.String(), "Change it yourself, as the WARN lines tell") {
				t.Errorf("exit %d %v\n%s", code, err, out.String())
			}
		})
	}
}

// A run that leaves main.tf at the old version is not a success: a script
// must not think that the upgrade is done.
func TestUpgradeExitNotChanged(t *testing.T) {
	t.Chdir(t.TempDir())
	f, srv := upgradeFake(t, "0.1.0", "0.2.0")
	oldT, oldIn := atTerminal, stdin
	t.Cleanup(func() { atTerminal, stdin = oldT, oldIn })
	for name, tc := range map[string]struct {
		term, dry, noDir bool
		answer           string
		code             int
		want             string
	}{
		"no terminal": {code: exitApproval, want: "main.tf did not change, so the upgrade is not done (exit code 3)"},
		"no":          {term: true, answer: "n\n", code: exitApproval, want: "main.tf did not change"},
		"no folder":   {noDir: true, code: exitApproval, want: "No main.tf changed, so the upgrade is not done (exit code 3)"},
		"dry run":     {dry: true, want: "Dry run"},
		"yes":         {term: true, answer: "y\n", want: "Updated"},
	} {
		writeUp(t, "module \"jobvm\" {\n  project_id = \"acme-ci-123\"\n  jobvm_version = \"0.1.0\"\n}\n")
		o := upOpts("0.2.0")
		o.DryRun, o.Dir, o.DirFound = tc.dry, installDir, true
		if tc.noDir {
			o.Dir, o.DirFound = "", false
		}
		atTerminal, stdin = func() bool { return tc.term }, strings.NewReader(tc.answer)
		var out bytes.Buffer
		if code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out); err != nil || code != tc.code || !strings.Contains(out.String(), tc.want) {
			t.Errorf("%s: exit %d, want %d, %v:\n%s", name, code, tc.code, err, out.String())
		}
	}
}
