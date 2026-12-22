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
)

// The default module source (launch blocker B3, the release process notes): a
// release CLI uses the public module repository at the tag of its
// version. A dev CLI uses devModuleSource when devsource.go sets it (the
// source repository), else the public module repository at main (the
// jobvm/cli mirror).
func TestDefaultModuleSource(t *testing.T) {
	setDevSource(t, "")
	for v, want := range map[string]string{
		"":       "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=main",
		"dev":    "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=main",
		"0.2.0":  "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.2.0",
		"v1.4.3": "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v1.4.3",
	} {
		if got := defaultModuleSource(v); got != want {
			t.Errorf("version %q: %s, want %s", v, got, want)
		}
	}
	// jobvm init checks the source with git ls-remote: the URL and the tag.
	u, ref, ok := parseGitSource(defaultModuleSource("0.2.0"))
	if !ok || u != "https://github.com/jobvm/terraform-google-jobvm.git" || ref != "v0.2.0" {
		t.Errorf("parse: %s %s %v", u, ref, ok)
	}

	// With a dev marker: only a dev CLI uses it.
	setDevSource(t, "git::https://example.com/acme/src.git//terraform?ref=main")
	if got := defaultModuleSource("dev"); got != devModuleSource {
		t.Errorf("dev with the marker: %s", got)
	}
	if got := defaultModuleSource("0.2.0"); got != "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.2.0" {
		t.Errorf("release with the marker: %s", got)
	}
}

// devsource.go is in the source repository only. The source repository
// has controller/go.mod three folders up; the jobvm/cli mirror does not.
func TestDevSourceOnlyInSourceRepo(t *testing.T) {
	_, err := os.Stat("../../../controller/go.mod")
	inSource := err == nil
	if inSource && !strings.Contains(devModuleSource, "//terraform?ref=main") {
		t.Errorf("source repository: devModuleSource is %q", devModuleSource)
	}
	if !inSource && devModuleSource != "" {
		t.Errorf("mirror: devModuleSource is %q; scripts/cli-release.sh must leave out devsource.go", devModuleSource)
	}
}

// A release CLI writes the public module source into main.tf and checks
// that tag. Nothing in main.tf names the private repository.
func TestInitReleaseModuleSource(t *testing.T) {
	newInitFake(t)
	setVersion(t, "0.2.0")
	var gotURL, gotRef string
	gitLsRemote = func(_ context.Context, url, ref string) error {
		gotURL, gotRef = url, ref
		return nil
	}
	dir := t.TempDir()
	var out bytes.Buffer
	if code, err := run(context.Background(), initArgs(dir), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	if gotURL != "https://github.com/jobvm/terraform-google-jobvm.git" || gotRef != "v0.2.0" {
		t.Errorf("ls-remote %s %s", gotURL, gotRef)
	}
	b, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `source = "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.2.0"`) {
		t.Errorf("main.tf has no release module source:\n%s", b)
	}
	if devModuleSource != "" && strings.Contains(string(b), devModuleSource) {
		t.Errorf("main.tf has the dev module source:\n%s", b)
	}
}
