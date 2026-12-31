// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package catalog holds the named runner presets, fleets and images.
//
// A preset is a stored label spec, for example "cpu=4/ram=16/family=n2d".
// A fleet is a preset plus limits: a maximum VM count, a warm pool, an
// optional runner scale set (pull intake), and the repositories that may
// use it. A job selects a preset or a fleet with a label:
//
//	runs-on: jobvm/runner=4cpu-linux-x64
//	runs-on: jobvm/fleet=linux-small/disk=200
//
// Keys after the reference override the preset, unless the preset or the
// fleet locks them. Every intake resolves to one labels.Spec here.
//
// The catalog is JSON. The controller reads it from the environment
// variable JOBVM_CATALOG (Terraform renders it), or from the file in
// JOBVM_CATALOG_FILE (local runs, a mounted secret).
package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/jobvm/cli/internal/image"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/provider"
)

// GCE labels that the launcher puts on runner VMs of a fleet or preset.
const (
	FleetLabel  = "jobvm-fleet"
	PresetLabel = "jobvm-preset"
)

// Catalog is the loaded configuration.
type Catalog struct {
	Presets map[string]*Preset `json:"presets"`
	Fleets  map[string]*Fleet  `json:"fleets"`
	// Images maps an alias to an image or image family path, or to
	// per-arch paths and a minimum disk size (image.Def). The label key
	// image=<alias> uses it. The launcher resolves the alias.
	Images map[string]image.Def `json:"images"`
	// ScaleSetURL is the default GitHub URL where fleets register their
	// scale set: https://github.com/ORG, https://github.com/ORG/REPO or
	// https://github.com/enterprises/ENTERPRISE.
	ScaleSetURL string `json:"scale_set_url,omitempty"`
	// RepoLimits bound the runners and images of a repository config
	// (repo.go, Terraform variable repo_config_limits). Nil: only the
	// checks of the job labels apply.
	RepoLimits *Limits `json:"repo_limits,omitempty"`
	// DefaultPool is the default hot pool of a small install
	// (defaultpool.go, Terraform pool_default). Nil: none.
	DefaultPool *DefaultPool `json:"default_pool,omitempty"`

	sizer       provider.Sizer  // nil: no machine check
	builtin     map[string]bool // built-in presets that the JSON did not replace
	defaultPool defaultPoolState
}

// Preset is a named label spec.
type Preset struct {
	Name   string   `json:"-"`
	Labels string   `json:"labels"`           // "cpu=4/ram=16"
	Locked []string `json:"locked,omitempty"` // keys a job cannot override; "*" locks all
	Pool   *Pool    `json:"pool,omitempty"`   // warm pool for jobs that use the preset without overrides
}

// Fleet is a preset plus limits.
type Fleet struct {
	Name         string   `json:"-"`
	Runner       string   `json:"runner,omitempty"` // preset name; empty means the label defaults
	Labels       string   `json:"labels,omitempty"` // extra parts on top of the preset
	Locked       []string `json:"locked,omitempty"`
	MaxVMs       int      `json:"max_vms,omitempty"` // 0 means no limit
	Pool         *Pool    `json:"pool,omitempty"`
	ScaleSet     bool     `json:"scale_set,omitempty"`     // register a runner scale set named like the fleet
	ScaleSetURL  string   `json:"scale_set_url,omitempty"` // overrides Catalog.ScaleSetURL
	RunnerGroup  string   `json:"runner_group,omitempty"`  // scale set runner group name; empty means Default
	AllowedRepos []string `json:"allowed_repos,omitempty"` // "owner/repo" or "owner/*"; empty means all
}

// EffectiveMode is the mode of the pool: Mode, or the default when Mode is
// empty. The default is "stop" for a spot pool and "suspend" for an
// on-demand pool (decision B9 in docs/decisions-2026-11-29.md): a spot VM
// took 139 s p50 to suspend and 37 s to stop, so a suspend pool of spot
// VMs refills slowly (docs/warm-pool.md).
func (p Pool) EffectiveMode() string {
	switch {
	case p.Mode != "":
		return p.Mode
	case p.Spot:
		return "stop"
	}
	return "suspend"
}

// Pool is the warm pool setting of a fleet or a preset.
type Pool struct {
	Size     int        `json:"size"`               // the size when no schedule entry applies
	Mode     string     `json:"mode,omitempty"`     // "suspend", "stop", or "hot" (keep running); "": EffectiveMode
	Spot     bool       `json:"spot,omitempty"`     // spot pool VMs; default on-demand
	Timezone string     `json:"timezone,omitempty"` // IANA name for the schedule; default UTC
	Schedule []Schedule `json:"schedule,omitempty"`
	// Policy sets how the pool finds its size: "static" (the default:
	// Size and Schedule) or "predictive" (internal/poolpredict: the
	// forecast of the job arrivals, with Size and Schedule as the upper
	// limit). See docs/warm-pool.md.
	Policy string `json:"policy,omitempty"`
	// MaxUSDMonth limits the idle cost of the pool (LimitSize): the size
	// is at most MaxUSDMonth / (HoursPerMonth x the idle cost of one VM
	// per hour). 0: no limit.
	MaxUSDMonth float64 `json:"max_usd_month,omitempty"`
	// Forge selects the forge that uses this pool: "" or ForgeGitHub (the
	// default), or ForgeGitLab (preview; needs gitlab.launch = true). Each
	// pool serves one forge only because GitHub and GitLab VMs use
	// different service accounts and metadata.
	Forge string `json:"forge,omitempty"`
}

// The forge names of Pool.Forge.
const (
	ForgeGitHub = "github"
	ForgeGitLab = "gitlab"
)

// EffectiveForge returns Forge, or ForgeGitHub when Forge is empty.
func (p Pool) EffectiveForge() string {
	if p.Forge == "" {
		return ForgeGitHub
	}
	return p.Forge
}

// Predictive tells if the pool uses the predictive policy.
func (p Pool) Predictive() bool { return p.Policy == "predictive" }

// Schedule sets the pool size from the time that the cron expression
// matches until the next entry matches.
type Schedule struct {
	Cron string `json:"cron"` // "minute hour day-of-month month day-of-week"
	Size int    `json:"size"`
}

// Resolved is the result of Resolve.
type Resolved struct {
	Spec   labels.Spec
	Preset string // the preset name, also for a fleet
	Fleet  *Fleet // nil when the job does not use a fleet
	// Pool is the warm pool that can serve this job, or "". Only jobs
	// without overrides can use a pool, because the pool VMs have the
	// exact preset spec.
	Pool string
	// RepoRunner and RepoImage are the names of the runner and the image
	// of a repository config that the job uses, or "" (repo.go).
	RepoRunner string
	RepoImage  string
}

// Builtin returns the default presets: Ncpu-linux-x64 and Ncpu-linux-arm64.
// The names are the RunsOn preset names
// (https://runs-on.com/runners/linux/, read 2026-11-21). The 1cpu presets
// take 1 or 2 vCPUs with little memory, as in RunsOn.
func Builtin() map[string]*Preset {
	out := map[string]*Preset{
		"1cpu-linux-x64":   {Labels: "cpu=1+2/ram=4/arch=x64"},
		"1cpu-linux-arm64": {Labels: "cpu=1+2/ram=2+8/arch=arm64"},
	}
	for _, n := range []int{2, 4, 8, 16, 32, 48, 64} {
		out[fmt.Sprintf("%dcpu-linux-x64", n)] = &Preset{Labels: fmt.Sprintf("cpu=%d/arch=x64", n)}
		out[fmt.Sprintf("%dcpu-linux-arm64", n)] = &Preset{Labels: fmt.Sprintf("cpu=%d/arch=arm64", n)}
	}
	return out
}

// IsBuiltin tells that a preset is a default one that the catalog of the
// install did not replace.
func (c *Catalog) IsBuiltin(preset string) bool { return c.builtin[preset] }

// Load reads the catalog from JSON text, or from a file when text is empty.
// Both empty gives the built-in presets only. The sizer of the provider
// checks that each preset and fleet has a machine; nil skips that check.
func Load(text, file string, sizer provider.Sizer) (*Catalog, error) {
	if text == "" && file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("catalog: %w", err)
		}
		text = string(b)
	}
	return ParseSized([]byte(text), sizer)
}

// Parse reads the catalog JSON and checks it, without a sizer. Empty
// input is a valid catalog.
func Parse(b []byte) (*Catalog, error) { return ParseSized(b, nil) }

// ParseSized is Parse with the machine check of a provider Sizer.
func ParseSized(b []byte, sizer provider.Sizer) (*Catalog, error) {
	c := &Catalog{sizer: sizer}
	if len(strings.TrimSpace(string(b))) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(c); err != nil {
			return nil, fmt.Errorf("catalog: %w", err)
		}
	}
	presets := Builtin()
	builtin := map[string]bool{}
	for name := range presets {
		builtin[name] = true
	}
	for name, p := range c.Presets {
		presets[name] = p
		delete(builtin, name)
	}
	c.Presets = presets
	c.builtin = builtin
	if c.Fleets == nil {
		c.Fleets = map[string]*Fleet{}
	}
	return c, c.check()
}

func (c *Catalog) check() error {
	var errs []error
	if err := c.DefaultPool.check(); err != nil {
		errs = append(errs, fmt.Errorf("catalog: %w", err))
	}
	for _, name := range sortedKeys(c.Images) {
		if err := c.Images[name].Check(name); err != nil {
			errs = append(errs, fmt.Errorf("catalog: %w", err))
		}
	}
	for _, name := range sortedKeys(c.Presets) {
		p := c.Presets[name]
		if p == nil {
			errs = append(errs, fmt.Errorf("catalog: preset %q is empty", name))
			continue
		}
		p.Name = name
		if !labels.ValidName(name) {
			errs = append(errs, fmt.Errorf("catalog: preset name %q: use a-z, 0-9 and '-', 40 characters at most", name))
		}
		if err := checkLocked(p.Locked); err != nil {
			errs = append(errs, fmt.Errorf("catalog: preset %s: %w", name, err))
		}
		// A built-in preset may not fit every provider (a small host, no
		// arm64): it fails at launch time, not at start.
		z := c.sizer
		if c.builtin[name] {
			c.sizer = nil
		}
		spec, err := c.specOf(p, nil)
		c.sizer = z
		if err != nil {
			errs = append(errs, fmt.Errorf("catalog: preset %s: %w", name, err))
		}
		if perr := p.Pool.check(); perr != nil {
			errs = append(errs, fmt.Errorf("catalog: preset %s: %w", name, perr))
		}
		if err == nil && p.Pool != nil && p.Pool.EffectiveForge() == ForgeGitLab && (spec.IsServerless() || spec.IsWindows()) {
			errs = append(errs, fmt.Errorf("catalog: preset %s: gitlab warm pool needs a Linux VM spec", name))
		}
	}
	for _, name := range sortedKeys(c.Fleets) {
		f := c.Fleets[name]
		if f == nil {
			errs = append(errs, fmt.Errorf("catalog: fleet %q is empty", name))
			continue
		}
		f.Name = name
		if !labels.ValidName(name) {
			errs = append(errs, fmt.Errorf("catalog: fleet name %q: use a-z, 0-9 and '-', 40 characters at most", name))
		}
		if f.Runner != "" && c.Presets[f.Runner] == nil {
			errs = append(errs, fmt.Errorf("catalog: fleet %s: unknown preset %q", name, f.Runner))
			continue
		}
		if f.MaxVMs < 0 {
			errs = append(errs, fmt.Errorf("catalog: fleet %s: max_vms must not be negative", name))
		}
		if err := checkLocked(f.Locked); err != nil {
			errs = append(errs, fmt.Errorf("catalog: fleet %s: %w", name, err))
		}
		fspec, err := c.fleetSpec(f)
		if err != nil {
			errs = append(errs, fmt.Errorf("catalog: fleet %s: %w", name, err))
		}
		if perr := f.Pool.check(); perr != nil {
			errs = append(errs, fmt.Errorf("catalog: fleet %s: %w", name, perr))
		}
		if f.Pool != nil && f.Pool.EffectiveForge() == ForgeGitLab {
			if err == nil && (fspec.IsServerless() || fspec.IsWindows()) {
				errs = append(errs, fmt.Errorf("catalog: fleet %s: gitlab warm pool needs a Linux VM spec", name))
			}
			if f.ScaleSet {
				errs = append(errs, fmt.Errorf("catalog: fleet %s: scale_set is GitHub only; remove pool forge %q", name, ForgeGitLab))
			}
		}
		if f.Pool != nil && f.MaxVMs > 0 && f.Pool.MaxSize() > f.MaxVMs {
			errs = append(errs, fmt.Errorf("catalog: fleet %s: pool size %d is above max_vms %d", name, f.Pool.MaxSize(), f.MaxVMs))
		}
		if f.ScaleSet && f.scaleSetURL(c) == "" {
			errs = append(errs, fmt.Errorf("catalog: fleet %s: scale_set needs scale_set_url (here or at the catalog top level)", name))
		}
		for _, r := range f.AllowedRepos {
			if o, n, ok := strings.Cut(r, "/"); !ok || o == "" || n == "" {
				errs = append(errs, fmt.Errorf("catalog: fleet %s: allowed_repos entry %q is not owner/repo or owner/*", name, r))
			}
		}
	}
	return errors.Join(errs...)
}

func (p *Pool) check() error {
	if p == nil {
		return nil
	}
	if p.Size < 0 {
		return errors.New("pool size must not be negative")
	}
	switch p.Mode {
	case "", "suspend", "stop", "hot":
	default:
		return fmt.Errorf("pool mode must be suspend, stop or hot, got %q", p.Mode)
	}
	switch p.Policy {
	case "", "static", "predictive":
	default:
		return fmt.Errorf("pool policy must be static or predictive, got %q", p.Policy)
	}
	switch p.Forge {
	case "", ForgeGitHub, ForgeGitLab:
	default:
		return fmt.Errorf("pool forge must be %s or %s, got %q", ForgeGitHub, ForgeGitLab, p.Forge)
	}
	if p.MaxUSDMonth < 0 || math.IsNaN(p.MaxUSDMonth) || math.IsInf(p.MaxUSDMonth, 0) {
		return errors.New("pool max_usd_month must be a finite non-negative number")
	}
	if _, err := LoadLocation(p.Timezone); err != nil {
		return fmt.Errorf("pool timezone: %w", err)
	}
	for _, s := range p.Schedule {
		if _, err := ParseCron(s.Cron); err != nil {
			return fmt.Errorf("pool schedule: %w", err)
		}
		if s.Size < 0 {
			return errors.New("pool schedule size must not be negative")
		}
	}
	return nil
}

// MaxSize is the largest size of the pool: Size or a schedule entry.
func (p *Pool) MaxSize() int {
	n := p.Size
	for _, s := range p.Schedule {
		n = max(n, s.Size)
	}
	return n
}

// RegistrationURL returns the GitHub URL where the fleet registers its scale set.
func (f *Fleet) RegistrationURL(c *Catalog) string { return f.scaleSetURL(c) }

func (f *Fleet) scaleSetURL(c *Catalog) string {
	if f.ScaleSetURL != "" {
		return f.ScaleSetURL
	}
	return c.ScaleSetURL
}

// Allows tells if the repository ("owner/repo") may use the fleet.
func (f *Fleet) Allows(repo string) bool {
	if len(f.AllowedRepos) == 0 {
		return true
	}
	repo = strings.ToLower(repo)
	for _, p := range f.AllowedRepos {
		if ok, _ := path.Match(strings.ToLower(p), repo); ok {
			return true
		}
	}
	return false
}

// ScaleSetFleets returns the fleets with scale_set: true, sorted by name.
func (c *Catalog) ScaleSetFleets() []*Fleet {
	var out []*Fleet
	for _, name := range sortedKeys(c.Fleets) {
		if c.Fleets[name].ScaleSet {
			out = append(out, c.Fleets[name])
		}
	}
	return out
}

// PoolDef is one warm pool with the spec of its VMs.
type PoolDef struct {
	Name   string // "fleet-<fleet>" or "runner-<preset>"
	Fleet  string // "" for a preset pool
	Preset string
	Spec   labels.Spec
	Pool   Pool
}

// Pools returns all warm pools, sorted by name.
func (c *Catalog) Pools() []PoolDef {
	var out []PoolDef
	for _, name := range sortedKeys(c.Presets) {
		p := c.Presets[name]
		if p.Pool == nil {
			continue
		}
		s, _ := c.specOf(p, nil)
		s.Runner = name
		out = append(out, PoolDef{Name: "runner-" + name, Preset: name, Spec: s, Pool: *p.Pool})
	}
	for _, name := range sortedKeys(c.Fleets) {
		f := c.Fleets[name]
		if f.Pool == nil {
			continue
		}
		s, _ := c.fleetSpec(f)
		out = append(out, PoolDef{Name: "fleet-" + name, Fleet: name, Preset: f.Runner, Spec: s, Pool: *f.Pool})
	}
	if d, ok := c.defaultPoolDef(); ok {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// FindPool returns the warm pool with the given name ("runner-...",
// "fleet-...", or DefaultPoolName), if it exists.
func (c *Catalog) FindPool(name string) (PoolDef, bool) {
	if c == nil || name == "" {
		return PoolDef{}, false
	}
	for _, d := range c.Pools() {
		if d.Name == name {
			return d, true
		}
	}
	return PoolDef{}, false
}

// ErrNotAllowed tells that the repository may not use the fleet.
var ErrNotAllowed = errors.New("catalog: repository may not use this fleet")

// Resolve turns the job labels into a spec. repo is "owner/repo"; it is
// checked against the allowed repositories of a fleet.
func (c *Catalog) Resolve(jobLabels []string, repo string) (Resolved, error) {
	return c.ResolveRepo(jobLabels, repo, nil)
}

// ResolveRepo is Resolve with the repository config of the job (nil: none).
// A catalog preset, fleet or image alias wins over a repository entry with
// the same name: the install is the authority.
func (c *Catalog) ResolveRepo(jobLabels []string, repo string, rc *Repo) (Resolved, error) {
	parsed, err := labels.Parse(jobLabels)
	if err != nil {
		return Resolved{}, err
	}
	if parsed.Runner != "" && parsed.Fleet != "" {
		return Resolved{}, errors.New("catalog: use runner= or fleet=, not both (a fleet names its preset)")
	}
	var (
		r      Resolved
		base   labels.Spec
		locked []string
		pool   *Pool
	)
	if parsed.Fleet != "" && c.Fleets[parsed.Fleet] == nil && rc != nil {
		// A pool of the repository config (RunsOn pool=NAME). Without an
		// install fleet of that name, the job gets the runner of the pool
		// on a new VM.
		if runner, ok := rc.Pools[parsed.Fleet]; ok {
			rc.note("pool-"+parsed.Fleet, fmt.Sprintf("pool %s: the install has no fleet with this name; the job runs on runner %s without a warm pool", parsed.Fleet, runner))
			parsed.Fleet, parsed.Runner = "", runner
		}
	}
	switch {
	case parsed.Fleet != "":
		f := c.Fleets[parsed.Fleet]
		if f == nil {
			return Resolved{}, fmt.Errorf("catalog: unknown fleet %q", parsed.Fleet)
		}
		if rc != nil {
			if _, ok := rc.Pools[f.Name]; ok {
				rc.note("pool-fleet-"+f.Name, "pool "+f.Name+": the install fleet with this name serves the job; the pool settings of the repository config are ignored")
			}
		}
		// An empty repo ("" or "/") is a scale set top-up launch: the
		// listener checked the repository when it acquired the job.
		if repo != "" && repo != "/" && !f.Allows(repo) {
			return Resolved{}, fmt.Errorf("%w: fleet %s, repository %s", ErrNotAllowed, f.Name, repo)
		}
		if base, err = c.fleetSpec(f); err != nil {
			return Resolved{}, err
		}
		if p := c.Presets[f.Runner]; p != nil {
			locked = append(locked, p.Locked...)
		}
		locked = append(locked, f.Locked...)
		r.Fleet, r.Preset, pool = f, f.Runner, f.Pool
		if pool != nil {
			r.Pool = "fleet-" + f.Name
		}
	case parsed.Runner != "" && c.Presets[parsed.Runner] != nil:
		p := c.Presets[parsed.Runner]
		if base, err = c.specOf(p, nil); err != nil {
			return Resolved{}, err
		}
		base.Runner = p.Name
		locked, r.Preset, pool = p.Locked, p.Name, p.Pool
		if pool != nil {
			r.Pool = "runner-" + p.Name
		}
	case parsed.Runner != "":
		if base, err = rc.runnerSpec(parsed.Runner); err != nil {
			return Resolved{}, err
		}
		r.RepoRunner = parsed.Runner
	default:
		base = parsed
	}
	if r.Preset != "" || r.Fleet != nil || r.RepoRunner != "" {
		overrides := 0
		for _, kv := range labels.Parts(jobLabels) {
			k := canonical(kv[0])
			if k == "runner" || k == "fleet" {
				continue
			}
			if k == "env" {
				// env= routes the job to a controller. It does not change the
				// VM, so it is not an override and a lock does not apply.
				if err := base.Set(kv[0], kv[1]); err != nil {
					return Resolved{}, err
				}
				continue
			}
			if slices.ContainsFunc(locked, func(x string) bool {
				return x == "*" || canonical(strings.ToLower(strings.TrimSpace(x))) == k
			}) {
				return Resolved{}, fmt.Errorf("catalog: key %q is locked by the catalog", kv[0])
			}
			if err := base.Set(kv[0], kv[1]); err != nil {
				return Resolved{}, err
			}
			overrides++
		}
		if overrides > 0 {
			r.Pool = "" // the spec differs from the pool VMs
		}
	}
	if r.RepoImage, err = c.repoImage(&base, rc); err != nil {
		return Resolved{}, err
	}
	if err := base.Validate(); err != nil {
		return Resolved{}, err
	}
	if base.StickySave == labels.StickySaveAlways && base.Sticky == "" {
		return Resolved{}, errors.New("labels: sticky-save=always needs sticky=NAME")
	}
	if r.RepoRunner != "" || r.RepoImage != "" {
		if err := c.RepoLimits.apply(&base, rc.source()); err != nil {
			return Resolved{}, err
		}
	}
	if r.Preset == "" && r.Fleet == nil && r.RepoRunner == "" && r.RepoImage == "" && c.defaultPoolFor(base) {
		// A plain label with the spec of the default hot pool.
		r.Pool = DefaultPoolName
	}
	r.Spec = base
	return r, nil
}

// fleetSpec is the spec of a fleet: label defaults, then the preset, then the fleet parts.
func (c *Catalog) fleetSpec(f *Fleet) (labels.Spec, error) {
	s := labels.Defaults()
	if p := c.Presets[f.Runner]; p != nil {
		var err error
		if s, err = c.specOf(p, nil); err != nil {
			return s, err
		}
		s.Runner = p.Name
	}
	s, err := c.specOf(&Preset{Labels: f.Labels}, &s)
	s.Fleet = f.Name
	return s, err
}

// specOf applies the preset parts to base (or to the label defaults).
func (c *Catalog) specOf(p *Preset, base *labels.Spec) (labels.Spec, error) {
	s := labels.Defaults()
	if base != nil {
		s = *base
	}
	for _, part := range strings.Split(p.Labels, "/") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return s, labels.NoValueError(part)
		}
		if ck := canonical(strings.ToLower(strings.TrimSpace(k))); ck == "runner" || ck == "fleet" {
			return s, fmt.Errorf("part %q: a preset cannot refer to another preset or fleet", part)
		}
		if err := s.Set(k, v); err != nil {
			return s, err
		}
	}
	if err := s.Validate(); err != nil {
		return s, err
	}
	// For runtime=serverless, image= names a serverless image of the
	// install, not a VM image alias; the launcher checks it.
	if !s.IsServerless() && !(image.Policy{Aliases: c.Images}).Known(s.Image) {
		return s, fmt.Errorf("unknown image alias %q (catalog images)", s.Image)
	}
	// A serverless preset has no machine; the serverless shapes of the
	// install decide at launch time (docs/cloudrun.md).
	if c.sizer != nil && !s.IsServerless() {
		if _, _, err := provider.Resolve(c.sizer, s); err != nil {
			return s, err
		}
	}
	return s, nil
}

// canonical maps key aliases to one name, so that a lock on "ram" also
// locks "mem".
func canonical(k string) string {
	switch k {
	case "mem", "memory":
		return "ram"
	case "machine", "machine-type":
		return "type"
	}
	return k
}

func checkLocked(keys []string) error {
	for _, k := range keys {
		if k == "*" {
			continue
		}
		if k == "runner" || k == "fleet" {
			return fmt.Errorf("locked key %q is not a spec key", k)
		}
		s := labels.Defaults()
		// An unknown key gives "unknown key"; other errors come from the empty value.
		if err := s.Set(k, ""); err != nil && strings.Contains(err.Error(), "unknown key") {
			return fmt.Errorf("locked key %q is not a label key", k)
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
