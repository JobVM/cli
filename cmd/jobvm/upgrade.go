// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/plural"
	"github.com/jobvm/cli/internal/release"
	jobvmversion "github.com/jobvm/cli/internal/version"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// changelog is the public form of CHANGELOG.md (the repository root):
// the release sections without internal words, links to internal docs or
// the "Unreleased" draft. scripts/release-notes.sh --no-draft makes it
// with the rules of docs/release-notes.md. CHANGELOG.md stays the
// internal source. The public CLI binary embeds this file, and
// jobvm upgrade prints its sections. TestChangelogCopy checks that the
// file is up to date and has no internal words.
//
//go:generate bash ../../../scripts/release-notes.sh --no-draft --out changelog.md
//go:generate bash ../../../scripts/release-dates.sh ../../internal/version/released.txt
//go:embed changelog.md
var changelog string

// Release is one version section of CHANGELOG.md.
type Release struct {
	Version string
	Date    string
	Body    string // the section text without the heading
	Notes   string // the "### Upgrade notes" part, or ""
}

var reRelease = regexp.MustCompile(`^## \[([^\]]+)\](?: - (\S+))?\s*$`)

// ParseChangelog returns the version sections, newest first. It skips
// "Unreleased" and the internal sections (see internalSection).
func ParseChangelog(text string) []Release {
	var out []Release
	var cur *Release
	var body []string
	flush := func() {
		if cur == nil {
			return
		}
		cur.Body = strings.TrimSpace(strings.Join(body, "\n"))
		cur.Notes = subsection(cur.Body, "Upgrade notes")
		if !strings.EqualFold(cur.Version, "unreleased") && !internalSection(cur.Version) {
			out = append(out, *cur)
		}
	}
	for _, l := range strings.Split(stripComments(text), "\n") {
		if m := reRelease.FindStringSubmatch(l); m != nil {
			flush()
			cur, body = &Release{Version: m[1], Date: m[2]}, nil
			continue
		}
		if cur != nil {
			if strings.HasPrefix(l, "[") && strings.Contains(l, "]: http") {
				continue // a link reference at the end of the file
			}
			body = append(body, l)
		}
	}
	flush()
	return out
}

// reFence is the start of a line that opens or closes a code block.
var reFence = regexp.MustCompile("^(?:```+|~~~+)")

// stripComments removes the HTML comments of a Markdown text: a reader on
// a web page does not see them, and the terminal must not show them. A
// comment in a code block or between backticks is code and stays. A
// comment with no end stays too, so that it hides no notes and no later
// release up to the next comment: upgrade looks for breaking changes.
func stripComments(text string) string {
	if !strings.Contains(text, "<!--") {
		return text
	}
	lines := strings.Split(text, "\n")
	var out []string
	fence, dropped := "", false // fence: the mark that opened the code block
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if m := reFence.FindString(strings.TrimSpace(l)); m != "" {
			switch {
			case fence == "":
				fence = m
			case strings.HasPrefix(m, fence): // the same mark, or a longer one
				fence = ""
			}
		}
		cut, from := false, 0
		for fence == "" {
			n := strings.Index(l[from:], "<!--")
			if n < 0 {
				break
			}
			start := from + n
			if strings.Count(l[:start], "`")%2 == 1 {
				from = start + len("<!--")
				continue
			}
			// The end can be on a later line.
			before, after, ok := strings.Cut(strings.Join(append([]string{l[start:]}, lines[i+1:]...), "\n"), "-->")
			// A second start before the end: the end is of that comment.
			if !ok || strings.LastIndex(before, "<!--") > 0 {
				break
			}
			after, _, _ = strings.Cut(after, "\n")
			l, i, cut, from = l[:start]+after, i+strings.Count(before, "\n"), true, start
		}
		blank := strings.TrimSpace(l) == ""
		if cut && blank {
			dropped = true // a line with only a comment goes away
			continue
		}
		// One of the two empty lines around that comment goes too.
		if dropped && blank && len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
			continue
		}
		dropped = false
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// internalSection tells if a section name is an internal version: a
// version that was never public, for example "0.1.0-internal" (decision
// A1 of 2026-11-30). CHANGELOG.md keeps it; scripts/release-notes.sh
// and jobvm upgrade skip it. The name parses as a pre-release, so the
// rule must come before the version compare.
func internalSection(v string) bool {
	return strings.HasSuffix(strings.ToLower(v), "-internal")
}

// subsection returns the text under "### name" up to the next "### ".
func subsection(body, name string) string {
	var out []string
	in := false
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "### ") {
			if in {
				break
			}
			in = strings.EqualFold(strings.TrimSpace(l[4:]), name)
			continue
		}
		if in {
			out = append(out, l)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// between returns the releases after from, up to and with to, newest
// first. An empty from returns all releases up to to.
func between(rs []Release, from, to string) []Release {
	tv, err := jobvmversion.Parse(to)
	if err != nil {
		return nil
	}
	fv, ferr := jobvmversion.Parse(from)
	var out []Release
	for _, r := range rs {
		rv, err := jobvmversion.Parse(r.Version)
		if err != nil || jobvmversion.Compare(rv, tv) > 0 {
			continue
		}
		if ferr == nil && jobvmversion.Compare(rv, fv) <= 0 {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Upgrade check results.
const (
	upOK    = "OK"
	upWarn  = "WARN"
	upBlock = "BLOCK"
)

type upCheck struct{ Status, Text string }

// upgradeOpts are the inputs of "jobvm upgrade".
type upgradeOpts struct {
	c               common
	To              string
	DryRun          bool
	ControllerImage string
	Dir             string // the Terraform root that jobvm init wrote
	// DirFound: the user gave no --dir, and ./jobvm-install has a main.tf of
	// this install. The command then asks before it changes the file.
	DirFound       bool
	AllowDowngrade bool
	Notes          bool   // print all release notes, not only what a user must do or know
	Changelog      string // CHANGELOG.md text
}

func upgradeCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	o, err := parseUpgrade(args, out)
	if err != nil {
		return 2, err
	}
	api, err := gcpAPI(ctx, o.c)
	if err != nil {
		return 2, err
	}
	return runUpgrade(ctx, api, &http.Client{Timeout: 15 * time.Second}, o, out)
}

// parseUpgrade reads and checks the arguments of "jobvm upgrade".
func parseUpgrade(args []string, out io.Writer) (upgradeOpts, error) {
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	var o upgradeOpts
	o.c.bindInstall(fs)
	fs.StringVar(&o.To, "to", "", "the target release version, for example 0.2.0 (default: the version of this CLI)")
	fs.BoolVar(&o.DryRun, "dry-run", false, "print the plan and the steps; change no file")
	fs.StringVar(&o.ControllerImage, "controller-image", "", "the controller image of the target version (default: the current image path with the tag TO)")
	fs.StringVar(&o.Dir, "dir", "", "the Terraform root with the main.tf of the install. Without --dry-run, the command updates main.tf (a local file only) and keeps a copy (default: ./jobvm-install when it has the main.tf of this install; then the command asks first)")
	fs.BoolVar(&o.AllowDowngrade, "allow-downgrade", false, "allow a target version lower than the installed version (a rollback)")
	fs.BoolVar(&o.Notes, "notes", false, "print all release notes of the upgrade, not only the upgrade notes and the known issues")
	clPath := fs.String("changelog", "", "read the release notes of this file (CHANGELOG.md or docs/release-notes.md) instead of the copy in the binary")
	if err := parseFlags(fs, args, out, upgradeUsage); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, errors.New("usage: jobvm upgrade [--to VERSION] [--dry-run] [--dir DIR] [--controller-image IMAGE] --project P")
	}
	if o.To == "" {
		if !releaseCLI() {
			return o, errors.New("this CLI is a development build: give the target version with --to VERSION")
		}
		o.To = version
	}
	if _, err := jobvmversion.Parse(o.To); err != nil {
		return o, fmt.Errorf("--to: %w", err)
	}
	o.To = strings.TrimPrefix(o.To, "v")
	if o.ControllerImage != "" {
		if err := checkImageRef("--controller-image", o.ControllerImage); err != nil {
			return o, err
		}
	}
	if o.Dir == "" {
		if _, ok := readMainTF(installDir); ok {
			o.Dir, o.DirFound = installDir, true
		}
	}
	if err := o.useMainTF(); err != nil {
		if !o.DirFound || o.c.project == "" {
			return o, err
		}
		o.Dir, o.DirFound = "", false // the folder is of another install
	}
	if o.c.project == "" {
		return o, o.noInstall()
	}
	if err := o.c.check(); err != nil {
		return o, err
	}
	o.Changelog = changelog
	if *clPath != "" {
		b, err := os.ReadFile(*clPath)
		if err != nil {
			return o, err
		}
		o.Changelog = string(b)
	}
	return o, nil
}

// installDir is the default folder of jobvm install.
const installDir = "jobvm-install"

// noInstall is the error when no flag and no main.tf names the project.
func (o *upgradeOpts) noInstall() error {
	path, why := "./"+installDir+"/main.tf", "there is no such file in this folder"
	if o.Dir != "" {
		path, why = filepath.Join(o.Dir, "main.tf"), "there is no such file"
	}
	if _, ok := readMainTF(cmp.Or(o.Dir, installDir)); ok {
		why = "it has no project_id"
	}
	return fmt.Errorf("the install is not known: jobvm upgrade reads it from %s, and %s. Do one of these:\n"+
		"  - Give the folder that has the main.tf of the install: jobvm upgrade --dir DIR\n"+
		"  - Print the plan only, with no folder: jobvm upgrade --dry-run --project PROJECT (and --region, --name when they are not the defaults)", path, why)
}

// useMainTF takes the project, the region and the name of the install from
// the main.tf of --dir. The command changes that file, so a flag with
// another value is an error: the plan of one install must not go into the
// main.tf of another install.
func (o *upgradeOpts) useMainTF() error {
	v, ok := readMainTF(o.Dir)
	if !ok {
		return nil // runUpgrade reports a file that it cannot read
	}
	set := map[string]bool{}
	o.c.fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	b, err := os.ReadFile(filepath.Join(o.Dir, "main.tf"))
	if err != nil {
		return err
	}
	block := moduleBlock(string(b))
	for _, f := range [][2]string{{"project", "project_id"}, {"region", "region"}, {"name", "name"}} {
		if a := tfAttrOf(block, f[1]); a.Set && !a.Literal && !set[f[0]] {
			return fmt.Errorf("%s sets %s with an expression, so jobvm upgrade does not know the install. Give --%s with the value", filepath.Join(o.Dir, "main.tf"), f[1], f[0])
		}
	}
	for _, f := range [][3]string{{"project", o.c.project, v.Project}, {"region", o.c.region, v.Region}, {"name", o.c.name, v.Name}} {
		if set[f[0]] && f[2] != "" && f[1] != f[2] {
			return fmt.Errorf("%s is of another install: it has %s %q, and the command has --%s %s. Give the --dir of the install, or leave out --%s. With more than one module block in the folder, jobvm upgrade reads the module \"jobvm\" only: change the other module by hand",
				filepath.Join(o.Dir, "main.tf"), f[0], f[2], f[0], f[1], f[0])
		}
	}
	fillFromMainTF(&o.c, set, o.Dir)
	return nil
}

// targetImage returns the image path with the tag of the version to. A
// digest reference gives "". The public image has only tags with a "v"
// (v1.2.0). An own image keeps the form of its tag: a "v" stays when the
// tag of now is a version with a "v".
func targetImage(cur, to string) string {
	if cur == "" || strings.Contains(cur, "@") {
		return ""
	}
	name, tag := cur, ""
	if i := strings.LastIndex(cur, ":"); i > strings.LastIndex(cur, "/") {
		name, tag = cur[:i], cur[i+1:]
	}
	if gcpdoctor.ClassifyImage(name).Public || reVTag.MatchString(tag) {
		to = "v" + to
	}
	return name + ":" + to
}

// reVTag is an image tag that is a version with a "v".
var reVTag = regexp.MustCompile(`^v\d+\.\d+\.\d+`)

// swapFolder replaces the version folder of a bundle path.
func swapFolder(path, prefix, to string) string {
	head, rest, ok := strings.Cut(path, "/"+prefix+"/")
	if !ok {
		return ""
	}
	_, file, _ := strings.Cut(rest, "/")
	return head + "/" + prefix + "/" + to + "/" + file
}

// upgradePlan is what runUpgrade found and prints.
type upgradePlan struct {
	From, To  string
	Versions  gcpdoctor.Versions
	Releases  []Release
	Checks    []upCheck
	Image     string
	CachePath string // the target cache bundle path, "" when the cache is off
	OtelPath  string // the target collector bundle path, "" when not used
	TFChanges []string
	TFByHand  bool   // rewriteMainTF changed nothing and tells what a person must change
	TFNew     string // the new main.tf, "" for no change
	// Public is true when the install uses the public controller image:
	// main.tf has no controller_image line, so the module version pins
	// the image (terraform/release.tf). Then no image build is necessary.
	Public bool
	// Upload is true when a bundle of the target version is not there and the
	// controller does not copy it.
	Upload bool
	// CopyFrom is the release location (release_base_url) when the
	// controller of the target version copies the missing bundles at
	// start. "" when the bundles need an upload.
	CopyFrom string
	// Missing is true when the controller has a bundle to copy.
	Missing bool
	// Repo is the GitHub repository (OWNER/NAME) of the release assets
	// for the bundle step. "" for a dev build: then the step gives the
	// build scripts of the JobVM source.
	Repo string
	// Down is true for a target lower than the installed version.
	Down bool
}

// The public release links (decision A18). The GitHub release of jobvm/cli
// has the release notes and the CLI archives of each version. The site
// page lists all versions with links to these releases.
const (
	releaseTagURL = "https://github.com/jobvm/cli/releases/tag/v"
	releasesPage  = "https://jobvm.dev/releases"
)

// releaseNotesURL is the GitHub release of version v in jobvm/cli.
func releaseNotesURL(v string) string { return releaseTagURL + v }

// defaultReleaseRepo has the release assets of each JobVM version
// (release_base_url, terraform/release.tf).
const defaultReleaseRepo = "jobvm/terraform-google-jobvm"

// releaseRepo gives the GitHub repository of a release_base_url of the
// form https://github.com/OWNER/NAME/releases/download. For another URL
// (a mirror folder) or no URL, it gives the default repository.
func releaseRepo(base string) string {
	r, ok := strings.CutPrefix(strings.TrimSuffix(base, "/"), "https://github.com/")
	if !ok {
		return defaultReleaseRepo
	}
	r, ok = strings.CutSuffix(r, release.GitHubSuffix)
	if !ok || strings.Count(r, "/") != 1 {
		return defaultReleaseRepo
	}
	return r
}

// usesPublicImage tells if an install uses the public controller image.
// With the main.tf of the install, the answer is "no controller_image
// line". Without main.tf, the answer comes from the image of the service:
// the public image on ghcr.io, a mirror, or the proxy repository
// (gcpdoctor.ClassifyImage).
func usesPublicImage(mainTF string, haveTF bool, image string) bool {
	if haveTF {
		for _, l := range strings.Split(mainTF, "\n") {
			if reCtlImage.MatchString(l) {
				return false
			}
		}
		return true
	}
	return gcpdoctor.ClassifyImage(image).Public
}

func (p *upgradePlan) add(status, format string, a ...any) {
	p.Checks = append(p.Checks, upCheck{status, fmt.Sprintf(format, a...)})
}

func (p *upgradePlan) blocked() bool {
	for _, c := range p.Checks {
		if c.Status == upBlock {
			return true
		}
	}
	return false
}

func runUpgrade(ctx context.Context, api gcpdoctor.API, hc *http.Client, o upgradeOpts, out io.Writer) (int, error) {
	f := gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: o.c.name, Project: o.c.project, Region: o.c.region})
	if f.Service == nil {
		return 2, noService(f, o.c)
	}
	p := &upgradePlan{To: o.To, Versions: gcpdoctor.ReadVersions(ctx, hc, f)}
	v := p.Versions
	p.From = v.Release()

	// 1. The versions now.
	tv, _ := jobvmversion.Parse(o.To)
	fv, ferr := jobvmversion.Parse(p.From)
	switch {
	case ferr != nil:
		p.add(upWarn, "the installed version is unknown (%q): an install before 0.1.0 or a dev build; the plan assumes all changes up to %s", p.From, o.To)
	case jobvmversion.Compare(tv, fv) < 0:
		p.Down = true
		if o.AllowDowngrade {
			p.add(upWarn, "%s is lower than the installed %s: this is a rollback (%s, Rollback)", o.To, p.From, docsurl.URL("docs/upgrade.md"))
		} else {
			p.add(upBlock, "%s is lower than the installed %s; give --allow-downgrade for a rollback", o.To, p.From)
		}
	case jobvmversion.Compare(tv, fv) == 0:
		p.add(upOK, "the install is at %s already; the steps repair the parts that differ", o.To)
	default:
		p.add(upOK, "upgrade %s to %s", p.From, o.To)
	}
	if m := v.Mismatch(); len(m) > 0 {
		p.add(upWarn, "the parts of the install differ now: %s (release %s)", strings.Join(m, ", "), p.From)
	}

	// 2. The release notes.
	all := ParseChangelog(o.Changelog)
	found := false
	for _, r := range all {
		if jobvmversion.Same(r.Version, o.To) {
			found = true
		}
	}
	if !found {
		p.add(upBlock, "the release notes have no section for %s; use a jobvm CLI of that version or --changelog", o.To)
	}
	if ferr == nil && jobvmversion.Compare(tv, fv) < 0 {
		p.Releases = between(all, o.To, p.From) // the changes that the rollback takes away
	} else if ferr == nil {
		p.Releases = between(all, p.From, o.To)
	} else {
		p.Releases = between(all, "", o.To)
	}
	if n := len(p.Releases); n > 1 {
		p.add(upWarn, "the upgrade crosses %d releases; read the upgrade notes of each one", n)
	}
	if ferr == nil && (tv.Major != fv.Major || (tv.Major == 0 && tv.Minor != fv.Minor)) {
		p.add(upWarn, "a change of the %s version: it can contain changes that are not compatible", map[bool]string{true: "major", false: "minor (0.x)"}[tv.Major != fv.Major])
	}

	// 3. The bundles must be in the bucket before the controller changes.
	// A new controller sends the new bundle path to each new VM.
	if v.CacheBundlePath != "" {
		p.CachePath = swapFolder(v.CacheBundlePath, "jobvm-cache", o.To)
		if v.CacheBundle != "" && !jobvmversion.Same(v.CacheBundle, p.From) && p.From != "" {
			p.add(upWarn, "cache_bundle_version is pinned to %s; set it to \"\" so that it follows jobvm_version", v.CacheBundle)
		}
	}
	if v.OtelcolPath != "" {
		p.OtelPath = swapFolder(v.OtelcolPath, "jobvm-otelcol", o.To)
		if v.Otelcol != "" && !jobvmversion.Same(v.Otelcol, p.From) && p.From != "" {
			p.add(upWarn, "vm_otelcol_version is pinned to %s; set it to \"\" so that it follows jobvm_version", v.Otelcol)
		}
	}
	// A release install (release_base_url, JOBVM_RELEASE_BASE_URL) gets
	// the bundles from the release: at start, the controller of o.To
	// copies the missing bundles of its version (bundlemirror.go). A dev
	// CLI or a dev install has no such release: then the upload is a must.
	base := f.Get("JOBVM_RELEASE_BASE_URL", "")
	if base != "" && releaseCLI() && p.From != jobvmversion.Dev {
		p.CopyFrom = base
	}
	// A release CLI gives the release assets of o.To for the bundle step.
	// A dev build (a dev CLI or the target dev) has no release: then the
	// step gives the build scripts of the JobVM source.
	if releaseCLI() && o.To != jobvmversion.Dev {
		p.Repo = releaseRepo(base)
	}
	rel := &release.Source{BaseURL: p.CopyFrom, Client: hc}
	for _, b := range []struct{ name, lack, path string }{
		{"cache bundle", "no cache", p.CachePath}, {"collector bundle", "no jobvm-otelcol", p.OtelPath},
	} {
		if b.path == "" {
			continue
		}
		for _, arch := range []string{"x64", "arm64"} {
			obj := strings.ReplaceAll(b.path, "{arch}", arch)
			bk, name, _ := strings.Cut(strings.TrimPrefix(obj, "gs://"), "/")
			ok, err := gcpdoctor.ObjectExists(ctx, api, bk, name)
			switch {
			case err != nil:
				p.Upload = true
				p.add(upWarn, "%s %s: cannot read %s: %v", b.name, arch, obj, err)
			case ok:
				p.add(upOK, "%s %s of %s is in the bucket", b.name, arch, o.To)
			default:
				relPath, copies := releasePath(name)
				if p.CopyFrom == "" || bk != v.ArtifactsBucket || !copies {
					p.Upload = true
					p.add(upBlock, "%s %s of %s is not in the bucket (%s); upload it before the controller (step 1)", b.name, arch, o.To, obj)
					continue
				}
				if err := rel.Head(ctx, o.To, relPath); err != nil {
					p.Upload = true
					p.add(upWarn, "%s %s of %s is not in the bucket (%s); the copy will fail: %v; upload it before the controller (step 1)", b.name, arch, o.To, obj, err)
					continue
				}
				p.Missing = true
				p.add(upWarn, "%s %s of %s is not in the bucket (%s); the controller of %s copies it from %s after the apply; a VM that starts before the copy ends has %s in its first job",
					b.name, arch, o.To, obj, o.To, rel.URL(o.To, relPath), b.lack)
			}
		}
	}

	// 4. The controller image. The Terraform root comes first: without a
	// controller_image line, the module version pins the public image.
	var tfText string
	var tfErr error
	if o.Dir != "" {
		var b []byte
		b, tfErr = os.ReadFile(filepath.Join(o.Dir, "main.tf"))
		tfText = string(b)
	}
	if ferr == nil && jobvmversion.Compare(tv, fv) == 0 && len(v.Mismatch()) == 0 && o.ControllerImage == "" && len(p.Checks) == okChecks(p.Checks) {
		same, _, _ := rewriteMainTF(tfText, o.To, "")
		if o.Dir == "" || tfErr == nil && same == tfText {
			fmt.Fprintf(out, "jobvm upgrade: %s on %s/%s\nNothing to do: the install has version %s, and each part of it has this version.\n", o.c.name, o.c.project, o.c.region, o.To)
			return 0, nil
		}
	}
	p.Public = o.ControllerImage == "" && usesPublicImage(tfText, o.Dir != "" && tfErr == nil, v.Image)
	p.Image = o.ControllerImage
	if p.Image == "" && !p.Public {
		p.Image = targetImage(v.Image, o.To)
	}
	switch {
	case p.Public:
		// The module release pins the public image of its version by
		// digest (terraform/release.tf, controller_image_digest). The CLI
		// does not know that digest.
		p.Image = ""
		p.add(upOK, "the module version pins the controller image (the public image v%s, by digest); no image build (doctor gcp.versions checks the version after the apply)", o.To)
	case p.Image == "":
		p.add(upBlock, "the current image %q has no tag to replace; give --controller-image", v.Image)
	case !reImage.MatchString(p.Image):
		// The target image comes from the image of the running service,
		// not from a flag. The upgrade stops before it changes a file
		// (review L3); before, it kept the old controller_image.
		p.add(upBlock, "the target image %q (from the current image %q) is not an image reference; give --controller-image", p.Image, v.Image)
	case p.Image == v.Image && p.From != o.To:
		p.add(upWarn, "the image path %s does not change; Terraform then makes no new revision. Use a new tag for each version", p.Image)
	default:
		p.add(upOK, "controller image %s (the CLI does not read the image; doctor gcp.versions checks the version after the apply)", p.Image)
	}

	// 5. The Terraform root.
	if o.Dir != "" {
		path := filepath.Join(o.Dir, "main.tf")
		if tfErr != nil {
			p.add(upBlock, "read %s: %v", path, tfErr)
		} else {
			img := p.Image
			if p.Public {
				img = "" // the module version pins the image: no line to set
			}
			nt, changes, notes := rewriteMainTF(tfText, o.To, img)
			p.TFChanges, p.TFByHand = changes, len(notes) > 0 && nt == tfText
			for _, n := range notes {
				p.add(upWarn, "%s: %s", path, n)
			}
			if nt != tfText {
				p.TFNew = nt
			}
		}
	}

	writeUpgrade(out, p, o)
	if p.blocked() {
		return 1, nil
	}
	if o.Dir != "" && p.TFNew != "" && !o.DryRun {
		path := filepath.Join(o.Dir, "main.tf")
		if o.DirFound && !confirmMainTF(out, path) {
			fmt.Fprintf(out, "\n%s did not change, so the upgrade is not done (exit code %d). To change it with no question, add --dir %s to this command.\n", path, exitApproval, core.ShellQuote(o.Dir))
			return exitApproval, nil
		}
		old, err := keepMainTF(path, p.From, tfText)
		if err != nil {
			return 2, err
		}
		// A main.tf that is a link stays a link: the change goes to its target.
		target := path
		if p, err := filepath.EvalSymlinks(path); err == nil {
			target = p
		}
		mode := os.FileMode(0o644)
		if fi, err := os.Lstat(target); err == nil && fi.Mode().IsRegular() {
			mode = fi.Mode().Perm()
		}
		if err := writeFileNoFollow(target, []byte(p.TFNew), mode); err != nil {
			return 2, err
		}
		fmt.Fprintf(out, "\nUpdated %s. The file of before is %s.\nRun step 3 now: %s init -upgrade, then plan, then apply. Or: jobvm apply --dir %s\n", path, old, defaultIaC(), core.ShellQuote(o.Dir))
	}
	if p.TFByHand && !o.DryRun {
		fmt.Fprintf(out, "\n%s did not change, so the upgrade is not done (exit code %d). Change it yourself, as the WARN lines tell.\n", filepath.Join(o.Dir, "main.tf"), exitApproval)
		return exitApproval, nil
	}
	if o.Dir == "" && !o.DryRun {
		fmt.Fprintf(out, "\nNo main.tf changed, so the upgrade is not done (exit code %d). Do the steps, or give the folder of the install with --dir DIR. To read the plan only, add --dry-run.\n", exitApproval)
		return exitApproval, nil
	}
	return 0, nil
}

// okChecks counts the checks with no problem.
func okChecks(cs []upCheck) (n int) {
	for _, c := range cs {
		if c.Status == upOK {
			n++
		}
	}
	return n
}

// confirmMainTF asks before the change of a main.tf that no flag named.
// With no terminal, the answer is no.
func confirmMainTF(out io.Writer, path string) bool {
	if !atTerminal() {
		return false
	}
	fmt.Fprintf(out, "\nChange %s now (the lines of step 3)? [y/N]: ", path)
	line, _ := bufio.NewReader(stdin).ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes"
}

// keepMainTF writes a copy of main.tf beside it. A copy of the same version
// stays: a second run before the apply must not replace the first file.
func keepMainTF(path, from, text string) (string, error) {
	if _, err := jobvmversion.Parse(from); err != nil {
		from = "upgrade"
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
		mode = fi.Mode().Perm()
	}
	old := path + ".before-" + from
	f, err := os.OpenFile(old, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if errors.Is(err, os.ErrExist) {
		return old, nil
	}
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(text)
	return old, errors.Join(err, f.Close())
}

// summary is the first sentence of the plan.
func (p *upgradePlan) summary(from string) string {
	count := func(status, word string) string {
		n := 0
		for _, c := range p.Checks {
			if c.Status == status {
				n++
			}
		}
		if n == 1 {
			return "1 " + word
		}
		return fmt.Sprintf("%d %ss", n, word)
	}
	if p.blocked() {
		return fmt.Sprintf("You cannot change this install from %s to %s yet: %s, %s (see Checks).", from, p.To, count(upBlock, "problem"), count(upWarn, "warning"))
	}
	return fmt.Sprintf("You can change this install from %s to %s: 0 problems, %s. Jobs that run now finish on their VMs.", from, p.To, count(upWarn, "warning"))
}

func writeUpgrade(out io.Writer, p *upgradePlan, o upgradeOpts) {
	w := func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }
	v := p.Versions
	from := p.From
	if from == "" {
		from = "unknown"
	}
	w("jobvm upgrade: %s on %s/%s, %s -> %s", o.c.name, o.c.project, o.c.region, from, p.To)
	w("%s", p.summary(from))
	w("")
	w("Checks:")
	for _, st := range []string{upBlock, upWarn, upOK} { // the problems first
		for _, c := range p.Checks {
			if c.Status == st {
				w("  %-5s %s", c.Status, c.Text)
			}
		}
	}
	w("")
	flags := "--project " + core.ShellQuote(o.c.project) + " --region " + core.ShellQuote(o.c.region)
	if o.c.name != "jobvm" {
		flags += " --name " + core.ShellQuote(o.c.name)
	}
	tfdir := o.Dir
	if tfdir == "" {
		tfdir = "DIR"
	}
	iac := defaultIaC()
	w("Steps (in this order):")
	switch {
	case p.CachePath == "" && p.OtelPath == "":
		w("1. Bundles: nothing to do (the cache and jobvm-otelcol are off).")
	case !p.Upload && p.Missing:
		w("1. Bundles of %s: nothing to do. After step 3, the controller copies the missing bundles from the release. To upload them before: %s", p.To, docsurl.URL("docs/upgrade.md#order-of-the-upgrade-steps"))
	case !p.Upload:
		w("1. Bundles of %s: nothing to do (they are in the bucket).", p.To)
	default:
		w("1. Upload the bundles of %s. Upload first: running VMs keep the old folder, and new VMs get the new folder only after step 3.", p.To)
		if p.Repo != "" {
			writeReleaseBundleSteps(w, p)
		} else {
			writeSourceBundleSteps(w, p)
		}
	}
	img := p.Image
	if img == "" {
		img = "IMAGE"
	}
	if p.Public {
		if p.Image == "" {
			img = "the public image v" + p.To
		}
		w("2. No image build: the module version pins the controller image (%s). Step 3 sets the version.", img)
	} else if gcpdoctor.ClassifyImage(p.Image).Public {
		w("2. No image build: %s is the public image of the release.", img)
	} else if p.Repo != "" {
		// docs/upgrade.md, step 3: a copy of the public image of the
		// release (one digest, signed), or a build from the JobVM source.
		// The CLI does not read the registry: the image can be there.
		w("2. Only when %s is not in your registry yet: copy the public controller image of v%s to it:", img, p.To)
		w("   crane copy %s:v%s %s", gcpdoctor.PublicImageRepo, p.To, img)
		w("   Or, in the JobVM source at the tag v%s, build and push it:", p.To)
		w("   docker build --build-arg JOBVM_VERSION=%s -t %s controller/ && docker push %s", p.To, img, img)
	} else {
		w("2. Build and push the controller image (in the JobVM source):")
		w("   docker build --build-arg JOBVM_VERSION=%s -t %s controller/ && docker push %s", p.To, img, img)
	}
	w("3. Update the Terraform root and apply it:")
	if len(p.TFChanges) > 0 {
		verb := "jobvm upgrade (without --dry-run) makes these changes in"
		if !o.DryRun {
			verb = "this run makes these changes in"
		}
		w("   %s %s/main.tf:", verb, tfdir)
		for _, c := range p.TFChanges {
			w("     %s", c)
		}
	} else if p.Public {
		w("   in the module block: source ...?ref=v%s, jobvm_version = %q", p.To, p.To)
	} else {
		w("   in the module block: source ...?ref=v%s, controller_image = %q, jobvm_version = %q", p.To, img, p.To)
	}
	w("   %s -chdir=%s init -upgrade && %s -chdir=%s plan -out tfplan", iac, core.ShellQuote(tfdir), iac, core.ShellQuote(tfdir))
	w("   Read the plan: expect a new Cloud Run revision (image, JOBVM_VERSION, bundle paths, and in some versions its start settings), and the changes that the upgrade notes name.")
	w("   With alerts on, expect also a replacement of time_sleep.alert_metrics[0]. It is only a timer (60 s): no alert and no data goes. Then:")
	w("   %s -chdir=%s apply tfplan", iac, core.ShellQuote(tfdir))
	w("   When the apply stops with \"API has not been used in project\", a new API is not ready yet. Wait 5 minutes, then run the plan and the apply again: Terraform continues where it stopped.")
	down := ""
	if o.AllowDowngrade {
		down = " --allow-downgrade"
	}
	w("   Or let jobvm run these commands, check the plan and ask you: jobvm apply --dir %s%s", core.ShellQuote(tfdir), down)
	w("4. Verify:")
	w("   jobvm doctor %s --stage deployed --only gcp.versions,gcp.cache,gcp.run", flags)
	w("   jobvm doctor %s", flags)
	w("   Run one job, then: jobvm logs %s --full <job-id>", flags)
	if cmd := rollbackCommand(p, o, flags); cmd != "" {
		back := "Rollback"
		if p.Down {
			back = "To return to " + p.From
		}
		w("%s: %s", back, cmd)
		w("   Keep the bundle folders of %s in the bucket until you do not need a rollback.", p.From)
	} else {
		w("Rollback: apply the old Terraform root with the old image %s again. Keep the old bundle folders in the bucket.", v.Image)
	}
	w("")
	w("Installed parts:")
	for _, part := range v.Parts() {
		w("  %-17s %s", part[0], part[1])
	}
	if v.ControllerErr != "" {
		w("  controller: %s", v.ControllerErr)
	}
	w("  image             %s", v.Image)
	writeNotes(w, p, o.Notes)
	if p.blocked() {
		w("")
		w("BLOCKED: fix the BLOCK items first. Nothing was changed.")
	} else if o.DryRun {
		w("")
		w("Dry run: nothing was changed.")
	}
}

// writeNotes prints the release notes: with all, each section one time.
// Without it, only what a user must do or know (the upgrade notes, and the
// known issues of the target), and how to read the other items.
func writeNotes(w func(string, ...any), p *upgradePlan, all bool) {
	if len(p.Releases) == 0 {
		return
	}
	text := func(s string) {
		for _, l := range strings.Split(s, "\n") {
			w("%s", strings.TrimRight("    "+l, " "))
		}
	}
	w("")
	if all {
		w("Release notes:")
		for _, r := range p.Releases {
			w("")
			w("  ## %s %s", r.Version, r.Date)
			text(r.Body)
		}
	} else {
		var parts [][2]string
		more := 0
		for _, r := range p.Releases {
			more += countItems(r.Body) - countItems(r.Notes) - countItems(subsection(r.Body, "Highlights"))
			if r.Notes != "" {
				parts = append(parts, [2]string{r.Version + " upgrade notes:", r.Notes})
			}
			if k := subsection(r.Body, "Known issues"); k != "" && jobvmversion.Same(r.Version, p.To) {
				more -= countItems(k)
				parts = append(parts, [2]string{r.Version + " known issues:", k})
			}
		}
		if len(parts) == 0 {
			w("Release notes: the releases of this upgrade have no upgrade notes.")
		} else if p.Down {
			w("The rollback takes away these versions. Their notes:")
		} else {
			w("Read before the apply:")
		}
		for _, x := range parts {
			w("")
			w("  %s", x[0])
			text(x[1])
		}
		if more > 0 {
			w("")
			w("  %s not shown. To read all, add --notes to this command.", plural.N(more, "other change is", "other changes are"))
		}
	}
	w("")
	w("  The release of %s: %s", p.To, releaseNotesURL(p.To))
	w("  All versions: %s", releasesPage)
}

// countItems counts the items of a list, not their sub-items.
func countItems(text string) (n int) {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "- ") {
			n++
		}
	}
	return n
}

// rollbackCommand gives the jobvm upgrade command that sets the install
// back to its version and its image of now. An own image is in the command
// with its full reference: the tag can have another form than the version
// (v1.1.0), and a digest has no tag to replace. The public image is not:
// the module version pins it. "" when no command can do the rollback.
func rollbackCommand(p *upgradePlan, o upgradeOpts, flags string) string {
	if _, err := jobvmversion.Parse(p.From); err != nil || p.From == jobvmversion.Dev {
		return ""
	}
	cmd := "jobvm upgrade " + flags + " --to " + p.From
	if !p.Down { // back from a rollback is an upgrade
		cmd += " --allow-downgrade"
	}
	if !p.Public {
		if !reImage.MatchString(p.Versions.Image) {
			return ""
		}
		cmd += " --controller-image " + core.ShellQuote(p.Versions.Image)
	}
	if o.Dir != "" {
		cmd += " --dir " + core.ShellQuote(o.Dir)
	}
	return cmd
}

// writeReleaseBundleSteps gives the commands that copy the bundles of
// p.To from the release assets into the bucket, with a SHA-256 check
// against SHA256SUMS (docs/upgrade.md, step 2).
func writeReleaseBundleSteps(w func(string, ...any), p *upgradePlan) {
	type bundle struct {
		dir   string
		files []string
	}
	var bs []bundle
	for _, path := range []string{p.CachePath, p.OtelPath} {
		if path == "" {
			continue
		}
		b := bundle{dir: strings.TrimSuffix(path, lastSeg(path))}
		for _, arch := range []string{"x64", "arm64"} {
			b.files = append(b.files, strings.ReplaceAll(lastSeg(path), "{arch}", arch))
		}
		bs = append(bs, b)
	}
	if len(bs) == 0 {
		return
	}
	dl := fmt.Sprintf("   gh release download v%s --repo %s", p.To, p.Repo)
	for _, b := range bs {
		for _, f := range b.files {
			dl += fmt.Sprintf(" --pattern '%s'", f)
		}
	}
	w("   # the release assets of v%s, with a check against SHA256SUMS", p.To)
	w("%s --pattern 'SHA256SUMS'", dl)
	w("   sha256sum --ignore-missing -c SHA256SUMS")
	for _, b := range bs {
		w("   gcloud storage cp %s %s", strings.Join(b.files, " "), b.dir)
	}
}

// writeSourceBundleSteps gives the build scripts of the JobVM source. A
// dev build has no release assets.
func writeSourceBundleSteps(w func(string, ...any), p *upgradePlan) {
	w("   git checkout v%s   # in the JobVM source", p.To)
	if p.CachePath != "" {
		w("   JOBVM_VERSION=%s cache/build-bundle.sh out %s", p.To, strings.TrimSuffix(p.CachePath, "/"+lastSeg(p.CachePath)))
	}
	if p.OtelPath != "" {
		flavor := ""
		if f, ok := strings.CutPrefix(lastSeg(p.OtelPath), "jobvm-otelcol-"); ok && !strings.HasPrefix(f, "{arch}") {
			flavor = "-f " + strings.TrimSuffix(f, "-{arch}.tar.gz") + " "
		}
		w("   JOBVM_VERSION=%s otelcol/build.sh %sout %s", p.To, flavor, strings.TrimSuffix(p.OtelPath, "/"+lastSeg(p.OtelPath)))
	}
}

func lastSeg(s string) string { return s[strings.LastIndex(s, "/")+1:] }

// releasePath maps a bucket object KIND/VERSION/FILE to the release file
// KIND/FILE, as the controller copy does (bundlemirror.go). The second
// result is false when the controller does not copy the object.
func releasePath(object string) (string, bool) {
	parts := strings.Split(object, "/")
	if len(parts) != 3 || (parts[0] != "jobvm-cache" && parts[0] != "jobvm-otelcol") || parts[1] == jobvmversion.Dev {
		return "", false
	}
	return parts[0] + "/" + parts[2], true
}

var (
	reSourceRef = regexp.MustCompile(`^(\s*source\s*=\s*")([^"]*)(")`)
	reCtlImage  = regexp.MustCompile(`^(\s*controller_image\s*=\s*")([^"]*)(")`)
	reVersion   = regexp.MustCompile(`^(\s*)(#\s*)?jobvm_version\s*=.*$`)
	reRefParam  = regexp.MustCompile(`([?&]ref=)[^&"]*`)
	reModEnd    = regexp.MustCompile(`^\}\s*(?:(?:#|//).*)?$`)
)

// rewriteMainTF sets the module source ref, controller_image and
// jobvm_version in the module "jobvm" block of a main.tf that jobvm init
// wrote. It returns the new text, the changes, and notes for the parts it
// could not change.
func rewriteMainTF(src, to, image string) (string, []string, []string) {
	lines := strings.Split(src, "\n")
	var changes, notes []string
	start, end := -1, -1
	for i, l := range lines {
		if start < 0 && strings.HasPrefix(strings.TrimSpace(l), `module "jobvm"`) {
			start = i
		} else if start >= 0 && reModEnd.MatchString(l) {
			end = i
			break
		}
	}
	if start < 0 || end < 0 {
		return src, nil, []string{`no module "jobvm" block; change the module yourself`}
	}
	setVersion, imageLine := false, -1
	for i := start + 1; i < end; i++ {
		l := lines[i]
		if m := reSourceRef.FindStringSubmatch(l); m != nil {
			if !reRefParam.MatchString(m[2]) {
				notes = append(notes, fmt.Sprintf("the module source %q has no ?ref=; check out v%s in that source yourself", m[2], to))
				continue
			}
			ns := reRefParam.ReplaceAllString(m[2], "${1}v"+to)
			if ns != m[2] {
				lines[i] = m[1] + ns + m[3] + l[len(m[0]):]
				changes = append(changes, fmt.Sprintf("source = %q", ns))
			}
			continue
		}
		if m := reCtlImage.FindStringSubmatch(l); m != nil {
			imageLine = i
			if image != "" && m[2] != image {
				if !reImage.MatchString(image) {
					// The flag check refuses such a value; this guards
					// an image of another source (audit finding A-03).
					notes = append(notes, fmt.Sprintf("the image %q is not an image reference; set controller_image yourself", image))
					continue
				}
				// m[1] ends with the opening quote; hcl writes its own.
				lines[i] = strings.TrimSuffix(m[1], `"`) + hcl(image) + l[len(m[0]):]
				changes = append(changes, fmt.Sprintf("controller_image = %q", image))
			}
			continue
		}
		if m := reVersion.FindStringSubmatch(l); m != nil && !setVersion {
			nl := m[1] + fmt.Sprintf("jobvm_version = %q", to)
			if nl != l {
				lines[i] = nl
				changes = append(changes, fmt.Sprintf("jobvm_version = %q", to))
			}
			setVersion = true
		}
	}
	if !setVersion {
		at := imageLine
		if at < 0 {
			at = start
		}
		indent := "  "
		lines = append(lines[:at+1], append([]string{indent + fmt.Sprintf("jobvm_version    = %q", to)}, lines[at+1:]...)...)
		changes = append(changes, fmt.Sprintf("jobvm_version = %q", to))
	}
	if imageLine < 0 && image != "" {
		notes = append(notes, "no controller_image line in the module block")
	}
	return strings.Join(lines, "\n"), changes, notes
}
