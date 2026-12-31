// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package image resolves the value of the image= label key to a boot image.
//
// An install names its images in the catalog ("images", Terraform variable
// images). A job selects one by its alias:
//
//	runs-on: jobvm/image=full
//
// Rules:
//   - An empty value or "default" selects the install default image of the arch.
//   - A value without "/" is an alias. An unknown alias is an error.
//   - The RunsOn image ids (for example ubuntu24-full-x64) are aliases too,
//     when the install does not define them itself. See RunsOn.
//   - A value with "/" is a raw image path. The install must allow it
//     (Policy.AllowPaths, Terraform variable allowed_image_paths). The
//     default allows no raw path, except the paths of the aliases and of the
//     default images. A raw path could boot any public image with the runner
//     service account.
package image

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Def is one alias. The JSON form is a path string, or an object:
//
//	"projects/P/global/images/family/F"
//	{"x64": "projects/...", "arm64": "projects/...", "min_disk_gb": 100}
//
// A path string applies to each arch. The provider then checks the arch of
// the image (if it can read it).
type Def struct {
	Path      string `json:"path,omitempty"` // for each arch; X64 and Arm64 override it
	X64       string `json:"x64,omitempty"`
	Arm64     string `json:"arm64,omitempty"`
	MinDiskGB int    `json:"min_disk_gb,omitempty"` // the smallest boot disk for this image; 0: the image size
}

// UnmarshalJSON reads a path string or an object.
func (d *Def) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*d = Def{Path: s}
		return nil
	}
	type plain Def
	var p plain
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("image: want a path string or {x64, arm64, min_disk_gb}: %w", err)
	}
	*d = Def(p)
	return nil
}

// For returns the image path of the alias for the arch, or "".
func (d Def) For(arch string) string {
	switch {
	case arch == "arm64" && d.Arm64 != "":
		return d.Arm64
	case arch != "arm64" && d.X64 != "":
		return d.X64
	}
	return d.Path
}

// Archs returns the archs with an explicit path (x64, arm64), or nil for a path string.
func (d Def) Archs() []string {
	var out []string
	if d.X64 != "" {
		out = append(out, "x64")
	}
	if d.Arm64 != "" {
		out = append(out, "arm64")
	}
	return out
}

// Paths returns all image paths of the alias.
func (d Def) Paths() []string {
	var out []string
	for _, p := range []string{d.Path, d.X64, d.Arm64} {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

var aliasRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,39}$`)

// Check checks the alias name and its paths.
func (d Def) Check(name string) error {
	if !aliasRe.MatchString(name) {
		return fmt.Errorf("image alias %q: use a-z, 0-9, '.' and '-', 40 characters at most", name)
	}
	if name == Default {
		return fmt.Errorf("image alias %q is reserved (the install default image)", name)
	}
	if len(d.Paths()) == 0 {
		return fmt.Errorf("image alias %s: no image path", name)
	}
	// The path syntax belongs to the provider (a GCE path, an Incus alias).
	// The provider checks it at launch time; jobvm doctor checks it too.
	if d.MinDiskGB < 0 || d.MinDiskGB > 65536 {
		return fmt.Errorf("image alias %s: min_disk_gb must be from 0 to 65536", name)
	}
	return nil
}

// Default is the reserved name of the install default image.
const Default = "default"

// RunsOnID is the JobVM meaning of one RunsOn image id.
type RunsOnID struct {
	// Aliases are the install aliases that can serve the id, in order.
	// The first alias that the install defines wins. An empty list means
	// the install default image of the arch.
	Aliases []string
	Arch    string
	// Family is the JobVM image family for this id (images/README.md).
	// Error messages name it.
	Family string
	// OS is "" for Linux, or "windows". A Windows id with no alias of the
	// install selects the install default Windows image.
	OS string
}

// RunsOn maps the RunsOn image ids to JobVM aliases and an arch. The install
// can define these names itself; its definition then wins.
//
// Ubuntu 24.04 stays the default ("ubuntu-latest"): the alias full and the
// install default image. Ubuntu 26.04 has its own aliases.
//
// For an arm64 id, the alias must have an explicit arm64 image
// ({x64 = ..., arm64 = ...}). A path string is one image for each arch, and
// on GCE an image family has one arch. The JobVM docs use a path string for
// the x64 full image, so an arm64 job must not get it.
var RunsOn = map[string]RunsOnID{
	"ubuntu24-full-x64":      {[]string{"ubuntu24-full", "full"}, "x64", "jobvm-runner-ubuntu-2404-full", ""},
	"ubuntu24-full-arm64":    {[]string{"ubuntu24-full", "full"}, "arm64", "jobvm-runner-ubuntu-2404-full-arm64", ""},
	"ubuntu24-minimal-x64":   {nil, "x64", "jobvm-runner-ubuntu-2404", ""},
	"ubuntu24-minimal-arm64": {nil, "arm64", "jobvm-runner-ubuntu-2404-arm64", ""},
	"ubuntu26-full-x64":      {[]string{"ubuntu26-full"}, "x64", "jobvm-runner-ubuntu-2604-full", ""},
	"ubuntu26-full-arm64":    {[]string{"ubuntu26-full"}, "arm64", "jobvm-runner-ubuntu-2604-full-arm64", ""},
	"ubuntu26-minimal-x64":   {[]string{"ubuntu26"}, "x64", "jobvm-runner-ubuntu-2604", ""},
	"ubuntu26-minimal-arm64": {[]string{"ubuntu26"}, "arm64", "jobvm-runner-ubuntu-2604-arm64", ""},
	// The slim image (images/README.md, "Slim image"). RunsOn has no slim
	// image; these ids are JobVM ids in the same form, so that a job can name
	// the arch in the image= value. They do not change the RunsOn ids above.
	"ubuntu24-slim-x64":   {[]string{"ubuntu24-slim", "slim"}, "x64", "jobvm-runner-ubuntu-2404-slim", ""},
	"ubuntu24-slim-arm64": {[]string{"ubuntu24-slim", "slim"}, "arm64", "jobvm-runner-ubuntu-2404-slim-arm64", ""},
	"ubuntu26-slim-x64":   {[]string{"ubuntu26-slim"}, "x64", "jobvm-runner-ubuntu-2604-slim", ""},
	"ubuntu26-slim-arm64": {[]string{"ubuntu26-slim"}, "arm64", "jobvm-runner-ubuntu-2604-slim-arm64", ""},
	// Windows Server 2025 (https://runs-on.com/runners/windows/, read
	// 2026-11-22). "base" is the stock image with the runner. "full" has
	// Visual Studio in RunsOn; JobVM has no such image yet, so it needs an
	// install alias windows25-full. The deprecated windows22-* ids are unknown.
	"windows25-full-x64": {[]string{"windows25-full"}, "x64", "jobvm-runner-windows-2025-full", "windows"},
	"windows25-base-x64": {nil, "x64", "windows-2025-core", "windows"},
}

// RunsOnArch returns the arch of a RunsOn image id, or "".
func RunsOnArch(name string) string { return RunsOn[strings.ToLower(name)].Arch }

// RunsOnOS returns the OS of a RunsOn image id: "" for Linux or an unknown id.
func RunsOnOS(name string) string { return RunsOn[strings.ToLower(name)].OS }

// runsOnAlias returns the first alias of the RunsOn id that the policy has.
func (p Policy) runsOnAlias(ro RunsOnID) (string, bool) {
	for _, a := range ro.Aliases {
		if _, ok := p.Aliases[a]; ok {
			return a, true
		}
	}
	return "", false
}

// Policy is the image configuration of an install.
type Policy struct {
	Aliases  map[string]Def
	Defaults map[string]string // arch ("x64", "arm64") to the default image path
	// AllowPaths are the raw image paths that a job may name. An entry
	// that ends in "*" allows each path with that prefix; "*" allows all.
	AllowPaths []string
}

// Choice is the result of Resolve.
type Choice struct {
	Path      string
	Alias     string // the alias name; "" for a default image or a raw path
	MinDiskGB int
}

// ErrUnknown tells that the image= value is not an alias, and not an allowed path.
var ErrUnknown = errors.New("image")

// Resolve returns the image for the image= value and the arch of the job.
func (p Policy) Resolve(name, arch string) (Choice, error) {
	if arch == "" {
		arch = "x64"
	}
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, Default) {
		return p.dflt(arch, "")
	}
	if strings.Contains(name, "/") {
		if p.pathAllowed(name) {
			return Choice{Path: name}, nil
		}
		return Choice{}, fmt.Errorf("%w: the path %s is not allowed in this install; use an alias (%s), or add the path to allowed_image_paths (JOBVM_IMAGE_PATHS)",
			ErrUnknown, name, p.known())
	}
	lower := strings.ToLower(name)
	alias := lower
	if _, ok := p.Aliases[lower]; !ok {
		ro, isRO := RunsOn[lower]
		if !isRO {
			return Choice{}, fmt.Errorf("%w: there is no image %q; this install has: %s", ErrUnknown, name, p.known())
		}
		if ro.Arch != arch {
			return Choice{}, fmt.Errorf("%w: image %s is for arch %s, but the job asks for arch=%s", ErrUnknown, name, ro.Arch, arch)
		}
		if len(ro.Aliases) == 0 {
			return p.dflt(arch, name)
		}
		a, ok := p.runsOnAlias(ro)
		if !ok {
			return Choice{}, fmt.Errorf("%w: image %s is the RunsOn name of the alias %q, and this install has no alias %s; it has: %s",
				ErrUnknown, name, ro.Aliases[len(ro.Aliases)-1], quoteJoin(ro.Aliases), p.known())
		}
		alias = a
		if d := p.Aliases[alias]; arch == "arm64" && d.Arm64 == "" {
			return Choice{}, fmt.Errorf("%w: image %s needs an arm64 image, and the alias %s has none (a path string is the x64 image); add arm64 = \"projects/P/global/images/family/%s\" to the alias %s",
				ErrUnknown, name, alias, ro.Family, alias)
		}
	}
	d := p.Aliases[alias]
	path := d.For(arch)
	if path == "" {
		return Choice{}, fmt.Errorf("%w: image alias %s has no %s image (it has: %s); use arch=%s, or add %s = \"...\" to the alias",
			ErrUnknown, alias, arch, strings.Join(d.Archs(), ", "), strings.Join(d.Archs(), " or arch="), arch)
	}
	return Choice{Path: path, Alias: alias, MinDiskGB: d.MinDiskGB}, nil
}

// Known tells if the image= value is a default, an alias or a RunsOn id of
// the policy. A raw path (with "/") is not checked here.
func (p Policy) Known(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || name == Default || strings.Contains(name, "/") {
		return true
	}
	if _, ok := p.Aliases[name]; ok {
		return true
	}
	ro, ok := RunsOn[name]
	if !ok {
		return false
	}
	_, ok = p.runsOnAlias(ro)
	return len(ro.Aliases) == 0 || ok
}

func quoteJoin(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = strconv.Quote(n)
	}
	return strings.Join(q, " or ")
}

func (p Policy) dflt(arch, name string) (Choice, error) {
	path := p.Defaults[arch]
	if path == "" {
		if name == "" {
			name = Default
		}
		return Choice{}, fmt.Errorf("%w: no default image for arch %s (image %s)", ErrUnknown, arch, name)
	}
	return Choice{Path: path}, nil
}

// known returns the alias names for an error message.
func (p Policy) known() string {
	names := []string{Default}
	for n := range p.Aliases {
		names = append(names, n)
	}
	sort.Strings(names[1:])
	return strings.Join(names, ", ")
}

// pathAllowed tells if a job may name the raw image path.
func (p Policy) pathAllowed(path string) bool {
	if !cleanPath(path) {
		return false
	}
	n := Normalize(path)
	for _, d := range p.Defaults {
		if d != "" && Normalize(d) == n {
			return true
		}
	}
	for _, d := range p.Aliases {
		for _, a := range d.Paths() {
			if Normalize(a) == n {
				return true
			}
		}
	}
	for _, a := range p.AllowPaths {
		a = Normalize(strings.TrimSpace(a))
		switch {
		case a == "":
		case strings.HasSuffix(a, "*"):
			if strings.HasPrefix(n, strings.TrimSuffix(a, "*")) {
				return true
			}
		case a == n:
			return true
		}
	}
	return false
}

// apiPrefixRE matches the API URL prefixes that Normalize removes.
var apiPrefixRE = regexp.MustCompile(`^https://(www|compute)\.googleapis\.com/compute/(v1|beta|alpha)/$`)

// cleanPath tells if a raw image path can go through the allow list. The
// list compares the path after Normalize, and the launcher sends the raw
// path. So the raw path must have no part that the cloud API could read
// in another way: no "." or ".." segment, no query, fragment, escape or
// space, and before "projects/" nothing or a Compute API URL.
// (Security review 2026-11-22, F-05.)
func cleanPath(path string) bool {
	path = strings.TrimSpace(path)
	if strings.ContainsAny(path, "?#%\\ \t\r\n") {
		return false
	}
	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	if i := strings.Index(path, "projects/"); i > 0 && !apiPrefixRE.MatchString(path[:i]) {
		return false
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// Normalize removes the API URL prefix of an image path.
func Normalize(p string) string {
	p = strings.TrimSpace(p)
	if i := strings.Index(p, "projects/"); i >= 0 {
		return p[i:]
	}
	return p
}
