// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

// Repository config support (internal/repoconfig reads the file).
//
// A repository config names runners, images and pools. The catalog uses
// them only for names that the install does not define: a preset, a
// fleet or an image alias of the install always wins. A repository runner
// is a list of label parts. It gets the same checks as job labels, and
// then the install limits of RepoLimits. A repository config can thus only
// select and narrow inside the limits of the install.

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/image"
	"github.com/jobvm/cli/internal/labels"
)

// Repo is a repository config in catalog terms.
type Repo struct {
	Source  string               // for messages, for example "acme/app:.github/runs-on.yml@HEAD"
	Runners map[string][]string  // runner name -> "key=value" parts in JobVM terms
	Images  map[string]RepoImage // image name -> image
	Pools   map[string]string    // pool name -> runner name
	// Bad are runners that cannot be translated, with the reason. A job
	// that uses one fails with the reason.
	Bad map[string]error
	// Notify gets a message about a setting that JobVM ignores; id is
	// stable, so that the receiver can log it once. Nil: no messages.
	Notify func(id, msg string)
}

// RepoImage is one image of a repository config.
type RepoImage struct {
	Value string // the image= value (a path or an install alias); "" means the install default image
	Arch  string // "x64", "arm64" or "" (any)
}

func (rc *Repo) note(id, msg string) {
	if rc != nil && rc.Notify != nil {
		rc.Notify(id, msg)
	}
}

func (rc *Repo) source() string {
	if rc == nil {
		return "repository config"
	}
	return "repo config " + rc.Source
}

// ErrLimit tells that a repository runner or image is over a limit of the install.
var ErrLimit = errors.New("over the install limit for repository configs (repo_config_limits)")

// NeedsRepo tells if the job labels name a runner, a fleet or an image
// that the install does not define. Only such a job needs the repository
// config; the other jobs make no GitHub call for it.
func (c *Catalog) NeedsRepo(jobLabels []string) bool {
	s, err := labels.Parse(jobLabels)
	if err != nil {
		return false
	}
	switch {
	case s.Runner != "" && c.Presets[s.Runner] == nil:
		return true
	case s.Fleet != "" && c.Fleets[s.Fleet] == nil:
		return true
	}
	// A serverless image= is the name of a serverless image of the
	// install, not a repository image.
	return !s.IsServerless() && c.repoImageName(s.Image)
}

// repoImageName tells if the image= value can name a repository image:
// not empty, not a path, not "default", not an install alias and not a
// RunsOn image id.
func (c *Catalog) repoImageName(v string) bool {
	if v == "" || strings.Contains(v, "/") || v == image.Default {
		return false
	}
	if _, ok := c.Images[v]; ok {
		return false
	}
	_, ro := image.RunsOn[v]
	return !ro
}

// runnerSpec returns the spec of a repository runner.
func (rc *Repo) runnerSpec(name string) (labels.Spec, error) {
	if rc == nil {
		return labels.Spec{}, fmt.Errorf("catalog: unknown runner preset %q", name)
	}
	if err := rc.Bad[name]; err != nil {
		return labels.Spec{}, fmt.Errorf("%s: %w", rc.source(), err)
	}
	parts, ok := rc.Runners[name]
	if !ok {
		return labels.Spec{}, fmt.Errorf("catalog: unknown runner %q: not an install preset, and not in %s", name, rc.source())
	}
	s := labels.Defaults()
	for _, p := range parts {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			return s, fmt.Errorf("%s: runner %s: %w", rc.source(), name, labels.NoValueError(p))
		}
		switch strings.ToLower(k) {
		case "runner", "fleet", "env":
			return s, fmt.Errorf("%s: runner %s: key %s is not allowed in a runner", rc.source(), name, k)
		}
		if err := s.Set(k, v); err != nil {
			return s, fmt.Errorf("%s: runner %s: %w", rc.source(), name, err)
		}
	}
	s.Runner = name
	return s, nil
}

// repoImage replaces a repository image name in the spec with its image.
// It returns the image name, or "" when the spec does not use one.
func (c *Catalog) repoImage(s *labels.Spec, rc *Repo) (string, error) {
	if rc == nil || s.IsServerless() || !c.repoImageName(s.Image) {
		return "", nil
	}
	name := s.Image
	img, ok := rc.Images[name]
	if !ok {
		return "", nil // an unknown alias: the launcher gives the error
	}
	switch {
	case img.Arch != "":
		s.Arch = img.Arch
	case image.RunsOnArch(img.Value) != "":
		s.Arch = image.RunsOnArch(img.Value)
	}
	s.Image = img.Value
	if c.repoImageName(img.Value) {
		return "", fmt.Errorf("%s: image %s: %q is not an image path or an install image alias", rc.source(), name, img.Value)
	}
	return name, nil
}

// Limits bound the runners and images of a repository config. A zero
// field means no limit. A fixed value over a limit is an error; the upper
// end of a range is cut to the limit.
type Limits struct {
	MaxCPU    int `json:"max_cpu,omitempty"`
	MaxRAMGB  int `json:"max_ram_gb,omitempty"`
	MaxDiskGB int `json:"max_disk_gb,omitempty"` // boot disk and sticky disk
	MaxHours  int `json:"max_hours,omitempty"`
	// Families are the allowed machine families; "c3*" allows each
	// family that starts with c3. Empty: all. A spec without family=
	// gets these families.
	Families []string `json:"families,omitempty"`
	// AllowGPU allows gpu= in a repository runner.
	AllowGPU bool `json:"allow_gpu,omitempty"`
}

// apply checks the spec against the limits and narrows its ranges.
func (l *Limits) apply(s *labels.Spec, source string) error {
	if l == nil {
		return nil
	}
	fail := func(format string, a ...any) error {
		return fmt.Errorf("%s: %s: %w", source, fmt.Sprintf(format, a...), ErrLimit)
	}
	def := labels.Defaults()
	if s.MachineType != "" && (l.MaxCPU > 0 || l.MaxRAMGB > 0 || len(l.Families) > 0) {
		return fail("type=%s cannot be checked against the cpu, ram and family limits; use cpu, ram and family", s.MachineType)
	}
	if s.GPU != "" && !l.AllowGPU {
		return fail("gpu=%s is not allowed", s.GPU)
	}
	maxCPU := l.MaxCPU
	if l.MaxRAMGB > 0 && s.RAMGB == 0 {
		// Without ram=, a machine has 4 GB per vCPU.
		c := l.MaxRAMGB / 4
		if c == 0 {
			return fail("ram limit %d GB is too small without ram=", l.MaxRAMGB)
		}
		if maxCPU == 0 || c < maxCPU {
			maxCPU = c
		}
	}
	if maxCPU > 0 && s.MachineType == "" {
		if s.CPU > maxCPU {
			return fail("cpu=%d is more than %d", s.CPU, maxCPU)
		}
		if s.CPUMax == -1 || s.CPUMax > maxCPU {
			s.CPUMax = maxCPU
			if s.CPUMax == s.CPU {
				s.CPUMax = 0
			}
		}
	}
	if l.MaxRAMGB > 0 && s.RAMGB > 0 {
		if s.RAMGB > l.MaxRAMGB {
			return fail("ram=%d is more than %d GB", s.RAMGB, l.MaxRAMGB)
		}
		if s.RAMMax == -1 || s.RAMMax > l.MaxRAMGB {
			s.RAMMax = l.MaxRAMGB
			if s.RAMMax == s.RAMGB {
				s.RAMMax = 0
			}
		}
	}
	if l.MaxDiskGB > 0 {
		switch {
		case s.DiskGB > l.MaxDiskGB && s.DiskGB == def.DiskGB:
			s.DiskGB = l.MaxDiskGB // the label default, not a choice of the repository
		case s.DiskGB > l.MaxDiskGB:
			return fail("disk=%d is more than %d GB", s.DiskGB, l.MaxDiskGB)
		}
		if s.Sticky != "" && s.StickyGB > l.MaxDiskGB {
			return fail("sticky disk %d GB is more than %d GB", s.StickyGB, l.MaxDiskGB)
		}
	}
	if l.MaxHours > 0 {
		switch {
		case s.MaxRunHours > l.MaxHours && s.MaxRunHours == def.MaxRunHours:
			s.MaxRunHours = l.MaxHours
		case s.MaxRunHours > l.MaxHours:
			return fail("max-hours=%d is more than %d", s.MaxRunHours, l.MaxHours)
		}
	}
	if len(l.Families) > 0 {
		if s.Family == "" {
			s.Family = strings.Join(l.Families, "+")
		}
		for _, f := range s.Families() {
			if !slices.ContainsFunc(l.Families, func(p string) bool { return familyAllowed(f, p) }) {
				return fail("family %s is not allowed (allowed: %s)", f, strings.Join(l.Families, ", "))
			}
		}
	}
	return nil
}

// familyAllowed tells if the family or pattern f is inside the pattern p.
func familyAllowed(f, p string) bool {
	f, p = strings.ToLower(f), strings.ToLower(p)
	if pre, ok := strings.CutSuffix(p, "*"); ok {
		return strings.HasPrefix(strings.TrimSuffix(f, "*"), pre)
	}
	return f == p
}
