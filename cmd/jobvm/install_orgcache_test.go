// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/github"
)

// An organization reads that its cache is off, one time, after the controller
// is ready. A personal account does not.
func TestInstallOrgCacheHint(t *testing.T) {
	for typ, want := range map[string]string{
		"Organization": "acme is an organization, so the JobVM cache is off.",
		"":             "If acme is an organization, the JobVM cache is off.",
		"User":         "",
	} {
		setVersion(t, "0.2.0")
		installFakes(t, "")
		ownerType = func(_ context.Context, _ github.Host, owner string) string {
			if owner != "acme" {
				t.Errorf("owner %q", owner)
			}
			return typ
		}
		var out bytes.Buffer
		if code, err := run(context.Background(), installArgs(shownPlan(t, t.TempDir()), "--yes", "--approve-apply"), &out); code != 0 || err != nil {
			t.Fatalf("%d %v\n%s", code, err, out.String())
		}
		s := out.String()
		if want == "" {
			if strings.Contains(s, "cache is off") {
				t.Errorf("%q: a hint:\n%s", typ, s)
			}
			continue
		}
		if strings.Count(s, want) != 1 || !strings.Contains(s, "https://jobvm.dev/docs/cache#organization-runners") || strings.Index(s, want) < strings.Index(s, "the controller is ready") {
			t.Errorf("%q: no %q after the ready line:\n%s", typ, want, s)
		}
	}
}

// A main.tf with the choice gets no hint.
func TestOrgCacheHintChosen(t *testing.T) {
	old := ownerType
	t.Cleanup(func() { ownerType = old })
	ownerType = func(context.Context, github.Host, string) string { return "Organization" }
	for line, hint := range map[string]bool{
		`runner_scope = "auto"`: true, `runner_scope = "org"`: true, `enable_cache = true`: true, `# org_scope_cache = true`: true,
		`runner_scope = "repo"`: false, `org_scope_cache = true`: false, `org_scope_cache = false`: false, `enable_cache = false`: false,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte("module \"jobvm\" {\n  source = \"x\"\n  "+line+"\n}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		i := &installer{o: &initOpts{Dir: dir, Owner: "acme"}}
		if got := i.orgCacheHint(context.Background()) != ""; got != hint {
			t.Errorf("%s: hint %v", line, got)
		}
	}
}
