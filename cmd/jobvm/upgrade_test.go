// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const testChangelog = `# Changelog

## [Unreleased]

## [0.3.0] - 2026-12-20

### Upgrade notes

- Upload the new collector bundle first.

### Added

- Feature C.

## [0.2.0] - 2026-12-10

### Added

- Feature B.

## [0.1.0] - 2026-11-22

### Added

- Feature A.

[0.1.0]: https://example.com/acme/jobvm/releases/tag/v0.1.0
`

func TestParseChangelog(t *testing.T) {
	rs := ParseChangelog(testChangelog)
	if len(rs) != 3 || rs[0].Version != "0.3.0" || rs[2].Date != "2026-11-22" {
		t.Fatalf("got %+v", rs)
	}
	if rs[0].Notes != "- Upload the new collector bundle first." {
		t.Errorf("notes: %q", rs[0].Notes)
	}
	if strings.Contains(rs[2].Body, "releases/tag") {
		t.Errorf("the link reference is in the body: %q", rs[2].Body)
	}
	got := between(rs, "0.1.0", "0.3.0")
	if len(got) != 2 || got[0].Version != "0.3.0" || got[1].Version != "0.2.0" {
		t.Errorf("between: %+v", got)
	}
	// An internal section is not a release (decision A1 of 2026-11-30).
	rs = ParseChangelog("## [Unreleased]\n\n- New.\n\n## [0.1.0-internal] - 2026-11-22\n\n### Upgrade notes\n\n- Old.\n")
	if len(rs) != 0 {
		t.Errorf("internal section: got %+v", rs)
	}
}

// An HTML comment is not a part of the notes. Code keeps its text.
func TestParseChangelogComments(t *testing.T) {
	rs := ParseChangelog("## [1.2.1] - 2026-12-23\n\n<!-- 1.2.1 starts here. -->\n\n### Upgrade notes\n\n- One.\n\n<!-- 1.2.1 ends here.\n" +
		"## [9.9.9] - 2030-01-01\n-->\n\n- Two <!-- inside -->words.\n- The marker `<!-- keep -->` stays.\n\n```html\n<!-- code -->\n```\n")
	if len(rs) != 1 || rs[0].Version != "1.2.1" {
		t.Fatalf("got %+v", rs)
	}
	want := "- One.\n\n- Two words.\n- The marker `<!-- keep -->` stays.\n\n```html\n<!-- code -->\n```"
	if rs[0].Notes != want {
		t.Errorf("notes:\n%s\nwant:\n%s", rs[0].Notes, want)
	}
	if strings.HasPrefix(rs[0].Body, "<!--") {
		t.Errorf("body: %q", rs[0].Body)
	}
	// A comment with no end hides nothing.
	rs = ParseChangelog("## [1.2.1]\n\n- One. <!-- open\n- Two.\n")
	if len(rs) != 1 || rs[0].Body != "- One. <!-- open\n- Two." {
		t.Errorf("no end: %+v", rs)
	}
}

// TestChangelogCopy checks that the embedded file is the output of
// scripts/release-notes.sh --no-draft for CHANGELOG.md of the repository
// root (go generate ./cmd/jobvm makes it), and that
// scripts/check-public-docs.sh finds no internal word in it.
func TestChangelogCopy(t *testing.T) {
	needSourceRepo(t)
	for _, args := range [][]string{
		{"../../../scripts/release-notes.sh", "--no-draft", "--check", "--out", "changelog.md"},
		{"../../../scripts/check-public-docs.sh", "changelog.md"},
	} {
		out, err := exec.Command("bash", args...).CombinedOutput()
		if err != nil {
			t.Errorf("%s: %v\n%s\nrun go generate ./cmd/jobvm in controller/", strings.Join(args, " "), err, out)
		}
	}
}

// internalWords are the words that the public form of the changelog
// must not have: a subset of WARN_WORDS of scripts/check-public-docs.sh
// and of the rules of scripts/release-notes.sh. The test runs also in
// the CLI mirror, which has no scripts/ folder.
var internalWords = []*regexp.Regexp{
	regexp.MustCompile(`\bp1\b`),
	regexp.MustCompile(`(?i)\bdev (install|project)\b`),
	regexp.MustCompile(`\bdocs/(design|research|business|drafts|outreach|plans|policies)/`),
	regexp.MustCompile(`\b(design|research|business|drafts|outreach|plans|policies|e2e)/[\w.-]+\.md`),
	regexp.MustCompile(`\bdocs/(distribution|e2e-results|launch-readiness-[\w-]+|plan-[\w-]+|security-review-[\w-]+)\.md`),
	regexp.MustCompile(`\bdev\d{2,}\b`),
	regexp.MustCompile(`\bR-[A-Z][A-Z0-9]+-\d+\b`),
	regexp.MustCompile(`\bF-\d{2}\b`),
	regexp.MustCompile(`\bOD\d+\b`),
	regexp.MustCompile(`\b[Pp]olic(?:y|ies) \d+\b`),
	// The draft of release-notes.sh: its heading and its first sentence
	// (the word "DRAFT" in an item text is not the draft).
	regexp.MustCompile(`(?m)^\s*## (?:\[Unreleased\]|DRAFT\b)|^\s*DRAFT\. `),
}

// hostPaths are the paths of a maintainer machine that the public form
// of the changelog must not have: a work tree under /srv/work/, a home
// folder other than /home/runner/ (the runner user of a job VM), /root/
// and /Users/.
var hostPaths = regexp.MustCompile(`(?:^|[^\w.~-])/(?:srv/work|root|Users)/|(?:^|[^\w.~-])/home/([\w.-]+)`)

// changelogHits returns the internal words and the host paths of the
// line l.
func changelogHits(l string) []string {
	var hits []string
	for _, re := range internalWords {
		if m := re.FindString(l); m != "" {
			hits = append(hits, m)
		}
	}
	for _, m := range hostPaths.FindAllStringSubmatch(l, -1) {
		if m[1] != "runner" {
			hits = append(hits, strings.TrimSpace(m[0]))
		}
	}
	return hits
}

// TestChangelogHostPaths: a path of a maintainer machine is a hit, a
// path of the job VM is not.
func TestChangelogHostPaths(t *testing.T) {
	for l, want := range map[string]bool{
		"- The fix of `/srv/work/jobvm/controller/x.go`.": true,
		"- See /home/alice/notes.":                        true,
		"- A file in (/root/.config).":                    true,
		"- On a Mac: /Users/bob/x.":                       true,
		"- The work folder `/home/runner/work`.":          false,
		"- The VM folder /var/lib/jobvm/ and /srv/jobvm.": false,
		"- The URL https://example.com/home/x.":           false,
	} {
		if got := len(changelogHits(l)) > 0; got != want {
			t.Errorf("%q: hit %v, want %v", l, got, want)
		}
	}
}

// TestChangelogDraftWords: the draft of release-notes.sh is a hit; the
// word "DRAFT" in an item text is not (the dry run of the version commit
// found such an item).
func TestChangelogDraftWords(t *testing.T) {
	for l, want := range map[string]bool{
		"## [Unreleased]":                          true,
		"## DRAFT: the next release":               true,
		"  ## DRAFT: the next release":             true,
		"DRAFT. This section is not a release.":    true,
		"  links, and a DRAFT of the next release": false,
	} {
		if got := len(changelogHits(l)) > 0; got != want {
			t.Errorf("%q: hit %v, want %v", l, got, want)
		}
	}
}

// TestEmbeddedChangelogPublic checks the embedded file for internal
// words and host paths. The public CLI binary embeds it.
func TestEmbeddedChangelogPublic(t *testing.T) {
	for i, l := range strings.Split(changelog, "\n") {
		for _, m := range changelogHits(l) {
			t.Errorf("changelog.md:%d: internal word or host path %q: %s", i+1, m, l)
		}
	}
	// Before the first public release, the file has no release section
	// (CHANGELOG.md has only an internal section). TestReleaseVersionsAgree
	// checks that state in the source repository, and release.yml
	// (release-notes.sh --has-release) refuses a tag without the section.
	if len(ParseChangelog(changelog)) == 0 {
		t.Log("the embedded changelog has no release section (before the first public release)")
	}
}

// TestUpgradeShowsEmbeddedChangelog runs jobvm upgrade with the embedded
// file (the default of the command) and checks that the plan prints the
// public release notes of the target version.
func TestUpgradeShowsEmbeddedChangelog(t *testing.T) {
	rs := ParseChangelog(changelog)
	if len(rs) == 0 {
		t.Skip("the embedded changelog has no release section (before the first public release); TestVersionCommitDryRun checks the plan")
	}
	checkUpgradeShowsRelease(t, changelog, rs[0])
}

// checkUpgradeShowsRelease runs jobvm upgrade --to r.Version with the
// release notes text and checks the release notes part of the plan.
func checkUpgradeShowsRelease(t *testing.T, text string, r Release) {
	t.Helper()
	rs := []Release{r}
	to := r.Version
	f, srv := upgradeFake(t, "0.0.1", "0.0.1", to)
	o := upOpts(to)
	o.Changelog = text
	var out bytes.Buffer
	if _, err := runUpgrade(context.Background(), f, srv.Client(), o, &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "## "+to+" "+rs[0].Date) {
		t.Errorf("no section of %s in:\n%s", to, s)
	}
	first := strings.TrimSpace(strings.SplitN(rs[0].Body, "\n", 2)[0])
	if first == "" || !strings.Contains(s, first) {
		t.Errorf("no first line %q of the %s section in:\n%s", first, to, s)
	}
	if rs[0].Notes != "" && !strings.Contains(s, to+" upgrade notes:") {
		t.Errorf("no upgrade notes of %s in:\n%s", to, s)
	}
	// Decision A18: the links of the release in jobvm/cli and of the site
	// page, never of the private repository.
	for _, want := range []string{
		"The release of " + to + ": https://github.com/jobvm/cli/releases/tag/v" + to,
		"All versions: https://jobvm.dev/releases",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "jobvm/jobvm/releases") {
		t.Errorf("jobvm upgrade prints a link to the private repository:\n%s", s)
	}
	for _, l := range strings.Split(changelog, "\n") {
		if strings.HasPrefix(l, "["+to+"]: ") && l != "["+to+"]: "+releaseNotesURL(to) {
			t.Errorf("changelog.md: the link line of %s is %q, not the jobvm/cli release", to, l)
		}
	}
	// The plan names the fake project p1; check only the notes part.
	i, j := strings.Index(s, "Release notes:"), strings.Index(s, "\nChecks:")
	if i < 0 || j < i {
		t.Fatalf("no release notes part in:\n%s", s)
	}
	for _, re := range internalWords {
		if m := re.FindString(s[i:j]); m != "" {
			t.Errorf("jobvm upgrade prints the internal word %q", m)
		}
	}
}

// TestVersionCommitDryRun simulates the CHANGELOG.md part of the version
// commit of the first public release (docs/launch-rehearsal.md, section
// 10, item 9): scripts/changelog-release.sh --dry-run renames
// "Unreleased" to "[0.1.0-rc.1] - 2026-12-09" in a copy, and writes the
// public forms. The test reads them with ParseChangelog and runs
// jobvm upgrade on the CLI copy. The release has no upgrade notes
// (decision A3) and the internal section is not a release (decision A1).
// After the first public release, the test has nothing to simulate.
// The subtest "fold" uses --fold-internal (the open question of A1:
// the internal items go to the first public section).
func TestVersionCommitDryRun(t *testing.T) {
	needSourceRepo(t)
	if len(ParseChangelog(changelog)) > 0 {
		t.Skip("CHANGELOG.md has a public release; the dry run is for the first public release")
	}
	t.Run("default", func(t *testing.T) { versionCommitDryRun(t) })
	t.Run("fold", func(t *testing.T) { versionCommitDryRun(t, "--fold-internal") })
}

func versionCommitDryRun(t *testing.T, extra ...string) {
	const version, date = "0.1.0-rc.1", "2026-12-09"
	dir := t.TempDir()
	args := append([]string{"../../../scripts/changelog-release.sh", version, date, "--dry-run", "--out", dir}, extra...)
	out, err := exec.Command("bash", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("changelog-release.sh --dry-run: %v\n%s", err, out)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	full, cli := read("CHANGELOG.md"), read("changelog.md")
	if !strings.Contains(full, "\n## [0.1.0-internal] - 2026-11-22\n") {
		t.Error("the CHANGELOG.md copy has no internal section 0.1.0-internal")
	}
	// The first item of the internal section (the Cloud Run controller).
	const first = "A Cloud Run controller that takes `workflow_job` webhooks"
	if folded := len(extra) > 0; strings.Contains(cli, first) != folded {
		t.Errorf("changelog.md: the internal item %q: want it %v, got %v", first, folded, !folded)
	}
	for name, text := range map[string]string{"CHANGELOG.md": full, "changelog.md": cli} {
		rs := ParseChangelog(text)
		if len(rs) != 1 || rs[0].Version != version || rs[0].Date != date {
			t.Errorf("%s: want one release %s - %s, got %+v", name, version, date, rs)
			continue
		}
		if name == "changelog.md" && rs[0].Notes != "" {
			t.Errorf("%s: the first public release has upgrade notes: %q", name, rs[0].Notes)
		}
	}
	rs := ParseChangelog(cli)
	if len(rs) != 1 {
		t.FailNow()
	}
	checkUpgradeShowsRelease(t, cli, rs[0])
	// Decision A18: the release notes link the version to its jobvm/cli
	// release, and the internal section has no link line.
	if want := "\n[" + version + "]: " + releaseNotesURL(version) + "\n"; !strings.Contains(cli, want) {
		t.Errorf("changelog.md: no link line %q", strings.TrimSpace(want))
	}
	if strings.Contains(cli, "jobvm/jobvm/releases") {
		t.Error("changelog.md: a link to the releases of the private repository")
	}
	f, srv := upgradeFake(t, "0.0.1", "0.0.1", version)
	o := upOpts(version)
	o.Changelog = cli
	var buf bytes.Buffer
	if _, err := runUpgrade(context.Background(), f, srv.Client(), o, &buf); err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	if strings.Contains(s, version+" upgrade notes:") || strings.Contains(s, "release notes have no section") || strings.Contains(s, "-internal") {
		t.Errorf("the plan has upgrade notes, a missing section or the internal section:\n%s", s)
	}
}

// TestReleaseVersionsAgree checks the VERSION file, the newest CHANGELOG
// section and the jobvm_version default of the Terraform module.
func TestReleaseVersionsAgree(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../VERSION")
	if err != nil {
		t.Fatal(err)
	}
	v := strings.TrimSpace(string(b))
	rs := ParseChangelog(changelog)
	switch {
	case len(rs) > 0:
		if rs[0].Version != v {
			t.Errorf("VERSION %s, newest CHANGELOG section %s", v, rs[0].Version)
		}
	default:
		// Before the first public release: the newest version section of
		// CHANGELOG.md is the internal section of VERSION.
		cl, err := os.ReadFile("../../../CHANGELOG.md")
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?m)^## \[(\d[^\]]*)\]`).FindStringSubmatch(string(cl))
		if m == nil || m[1] != v+"-internal" {
			t.Errorf("VERSION %s: the embedded changelog has no release section, and the newest CHANGELOG.md section is %v, not %s-internal", v, m, v)
		}
	}
	found := false
	for _, k := range moduleKnobs {
		if k.Name == "jobvm_version" {
			found = true
			if k.Default != fmt.Sprintf("%q", v) {
				t.Errorf("terraform jobvm_version default %s, VERSION %s", k.Default, v)
			}
		}
	}
	if !found {
		t.Error("no jobvm_version variable in the module")
	}
}

// upgradeFake is an install at version from, with the cache and the
// collector. have lists the bundle versions in the bucket.
func upgradeFake(t *testing.T, from string, have ...string) (*fakeAPI, *httptest.Server) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			fmt.Fprintf(w, `{"version":%q}`, from)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	onPath(t, "terraform")
	f := newFakeAPI()
	env := []map[string]any{
		{"name": "JOBVM_VERSION", "value": from},
		{"name": "JOBVM_SERVICE_URL", "value": srv.URL},
		{"name": "JOBVM_STATE_BUCKET", "value": "art"},
		{"name": "JOBVM_CACHE_BUNDLE", "value": "gs://art/jobvm-cache/" + from + "/jobvm-cache-{arch}.tar.gz"},
		{"name": "JOBVM_VM_COLLECTOR", "value": "jobvm"},
		{"name": "JOBVM_VM_OTELCOL_BUNDLE", "value": "gs://art/jobvm-otelcol/" + from + "/jobvm-otelcol-{arch}.tar.gz"},
	}
	f.get["https://run.googleapis.com/v2/projects/p1/locations/us-central1/services/jobvm-controller"] = map[string]any{
		"name": "jobvm-controller", "uri": srv.URL,
		"template": map[string]any{"containers": []any{map[string]any{
			"image": "us-central1-docker.pkg.dev/p1/jobvm/controller:" + from, "env": env}}}}
	for _, v := range have {
		for _, a := range []string{"x64", "arm64"} {
			f.get["https://storage.googleapis.com/storage/v1/b/art/o/jobvm-cache%2F"+v+"%2Fjobvm-cache-"+a+".tar.gz"] = map[string]any{"size": "1"}
			f.get["https://storage.googleapis.com/storage/v1/b/art/o/jobvm-otelcol%2F"+v+"%2Fjobvm-otelcol-"+a+".tar.gz"] = map[string]any{"size": "1"}
		}
	}
	return f, srv
}

func upOpts(to string) upgradeOpts {
	return upgradeOpts{c: common{project: "p1", region: "us-central1", name: "jobvm", provider: "gcp"},
		To: to, DryRun: true, Changelog: testChangelog}
}

func TestUpgradeBlocksWithoutBundles(t *testing.T) {
	f, srv := upgradeFake(t, "0.1.0", "0.1.0")
	var out bytes.Buffer
	code, err := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.2.0"), &out)
	if err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if code != 1 {
		t.Errorf("exit %d, want 1 (blocked):\n%s", code, s)
	}
	for _, want := range []string{
		"BLOCK cache bundle x64 of 0.2.0 is not in the bucket",
		"BLOCK collector bundle arm64 of 0.2.0",
		"JOBVM_VERSION=0.2.0 cache/build-bundle.sh out gs://art/jobvm-cache/0.2.0",
		"JOBVM_VERSION=0.2.0 otelcol/build.sh out gs://art/jobvm-otelcol/0.2.0",
		"docker build --build-arg JOBVM_VERSION=0.2.0 -t us-central1-docker.pkg.dev/p1/jobvm/controller:0.2.0",
		"Feature B.",
		"jobvm doctor --project p1 --region us-central1 --stage deployed --only gcp.versions",
		"Rollback: jobvm upgrade --project p1 --region us-central1 --to 0.1.0 --allow-downgrade",
		"BLOCKED",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	// The order: bundles (step 1) before the controller (steps 2 and 3).
	if strings.Index(s, "cache/build-bundle.sh") > strings.Index(s, "docker build") {
		t.Error("the bundle upload must come before the controller image")
	}
	if strings.Contains(s, "Feature A.") {
		t.Error("the notes of the installed version are not part of the upgrade")
	}
}

func TestUpgradeReadyAndRewrite(t *testing.T) {
	f, srv := upgradeFake(t, "0.1.0", "0.1.0", "0.3.0")
	dir := t.TempDir()
	main := `module "jobvm" {
  source = "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.1.0"

  project_id       = "p1"
  controller_image = "us-central1-docker.pkg.dev/p1/jobvm/controller:0.1.0"

  # The JobVM release version.
  # jobvm_version = "0.1.0"
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	o := upOpts("0.3.0")
	o.Dir = dir
	var out bytes.Buffer
	code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out)
	if err != nil || code != 0 {
		t.Fatalf("exit %d %v:\n%s", code, err, out.String())
	}
	s := out.String()
	for _, want := range []string{"crosses 2 releases", "0.3.0 upgrade notes", "Upload the new collector bundle first.",
		"OK    cache bundle x64 of 0.3.0 is in the bucket", "Dry run: nothing was changed", `source = "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.3.0"`} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "main.tf")); string(b) != main {
		t.Error("a dry run changed main.tf")
	}
	o.DryRun = false
	out.Reset()
	if code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out); err != nil || code != 0 {
		t.Fatalf("exit %d %v:\n%s", code, err, out.String())
	}
	// The new module version needs terraform init -upgrade before plan.
	if !strings.Contains(out.String(), "The file of before is "+filepath.Join(dir, "main.tf.before-0.1.0")+".\nRun step 3 now: terraform init -upgrade, then plan, then apply. Or: jobvm apply --dir ") {
		t.Errorf("no init -upgrade after the update:\n%s", out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "main.tf.before-0.1.0")); string(b) != main {
		t.Errorf("the copy of main.tf:\n%s", b)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	for _, want := range []string{"?ref=v0.3.0", `controller_image = "us-central1-docker.pkg.dev/p1/jobvm/controller:0.3.0"`, `  jobvm_version = "0.3.0"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("main.tf has no %q:\n%s", want, b)
		}
	}
}

// The install has the target version already: one sentence, and no steps.
func TestUpgradeNothingToDo(t *testing.T) {
	f, srv := upgradeFake(t, "0.2.0", "0.2.0")
	var out bytes.Buffer
	code, err := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.2.0"), &out)
	if s := out.String(); err != nil || code != 0 || !strings.Contains(s, "Nothing to do: the install has version 0.2.0") || strings.Contains(s, "Steps") {
		t.Errorf("exit %d %v:\n%s", code, err, s)
	}
	// A main.tf of another version is a difference.
	o := upOpts("0.2.0")
	o.Dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(o.Dir, "main.tf"), []byte("module \"jobvm\" {\n  jobvm_version = \"0.1.0\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if _, err := runUpgrade(context.Background(), f, srv.Client(), o, &out); err != nil || strings.Contains(out.String(), "Nothing to do: the install") {
		t.Errorf("%v:\n%s", err, out.String())
	}
}

// With no --to, the target is the version of the CLI. With no --dir, the
// folder jobvm-install counts when it has this install, and the command asks
// before it changes the file. The steps use the tool on PATH.
func TestUpgradeShort(t *testing.T) {
	t.Chdir(t.TempDir())
	setVersion(t, "dev")
	if _, err := parseUpgrade([]string{"--project", "p1-dev-1"}, io.Discard); err == nil || !strings.Contains(err.Error(), "--to") {
		t.Errorf("a dev build: %v", err)
	}
	setVersion(t, "0.2.0")
	main := "module \"jobvm\" {\n  project_id = \"acme-ci-123\"\n  region = \"us-central1\"\n  jobvm_version = \"0.1.0\"\n}\n"
	path := filepath.Join(installDir, "main.tf")
	if err := errors.Join(os.Mkdir(installDir, 0o755), os.WriteFile(path, []byte(main), 0o644)); err != nil {
		t.Fatal(err)
	}
	o, err := parseUpgrade(nil, io.Discard)
	if err != nil || o.To != "0.2.0" || o.Dir != installDir || !o.DirFound || o.c.project != "acme-ci-123" {
		t.Fatalf("%v %+v", err, o)
	}
	if o, err := parseUpgrade([]string{"--project", "acme-other-1"}, io.Discard); err != nil || o.Dir != "" || o.c.project != "acme-other-1" {
		t.Errorf("a folder of another install: %v %+v", err, o)
	}

	f, srv := upgradeFake(t, "0.1.0", "0.2.0")
	onPath(t, "tofu")
	o.c, o.Changelog = upOpts("").c, testChangelog
	oldT, oldIn := atTerminal, stdin
	t.Cleanup(func() { atTerminal, stdin = oldT, oldIn })
	for _, tc := range []struct {
		term   bool
		answer string
		change bool
	}{{false, "y\n", false}, {true, "\n", false}, {true, "y\n", true}} {
		atTerminal, stdin = func() bool { return tc.term }, strings.NewReader(tc.answer)
		var out bytes.Buffer
		code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out)
		b, _ := os.ReadFile(path)
		if err != nil || code != 0 || (string(b) != main) != tc.change {
			t.Errorf("%+v: exit %d %v\n%s", tc, code, err, out.String())
		}
		if !strings.Contains(out.String(), "tofu -chdir=jobvm-install init -upgrade") || strings.Contains(out.String(), "terraform -chdir") {
			t.Errorf("the tool:\n%s", out.String())
		}
	}
}

func TestUpgradeDowngrade(t *testing.T) {
	f, srv := upgradeFake(t, "0.2.0", "0.1.0", "0.2.0")
	var out bytes.Buffer
	if code, _ := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.1.0"), &out); code != 1 || !strings.Contains(out.String(), "--allow-downgrade") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
	o := upOpts("0.1.0")
	o.AllowDowngrade = true
	out.Reset()
	if code, _ := runUpgrade(context.Background(), f, srv.Client(), o, &out); code != 0 || !strings.Contains(out.String(), "rollback") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
}

func TestUpgradeUnknownTarget(t *testing.T) {
	f, srv := upgradeFake(t, "0.1.0", "0.1.0", "0.9.0")
	var out bytes.Buffer
	if code, _ := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.9.0"), &out); code != 1 || !strings.Contains(out.String(), "no section for 0.9.0") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
}

func TestRewriteMainTFInsertsVersion(t *testing.T) {
	in := "module \"jobvm\" {\n  source = \"../..\"\n  controller_image = \"img:1\"\n}\n"
	out, changes, notes := rewriteMainTF(in, "0.2.0", "img:0.2.0")
	if !strings.Contains(out, `jobvm_version    = "0.2.0"`) || len(changes) != 2 || len(notes) != 1 {
		t.Errorf("out %q changes %v notes %v", out, changes, notes)
	}
}

// An install with the public image (no controller_image line in main.tf)
// gets its image from the module version. The steps must not tell the
// user to build and push an image.
func TestUpgradePublicImage(t *testing.T) {
	f, srv := upgradeFake(t, "0.1.0", "0.1.0", "0.3.0")
	svc := "https://run.googleapis.com/v2/projects/p1/locations/us-central1/services/jobvm-controller"
	m := f.get[svc].(map[string]any)
	m["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "ghcr.io/jobvm/controller@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	dir := t.TempDir()
	main := `module "jobvm" {
  source = "git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.1.0"

  project_id     = "p1"
  allowed_owners = ["acme"]
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, withDir := range []bool{true, false} {
		o := upOpts("0.3.0")
		if withDir {
			o.Dir = dir
		}
		var out bytes.Buffer
		code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out)
		if err != nil || code != 0 {
			t.Fatalf("dir %v: exit %d %v:\n%s", withDir, code, err, out.String())
		}
		s := out.String()
		for _, no := range []string{"Build and push", "docker build", "no controller_image line", "BLOCK"} {
			if strings.Contains(s, no) {
				t.Errorf("dir %v: %q in:\n%s", withDir, no, s)
			}
		}
		for _, want := range []string{"the module version pins the controller image", "the public image v0.3.0, by digest"} {
			if !strings.Contains(s, want) {
				t.Errorf("dir %v: no %q in:\n%s", withDir, want, s)
			}
		}
		if withDir && strings.Contains(s, "controller_image =") {
			t.Errorf("the plan adds a controller_image line:\n%s", s)
		}
	}
}

func TestTargetImage(t *testing.T) {
	for in, want := range map[string]string{
		"r/p/jobvm/controller:dev44":      "r/p/jobvm/controller:0.2.0",
		"localhost:5000/controller":       "localhost:5000/controller:0.2.0",
		"r/p/jobvm/controller@sha256:abc": "",
		"r/p/jobvm/controller:0.1.0":      "r/p/jobvm/controller:0.2.0",
		// The form of the tag stays.
		"r/p/jobvm/controller:v0.1.0":     "r/p/jobvm/controller:v0.2.0",
		"r/p/jobvm/controller:v0.1.0-rc1": "r/p/jobvm/controller:v0.2.0",
		"r/p/jobvm/controller:vendor":     "r/p/jobvm/controller:0.2.0",
		// The public image has only tags with a "v".
		"ghcr.io/jobvm/controller:v0.1.0":                         "ghcr.io/jobvm/controller:v0.2.0",
		"ghcr.io/jobvm/controller:0.1.0":                          "ghcr.io/jobvm/controller:v0.2.0",
		"ghcr.io/jobvm/controller":                                "ghcr.io/jobvm/controller:v0.2.0",
		"ghcr.io/jobvm/controller:v0.1.0@sha256:abc":              "",
		"r-docker.pkg.dev/p/jobvm-images/jobvm/controller:v0.1.0": "r-docker.pkg.dev/p/jobvm-images/jobvm/controller:v0.2.0",
	} {
		if got := targetImage(in, "0.2.0"); got != want {
			t.Errorf("targetImage(%q) = %q, want %q", in, got, want)
		}
	}
}

// main.tf can pin the public image with a controller_image line. The new
// tag has a "v", as each public tag, and there is nothing to copy.
func TestUpgradePublicImageLine(t *testing.T) {
	setVersion(t, "0.2.0")
	dir := t.TempDir()
	path := filepath.Join(dir, "main.tf")
	main := "module \"jobvm\" {\n  source = \"git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.1.0\"\n  controller_image = \"ghcr.io/jobvm/controller:v0.1.0\"\n  jobvm_version = \"0.1.0\"\n}\n"
	if err := os.WriteFile(path, []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	f, srv := upgradeFake(t, "0.1.0", "0.1.0", "0.2.0")
	const svc = "https://run.googleapis.com/v2/projects/p1/locations/us-central1/services/jobvm-controller"
	f.get[svc].(map[string]any)["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "ghcr.io/jobvm/controller:v0.1.0"
	o := upOpts("0.2.0")
	o.Dir, o.DryRun = dir, false
	var out bytes.Buffer
	if code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out); err != nil || code != 0 {
		t.Fatalf("exit %d %v\n%s", code, err, out.String())
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), `controller_image = "ghcr.io/jobvm/controller:v0.2.0"`) {
		t.Errorf("main.tf:\n%s", b)
	}
	for _, no := range []string{"crane copy", "docker build", "controller:0.2.0"} {
		if strings.Contains(out.String(), no) {
			t.Errorf("%q in:\n%s", no, out.String())
		}
	}
}

// setServiceEnv adds an env value to the Cloud Run service of upgradeFake.
func setServiceEnv(f *fakeAPI, name, value string) {
	svc := "https://run.googleapis.com/v2/projects/p1/locations/us-central1/services/jobvm-controller"
	c := f.get[svc].(map[string]any)["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	c["env"] = append(c["env"].([]map[string]any), map[string]any{"name": name, "value": value})
}

// releaseServer is a fake public release folder. It answers HEAD with 200
// for the files in have and with 404 for other files. It records the
// requests.
func releaseServer(t *testing.T, have ...string) (*httptest.Server, *[]string) {
	var reqs []string
	ok := map[string]bool{}
	for _, h := range have {
		ok["/rel/"+h] = true
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs = append(reqs, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "" {
			t.Errorf("the release request has credentials")
		}
		if r.Method == http.MethodHead && ok[r.URL.Path] {
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

var allBundles020 = []string{
	"0.2.0/jobvm-cache-x64.tar.gz", "0.2.0/jobvm-cache-arm64.tar.gz",
	"0.2.0/jobvm-otelcol-x64.tar.gz", "0.2.0/jobvm-otelcol-arm64.tar.gz",
}

// A release install (release_base_url set, a release CLI): the controller
// of the target version copies the missing bundles at start. A missing
// bundle is a note, not a BLOCK.
func TestUpgradeReleaseInstallCopiesBundles(t *testing.T) {
	setVersion(t, "0.2.0")
	rel, reqs := releaseServer(t, allBundles020...)
	f, srv := upgradeFake(t, "0.1.0", "0.1.0")
	setServiceEnv(f, "JOBVM_RELEASE_BASE_URL", rel.URL+"/rel")
	var out bytes.Buffer
	code, err := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.2.0"), &out)
	if err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if code != 0 {
		t.Errorf("exit %d, want 0:\n%s", code, s)
	}
	for _, want := range []string{
		"WARN  cache bundle x64 of 0.2.0 is not in the bucket (gs://art/jobvm-cache/0.2.0/jobvm-cache-x64.tar.gz); the controller of 0.2.0 copies it from " + rel.URL + "/rel/0.2.0/jobvm-cache-x64.tar.gz after the apply",
		"WARN  collector bundle arm64 of 0.2.0 is not in the bucket",
		"a VM that starts before the copy ends has no cache in its first job",
		"1. Bundles of 0.2.0: nothing to do. After step 3, the controller copies the missing bundles from the release.",
		"You can change this install from 0.1.0 to 0.2.0: 0 problems, ",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	for _, no := range []string{"BLOCK", "the copy will fail:", "gh release download", "sha256sum"} {
		if strings.Contains(s, no) {
			t.Errorf("%q in:\n%s", no, s)
		}
	}
	if len(*reqs) != 4 {
		t.Errorf("release requests %v, want 4 HEAD", *reqs)
	}
	for _, r := range *reqs {
		if !strings.HasPrefix(r, "HEAD /rel/0.2.0/") {
			t.Errorf("release request %q, want a HEAD in the 0.2.0 folder", r)
		}
	}
}

// When the release folder does not have a bundle, the note tells that the
// copy will fail and gives the manual upload.
func TestUpgradeReleaseInstallBundleNotInRelease(t *testing.T) {
	setVersion(t, "0.2.0")
	rel, _ := releaseServer(t, allBundles020[:3]...) // no collector arm64
	f, srv := upgradeFake(t, "0.1.0", "0.1.0")
	setServiceEnv(f, "JOBVM_RELEASE_BASE_URL", rel.URL+"/rel/")
	var out bytes.Buffer
	code, err := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.2.0"), &out)
	if err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if code != 0 {
		t.Errorf("exit %d, want 0:\n%s", code, s)
	}
	for _, want := range []string{
		"WARN  collector bundle arm64 of 0.2.0 is not in the bucket (gs://art/jobvm-otelcol/0.2.0/jobvm-otelcol-arm64.tar.gz); the copy will fail: release: not in the release: " + rel.URL + "/rel/0.2.0/jobvm-otelcol-arm64.tar.gz: HTTP 404",
		"upload it before the controller (step 1)",
		"gcloud storage cp jobvm-otelcol-x64.tar.gz jobvm-otelcol-arm64.tar.gz gs://art/jobvm-otelcol/0.2.0/",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "collector bundle x64 of 0.2.0 is not in the bucket (gs://art/jobvm-otelcol/0.2.0/jobvm-otelcol-x64.tar.gz); the copy will fail") {
		t.Errorf("x64 is in the release:\n%s", s)
	}
}

// The BLOCK stays when the controller does not copy: no release_base_url,
// a dev CLI, or an install of the dev version.
func TestUpgradeBundleBlockWithoutCopy(t *testing.T) {
	for _, c := range []struct {
		name, cli, from string
		base            bool
	}{
		{"no release_base_url", "0.2.0", "0.1.0", false},
		{"dev CLI", "dev", "0.1.0", true},
		{"dev install", "0.2.0", "dev", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			setVersion(t, c.cli)
			rel, reqs := releaseServer(t, allBundles020...)
			f, srv := upgradeFake(t, c.from, c.from)
			if c.base {
				setServiceEnv(f, "JOBVM_RELEASE_BASE_URL", rel.URL+"/rel")
			}
			var out bytes.Buffer
			code, err := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.2.0"), &out)
			if err != nil {
				t.Fatal(err)
			}
			s := out.String()
			if code != 1 || !strings.Contains(s, "BLOCK cache bundle x64 of 0.2.0 is not in the bucket") ||
				!strings.Contains(s, "1. Upload the bundles of 0.2.0.") {
				t.Errorf("exit %d, want 1 and a BLOCK:\n%s", code, s)
			}
			if len(*reqs) != 0 {
				t.Errorf("release requests %v, want none", *reqs)
			}
		})
	}
}

// A release CLI gives the release assets for the bundle step: a download
// with gh, a check against SHA256SUMS and a copy into the bucket. It gives
// no build script of the JobVM source. The golden file has the full output.
func TestUpgradeBundleStepsFromRelease(t *testing.T) {
	setVersion(t, "0.2.0")
	f, srv := upgradeFake(t, "0.1.0", "0.1.0")
	var out bytes.Buffer
	if _, err := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.2.0"), &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, no := range []string{"build-bundle.sh", "otelcol/build.sh", "# in the JobVM source"} {
		if strings.Contains(s, no) {
			t.Errorf("%q in the output of a release CLI:\n%s", no, s)
		}
	}
	// An own image: first the copy of the public release image
	// (docs/upgrade.md, step 3), then the source build as the other way.
	cp := "crane copy ghcr.io/jobvm/controller:v0.2.0 us-central1-docker.pkg.dev/p1/jobvm/controller:0.2.0"
	if i, j := strings.Index(s, cp), strings.Index(s, "docker build"); i < 0 || j < i {
		t.Errorf("no %q before the docker build in:\n%s", cp, s)
	}
	golden(t, "upgrade-release/stdout.txt", s)
}

// A dev CLI has no release assets: the bundle step gives the build
// scripts of the JobVM source. The golden file has the full output.
func TestUpgradeBundleStepsFromSource(t *testing.T) {
	setVersion(t, "dev")
	f, srv := upgradeFake(t, "0.1.0", "0.1.0")
	var out bytes.Buffer
	if _, err := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.2.0"), &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if strings.Contains(s, "gh release download") {
		t.Errorf("a dev CLI gives release assets:\n%s", s)
	}
	golden(t, "upgrade-dev/stdout.txt", s)
}

func TestReleaseRepo(t *testing.T) {
	for in, want := range map[string]string{
		"": defaultReleaseRepo,
		"https://github.com/jobvm/terraform-google-jobvm/releases/download": "jobvm/terraform-google-jobvm",
		"https://github.com/acme/jobvm-mirror/releases/download/":           "acme/jobvm-mirror",
		"https://releases.example.com/jobvm":                                defaultReleaseRepo,
		"https://github.com/acme/releases/download":                         defaultReleaseRepo,
	} {
		if got := releaseRepo(in); got != want {
			t.Errorf("releaseRepo(%q) = %q, want %q", in, got, want)
		}
	}
}

// Review L3: a target image that is not an image reference (made from
// the image of the running service) stops the upgrade before main.tf
// changes. Before, the upgrade went on with the old controller_image.
func TestUpgradeInvalidTargetImageBlocks(t *testing.T) {
	f, srv := upgradeFake(t, "0.1.0", "0.1.0", "0.3.0")
	svc := "https://run.googleapis.com/v2/projects/p1/locations/us-central1/services/jobvm-controller"
	c := f.get[svc].(map[string]any)["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	c["image"] = `r/i" # x:0.1.0`
	dir := t.TempDir()
	main := "module \"jobvm\" {\n  source = \"git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.1.0\"\n  controller_image = \"r/i:0.1.0\"\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	o := upOpts("0.3.0")
	o.Dir, o.DryRun = dir, false
	var out bytes.Buffer
	code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out)
	if err != nil {
		t.Fatal(err)
	}
	if code != 1 || !strings.Contains(out.String(), `BLOCK the target image "r/i\" # x:0.3.0"`) {
		t.Errorf("exit %d, want 1 and a BLOCK line:\n%s", code, out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "main.tf")); string(b) != main {
		t.Errorf("main.tf changed:\n%s", b)
	}
}

// A comment with no end must not hide the next release with its breaking
// changes, and each code block mark of Markdown keeps its text.
func TestStripCommentsLimits(t *testing.T) {
	open := "## [1.3.0] - 2026-02-01\n- a <!-- open\n## [1.2.0] - 2026-01-01\n- **Breaking:** z"
	for in, want := range map[string]string{
		open + " <!-- c -->\nend":                open + " \nend",
		"~~~\n<!-- k -->\n~~~\n<!-- c -->x":      "~~~\n<!-- k -->\n~~~\nx",
		"````\n```\n<!-- k -->\n````\n<!--c-->x": "````\n```\n<!-- k -->\n````\nx",
	} {
		if got := stripComments(in); got != want {
			t.Errorf("%q:\ngot  %q\nwant %q", in, got, want)
		}
	}
}
