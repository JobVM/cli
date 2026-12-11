// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package migrate rewrites the runs-on values of GitHub Actions workflow
// files from the labels of other runners to JobVM labels.
//
// The rewrite is line-based. It changes only the runs-on value and keeps
// the comments and the format of the file. It never changes a value that
// it cannot map: it reports that value with a reason. docs/migrate/labels.md
// has the full mapping table.
package migrate

import (
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/labels"
)

// Source names. The flag --from takes these names.
const (
	SourceGitHub     = "github"
	SourceRunsOn     = "runson"
	SourceBlacksmith = "blacksmith"
	SourceWarpBuild  = "warpbuild"
	SourceNamespace  = "namespace"
	SourceUbicloud   = "ubicloud"
	SourceDepot      = "depot"
	SourceBuildJet   = "buildjet"
	SourceBackmesh   = "backmesh"
	SourceCirrus     = "cirrus"
	SourceGCRunner   = "gcrunner"
)

// Sources lists all source names.
var Sources = []string{
	SourceGitHub, SourceRunsOn, SourceBlacksmith, SourceWarpBuild, SourceNamespace,
	SourceUbicloud, SourceDepot, SourceBuildJet, SourceBackmesh, SourceCirrus, SourceGCRunner,
}

// DefaultStandardCPU is the vCPU count for a standard GitHub-hosted label.
const DefaultStandardCPU = 2

// Options control the mapping.
type Options struct {
	// From is the set of sources to rewrite. Nil or empty means all.
	From map[string]bool
	// StandardCPU is the vCPU count for a standard GitHub-hosted label
	// (ubuntu-latest and the other ubuntu labels). 0 means 2.
	StandardCPU int
	// FullImage adds image=full (the GitHub-hosted software set). The
	// install must define the image alias "full".
	FullImage bool
}

func (o Options) allowed(source string) bool { return len(o.From) == 0 || o.From[source] }

func (o Options) standardCPU() int {
	if o.StandardCPU > 0 {
		return o.StandardCPU
	}
	return DefaultStandardCPU
}

// ParseFrom reads a comma list of source names. An empty list gives nil
// (all sources).
func ParseFrom(list string) (map[string]bool, error) {
	var m map[string]bool
	for _, s := range strings.Split(list, ",") {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" {
			continue
		}
		if !slices.Contains(Sources, s) {
			return nil, fmt.Errorf("migrate: unknown source %q (known: %s)", s, strings.Join(Sources, ", "))
		}
		if m == nil {
			m = map[string]bool{}
		}
		m[s] = true
	}
	return m, nil
}

// Status is the result kind of MapLabels.
type Status int

const (
	// Mapped: Label is the new JobVM label.
	Mapped Status = iota
	// NotMapped: Reason tells why. The value stays as it is.
	NotMapped
	// Unchanged: the value is a JobVM label already, or its source is
	// not in Options.From. Nothing to report.
	Unchanged
)

// Result is the mapping of one runs-on value.
type Result struct {
	Status  Status
	Label   string   // the new JobVM label (Mapped)
	Source  string   // the source name (Mapped)
	Notes   []string // facts the user must know about the change (Mapped)
	Reason  string   // why the value is not mapped (NotMapped)
	Primary int      // the index of the label that the new label replaces (Mapped)
}

// size is the machine that a vendor label names.
type size struct {
	arch   string // "" (x64) or "arm64"
	cpu    int
	ram    string // "" (JobVM default: 4 GB per vCPU) or a ram= value
	note   string
	noFull bool // do not add image=full
}

// label returns the JobVM label for the size.
func (s size) label(o Options) string {
	parts := []string{labels.Prefix}
	if s.arch != "" {
		parts = append(parts, "arch="+s.arch)
	}
	if o.FullImage && !s.noFull {
		parts = append(parts, "image=full")
	}
	parts = append(parts, "cpu="+strconv.Itoa(s.cpu))
	if s.ram != "" {
		parts = append(parts, "ram="+s.ram)
	}
	return strings.Join(parts, "/")
}

// rule matches the labels of one source. match returns ok=false when the
// label is not of this source. With ok=true and a reason, the label is of
// this source, but it has no JobVM equivalent.
type rule struct {
	source string
	match  func(l string, o Options) (s size, reason string, ok bool)
}

// The new label has no image= part. The job thus gets the default image
// of the install (Ubuntu 24.04). JobVM builds Ubuntu 24.04 and 26.04
// images, but no 20.04 or 22.04 images.
//
// Ubuntu 26.04: of the label forms in this file, only the Ubicloud suffix
// -ubuntu-2604 names 26.04. The tool maps it to the default image (Ubuntu
// 24.04) with a note. It does not add image=ubuntu26, because the alias
// exists only when the install defines it in images. A 26.04 label of
// another source does not match the pattern of that source, so the tool
// does not map it. Exception: a GitHub larger runner name with a core
// count (for example ubuntu-26.04-8core) maps by the core count only,
// without an Ubuntu note.
const (
	note2204 = "Ubuntu 22.04: JobVM has no 22.04 image; the job gets the default image (Ubuntu 24.04)"
	note2004 = "Ubuntu 20.04: JobVM has no 20.04 image; the job gets the default image (Ubuntu 24.04)"
	note2604 = "Ubuntu 26.04: the job gets the default image (Ubuntu 24.04); for a 26.04 image, add image=ubuntu26 (an alias that the install defines)"
)

// osNote returns the note for an Ubuntu version in a label.
func osNote(v string) string {
	switch strings.ReplaceAll(v, ".", "") {
	case "2204":
		return note2204
	case "2004":
		return note2004
	case "2604":
		return note2604
	}
	return ""
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func arm(b bool) string {
	if b {
		return "arm64"
	}
	return ""
}

// GitHub-hosted runners. Source: the GitHub docs page "GitHub-hosted
// runners reference" (not read again for this change). The standard Linux
// x64 runner has 2 vCPU and 7 GB in a private repository, and 4 vCPU and
// 16 GB in a public repository. The mapping uses Options.StandardCPU
// (default 2).
var githubStandard = map[string]struct{ arch, os string }{
	"ubuntu-latest":    {"", ""},
	"ubuntu-24.04":     {"", ""},
	"ubuntu-22.04":     {"", "22.04"},
	"ubuntu-20.04":     {"", "20.04"},
	"ubuntu-24.04-arm": {"arm64", ""},
	"ubuntu-22.04-arm": {"arm64", "22.04"},
}

// Larger runners have names that the customer sets. A name with "N-cores"
// or "Ncore" gives the vCPU count.
var largerRunner = regexp.MustCompile(`(?:^|[-_.])(\d+)[-_]?cores?(?:$|[-_.])`)

func matchGitHub(l string, o Options) (size, string, bool) {
	if s, ok := githubStandard[l]; ok {
		note := fmt.Sprintf("standard GitHub-hosted runner: 2 vCPU, 7 GB (private repository) or 4 vCPU, 16 GB (public repository); cpu=%d from --standard-cpu", o.standardCPU())
		if s.arch != "" {
			note = fmt.Sprintf("standard GitHub-hosted arm64 runner: the size depends on the repository and the plan; cpu=%d from --standard-cpu", o.standardCPU())
		}
		if n := osNote(s.os); n != "" {
			note += "; " + n
		}
		return size{arch: s.arch, cpu: o.standardCPU(), note: note}, "", true
	}
	if strings.HasPrefix(l, "macos-") {
		return size{}, "macOS: Google Cloud has no macOS VMs", true
	}
	if strings.HasPrefix(l, "windows-") {
		return size{}, "Windows: JobVM Windows is a prototype without the GitHub-hosted software (docs/windows.md); change it by hand to jobvm/os=windows/cpu=N", true
	}
	m := largerRunner.FindStringSubmatch(l)
	if m == nil {
		return size{}, "", false
	}
	if strings.Contains(l, "gpu") {
		return size{}, "larger runner with a GPU: the name gives no GPU type", true
	}
	cpu := atoi(m[1])
	if cpu < 1 {
		return size{}, "larger runner: no vCPU count in the name", true
	}
	return size{arch: arm(strings.Contains(l, "arm")), cpu: cpu,
		note: "larger runner: the name gives the vCPU count; check the size in the runner settings"}, "", true
}

// Blacksmith. Labels from the repository research
// (docs/research/runnersbench-compare-2026-11.md, docs/outreach/):
// blacksmith-<N>vcpu-ubuntu-<2404|2204>[-arm]. The repository has no RAM
// table for Blacksmith, so JobVM gives its default of 4 GB per vCPU.
var blacksmith = regexp.MustCompile(`^blacksmith-(\d+)vcpu-ubuntu-(2404|2204)(-arm)?$`)

func matchBlacksmith(l string, _ Options) (size, string, bool) {
	if m := blacksmith.FindStringSubmatch(l); m != nil {
		return size{arch: arm(m[3] != ""), cpu: atoi(m[1]), note: osNote(m[2])}, "", true
	}
	if strings.HasPrefix(l, "blacksmith-") {
		return size{}, "Blacksmith label form not known (only blacksmith-<N>vcpu-ubuntu-<2404|2204>[-arm])", true
	}
	return size{}, "", false
}

// WarpBuild. Labels from docs/research/runnersbench-compare-2026-11.md and
// docs/outreach/design-partners.md: warp-ubuntu-<latest|2404|2204>-<x64|arm64>-<N>x.
// N is the vCPU count.
var warpbuild = regexp.MustCompile(`^warp-ubuntu-(latest|2404|2204)-(x64|arm64)-(\d+)x$`)

func matchWarpBuild(l string, _ Options) (size, string, bool) {
	if m := warpbuild.FindStringSubmatch(l); m != nil {
		return size{arch: arm(m[2] == "arm64"), cpu: atoi(m[3]), note: osNote(m[1])}, "", true
	}
	if strings.HasPrefix(l, "warp-") {
		return size{}, "WarpBuild label form not known (only warp-ubuntu-<latest|2404|2204>-<x64|arm64>-<N>x)", true
	}
	return size{}, "", false
}

// Namespace. Labels from docs/research/runnersbench-compare-2026-11.md:
// nscloud-ubuntu-<22.04|24.04>-<amd64|arm64>-<CPU>x<GB>. A profile label
// (namespace-profile-NAME) names a size that is set in the Namespace
// dashboard, not in the label.
var namespace = regexp.MustCompile(`^nscloud-ubuntu-(22\.04|24\.04)-(amd64|arm64)-(\d+)x(\d+)$`)

func matchNamespace(l string, _ Options) (size, string, bool) {
	if m := namespace.FindStringSubmatch(l); m != nil {
		return size{arch: arm(m[2] == "arm64"), cpu: atoi(m[3]), ram: m[4], note: osNote(m[1])}, "", true
	}
	if strings.HasPrefix(l, "namespace-profile-") {
		return size{}, "Namespace profile: the size is in the Namespace dashboard, not in the label", true
	}
	if strings.HasPrefix(l, "nscloud-") {
		return size{}, "Namespace label form not known (only nscloud-ubuntu-<22.04|24.04>-<amd64|arm64>-<CPU>x<GB>)", true
	}
	return size{}, "", false
}

// Ubicloud. Source: https://www.ubicloud.com/docs/github-actions-integration/runner-types
// (read 2026-11-26). Labels: ubicloud-standard-<N>[-arm], with the suffix
// -ubuntu-<2204|2404|2604> (2404 is the default). "ubicloud" is a 2 vCPU
// x64 runner, "ubicloud-arm" a 2 vCPU arm64 runner. The x64 runners have
// 4 GB per vCPU (the JobVM default). The arm64 runners have 3 GB per vCPU,
// so a JobVM arm64 job gets more memory.
var ubicloud = regexp.MustCompile(`^ubicloud(?:-standard-(\d+))?(-arm)?(?:-ubuntu-(2604|2404|2204))?(-arm)?$`)

func matchUbicloud(l string, _ Options) (size, string, bool) {
	if m := ubicloud.FindStringSubmatch(l); m != nil {
		cpu := 2
		if m[1] != "" {
			cpu = atoi(m[1])
		} else if l != "ubicloud" && l != "ubicloud-arm" {
			return size{}, "Ubicloud label form not known", true
		}
		return size{arch: arm(m[2] != "" || m[4] != ""), cpu: cpu, note: osNote(m[3])}, "", true
	}
	if strings.HasPrefix(l, "ubicloud-") {
		return size{}, "Ubicloud label form not known (only ubicloud[-arm] and ubicloud-standard-<N>[-arm][-ubuntu-<2204|2404|2604>])", true
	}
	return size{}, "", false
}

// Depot. Labels from docs/research/runnersbench-compare-2026-11.md and
// docs/outreach/design-partners.md: depot-ubuntu-<latest|24.04|22.04>[-arm][-N].
// Without -N the runner has 2 vCPU.
var depot = regexp.MustCompile(`^depot-ubuntu-(latest|24\.04|22\.04)(-arm)?(?:-(\d+))?$`)

func matchDepot(l string, _ Options) (size, string, bool) {
	if m := depot.FindStringSubmatch(l); m != nil {
		cpu := 2
		if m[3] != "" {
			cpu = atoi(m[3])
		}
		return size{arch: arm(m[2] != ""), cpu: cpu, note: osNote(m[1])}, "", true
	}
	if strings.HasPrefix(l, "depot-") {
		return size{}, "Depot label form not known (only depot-ubuntu-<latest|24.04|22.04>[-arm][-N])", true
	}
	return size{}, "", false
}

// BuildJet. The table of docs/migrate/buildjet.md:
// buildjet-<N>vcpu-ubuntu-<2004|2204>[-arm]. The x64 32 vCPU runner had
// 64 GB, not 128 GB, so it maps to ram=64.
var buildjet = regexp.MustCompile(`^buildjet-(\d+)vcpu-ubuntu-(2004|2204|2404)(-arm)?$`)

func matchBuildJet(l string, _ Options) (size, string, bool) {
	if m := buildjet.FindStringSubmatch(l); m != nil {
		s := size{arch: arm(m[3] != ""), cpu: atoi(m[1]), note: osNote(m[2])}
		if s.arch == "" && s.cpu == 32 {
			s.ram = "64"
		}
		if s.arch != "" {
			s.note = strings.TrimPrefix(s.note+"; BuildJet arm64 had less memory; JobVM gives 4 GB per vCPU", "; ")
		}
		return s, "", true
	}
	if strings.HasPrefix(l, "buildjet-") {
		return size{}, docsurl.Links("BuildJet label form not known (docs/migrate/buildjet.md)"), true
	}
	return size{}, "", false
}

// Backmesh. docs/research/competitors/backmesh-2026-11.md gives the class
// backmesh-ubuntu-2404-<N>vcpu. It names the -kvm-, -highmem-, arm64 and
// -public- classes, but not their exact form, so they are not mapped.
var backmesh = regexp.MustCompile(`^backmesh-ubuntu-2404-(\d+)vcpu$`)

func matchBackmesh(l string, _ Options) (size, string, bool) {
	if m := backmesh.FindStringSubmatch(l); m != nil {
		return size{cpu: atoi(m[1])}, "", true
	}
	if strings.HasPrefix(l, "backmesh-") {
		return size{}, "Backmesh label class not known (kvm, highmem, arm64 and public classes are not mapped)", true
	}
	return size{}, "", false
}

// Cirrus Runners. The table of docs/migrate/cirrus.md. The match of the
// sizes to the arches is not sure (see that page).
var cirrus = map[string]size{
	"ghcr.io/cirruslabs/ubuntu-runner-amd64:24.04-xs": {cpu: 2, ram: "6+"},
	"ghcr.io/cirruslabs/ubuntu-runner-amd64:24.04-sm": {cpu: 4, ram: "12+"},
	"ghcr.io/cirruslabs/ubuntu-runner-amd64:24.04-md": {cpu: 8, ram: "24+"},
	"ghcr.io/cirruslabs/ubuntu-runner-amd64:24.04-lg": {cpu: 16, ram: "48+"},
	"ghcr.io/cirruslabs/ubuntu-runner-amd64:24.04":    {cpu: 16, ram: "48+"},
	"ghcr.io/cirruslabs/ubuntu-runner-amd64:24.04-xl": {cpu: 32, ram: "96+"},
	"ghcr.io/cirruslabs/ubuntu-runner-arm64:24.04-sm": {arch: "arm64", cpu: 2, ram: "6+"},
	"ghcr.io/cirruslabs/ubuntu-runner-arm64:24.04-md": {arch: "arm64", cpu: 4, ram: "12+"},
	"ghcr.io/cirruslabs/ubuntu-runner-arm64:24.04-lg": {arch: "arm64", cpu: 8, ram: "24+"},
	"ghcr.io/cirruslabs/ubuntu-runner-arm64:24.04":    {arch: "arm64", cpu: 8, ram: "24+"},
}

func matchCirrus(l string, _ Options) (size, string, bool) {
	if s, ok := cirrus[l]; ok {
		s.note = docsurl.Links("Cirrus Runners: the size match to the arch is not sure (docs/migrate/cirrus.md)")
		return s, "", true
	}
	if strings.HasPrefix(l, "ghcr.io/cirruslabs/macos") {
		return size{}, "macOS: Google Cloud has no macOS VMs", true
	}
	if strings.HasPrefix(l, "ghcr.io/cirruslabs/") {
		return size{}, docsurl.Links("Cirrus Runners label not known (docs/migrate/cirrus.md)"), true
	}
	return size{}, "", false
}

// rules are the single-label sources, in match order. The GitHub rule is
// last: its larger runner pattern is the least specific.
var rules = []rule{
	{SourceBlacksmith, matchBlacksmith},
	{SourceWarpBuild, matchWarpBuild},
	{SourceNamespace, matchNamespace},
	{SourceUbicloud, matchUbicloud},
	{SourceDepot, matchDepot},
	{SourceBuildJet, matchBuildJet},
	{SourceBackmesh, matchBackmesh},
	{SourceCirrus, matchCirrus},
	{SourceGitHub, matchGitHub},
}

// generic are the labels that a self-hosted runner set has. The rewrite
// drops them when one vendor label is next to them.
var generic = map[string]bool{"self-hosted": true, "linux": true, "x64": true, "arm64": true}

const noteRunsOn = "RunsOn: the controller also accepts this label as it is (docs/runson-compat.md); this rewrite is optional"

// MapLabels maps the labels of one runs-on value to one JobVM label.
func MapLabels(ls []string, o Options) Result {
	if len(ls) == 0 {
		return Result{Status: NotMapped, Reason: "empty runs-on value"}
	}
	for _, l := range ls {
		lower := strings.ToLower(strings.TrimSpace(l))
		if lower == labels.Prefix || strings.HasPrefix(lower, labels.Prefix+"/") {
			return Result{Status: Unchanged}
		}
	}
	for i, l := range ls {
		lower := strings.ToLower(strings.TrimSpace(l))
		switch {
		case strings.HasPrefix(lower, labels.RunsOnPrefix+"=") || strings.HasPrefix(lower, labels.RunsOnPrefix+"/"):
			return finish(mapRunsOn(ls, i, o), o)
		case strings.HasPrefix(lower, "gcrunner="):
			return finish(mapGCRunner(ls, i, o), o)
		}
	}

	var unknown []string
	var found []Result
	for i, l := range ls {
		l = strings.TrimSpace(l)
		lower := strings.ToLower(l)
		if strings.Contains(l, "${{") {
			return Result{Status: NotMapped, Reason: "expression: jobvm migrate does not evaluate it; change the values by hand"}
		}
		if generic[lower] {
			continue
		}
		matched := false
		for _, r := range rules {
			s, reason, ok := r.match(lower, o)
			if !ok {
				continue
			}
			matched = true
			if reason != "" {
				return Result{Status: NotMapped, Reason: reason}
			}
			res := Result{Status: Mapped, Label: s.label(o), Source: r.source, Primary: i}
			if s.note != "" {
				res.Notes = append(res.Notes, s.note)
			}
			found = append(found, res)
			break
		}
		if !matched {
			unknown = append(unknown, l)
		}
	}
	switch {
	case len(unknown) > 0:
		return Result{Status: NotMapped, Reason: "label not known: " + strings.Join(unknown, ", ")}
	case len(found) == 0:
		return Result{Status: NotMapped, Reason: "no known vendor label (a self-hosted runner of your own?)"}
	case len(found) > 1:
		return Result{Status: NotMapped, Reason: "more than one vendor label"}
	}
	return finish(found[0], o)
}

// finish applies the source filter and checks the new label with the
// parser of the controller.
func finish(r Result, o Options) Result {
	if r.Status != Mapped {
		return r
	}
	if !o.allowed(r.Source) {
		return Result{Status: Unchanged}
	}
	if strings.Contains(r.Label, "/image=full") {
		r.Notes = append(r.Notes, "image=full: the install must define the image alias full")
	}
	if _, err := labels.Parse([]string{r.Label}); err != nil {
		return Result{Status: NotMapped, Reason: fmt.Sprintf("the new label %s is not valid: %v", r.Label, err)}
	}
	return r
}

// keyParts returns the key=value parts of a head label and of the other
// labels of the value. A generic label is dropped. Another plain label
// gives an error reason.
func keyParts(ls []string, head int, src string) (parts []string, reason string) {
	h := strings.TrimSpace(ls[head])
	fields := strings.FieldsFunc(h, func(r rune) bool { return r == '/' || r == ',' })
	parts = append(parts, fields[1:]...) // fields[0] is the head with the token
	for i, l := range ls {
		l = strings.TrimSpace(l)
		if i == head || generic[strings.ToLower(l)] {
			continue
		}
		if !strings.Contains(l, "=") && l != "nested-virt" {
			return nil, "label " + l + " next to a " + src + " label is not known"
		}
		parts = append(parts, l)
	}
	for _, p := range parts {
		if strings.Contains(p, "${{") {
			return nil, "expression in a " + src + " key (" + p + "): jobvm migrate does not evaluate it"
		}
	}
	return parts, ""
}

// RunsOn. The keys and the syntax are in internal/labels/runson.go. The
// translation is the same as in the controller (labels.FromRunsOn).
func mapRunsOn(ls []string, head int, o Options) Result {
	parts, reason := keyParts(ls, head, "RunsOn")
	if reason != "" {
		return Result{Status: NotMapped, Reason: reason}
	}
	out, notes, err := labels.FromRunsOn(parts)
	if err != nil {
		return Result{Status: NotMapped, Reason: err.Error()}
	}
	hasImage := slices.ContainsFunc(out, func(p string) bool { return strings.HasPrefix(p, "image=") })
	if o.FullImage && !hasImage {
		out = append([]string{"image=full"}, out...)
	}
	res := Result{Status: Mapped, Label: strings.Join(append([]string{labels.Prefix}, out...), "/"),
		Source: SourceRunsOn, Primary: head, Notes: []string{noteRunsOn}}
	for _, n := range notes {
		res.Notes = append(res.Notes, n.Msg)
	}
	return res
}

// gcrunner. The key table of docs/migrate/gcrunner.md. The default machine
// n2d-standard-2 maps to cpu=2 (4 GB per vCPU, the same size).
func mapGCRunner(ls []string, head int, o Options) Result {
	parts, reason := keyParts(ls, head, "gcrunner")
	if reason != "" {
		return Result{Status: NotMapped, Reason: reason}
	}
	var out, notes []string
	hasType := false
	for _, p := range parts {
		k, v, _ := strings.Cut(p, "=")
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "machine":
			out = append(out, "type="+v)
			hasType = true
		case "spot":
			if v != "true" && v != "false" {
				return Result{Status: NotMapped, Reason: "gcrunner spot=" + v + " is not known"}
			}
			out = append(out, "spot="+v)
		case "disk":
			n := strings.TrimSuffix(strings.ToLower(v), "gb")
			if _, err := strconv.Atoi(n); err != nil {
				return Result{Status: NotMapped, Reason: "gcrunner disk=" + v + " is not a size in GB"}
			}
			out = append(out, "disk="+n)
		case "disk-type":
			out = append(out, "disk-type="+v)
		case "image":
			if !strings.Contains(strings.ToLower(v), "full") {
				return Result{Status: NotMapped, Reason: "gcrunner image=" + v + " has no JobVM equivalent"}
			}
			if !o.FullImage {
				out = append(out, "image=full")
			}
		default:
			return Result{Status: NotMapped, Reason: "gcrunner key " + k + " is not mapped"}
		}
	}
	if !hasType {
		out = append([]string{"cpu=2"}, out...)
		notes = append(notes, "gcrunner default machine n2d-standard-2: cpu=2")
	}
	if o.FullImage {
		out = append([]string{"image=full"}, out...)
	}
	return Result{Status: Mapped, Label: strings.Join(append([]string{labels.Prefix}, out...), "/"),
		Source: SourceGCRunner, Primary: head, Notes: notes}
}
