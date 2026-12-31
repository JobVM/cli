// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package workerpoolwire holds the parts of the worker pools that the
// controller and the jobvm CLI share (docs/worker-pools.md): the pool
// config (JOBVM_WORKER_POOLS), the heartbeat, the stored offers and
// heartbeats, and the read-only pool status.
//
// The control plane (the offers, the claims, the placement order and the
// pool authentication) stays in internal/workerpool, so that the doctor
// of the jobvm CLI can read the pool status without it
// (the design notes).
package workerpoolwire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Cloud is the name of the cloud launcher in the worker-pool= label rule.
// It is always the last choice, after all worker pools.
const Cloud = "cloud"

// Defaults of a pool.
const (
	DefaultClaimTimeout     = 30 * time.Second
	DefaultLease            = 10 * time.Minute
	DefaultHeartbeatTimeout = 60 * time.Second
	// MaxOverflowAfter limits overflow_after.
	MaxOverflowAfter = 30 * time.Minute
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// repoRe is an entry of PoolConfig.AllowedRepos: "owner/repo" or "owner/*".
var repoRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}/([a-z0-9_.-]{1,100}|\*)$`)

// PoolConfig is one worker pool of the install (Terraform worker_pools,
// environment JOBVM_WORKER_POOLS as a JSON list).
type PoolConfig struct {
	Name string `json:"name"`
	// Order sorts the pools: the lowest first. The cloud launcher comes
	// after all worker pools.
	Order int `json:"order"`
	// TokenSHA256File is a file with the SHA-256 hashes (hex) of the
	// accepted pool tokens, one in each line. The controller reads it
	// again after TokenCacheTTL, so a new secret version revokes a token
	// without a deploy. TokenSHA256 holds the hashes inline instead (a
	// home lab, tests). The controller never sees a plain token at rest.
	TokenSHA256File string `json:"token_sha256_file,omitempty"`
	TokenSHA256     string `json:"token_sha256,omitempty"`
	// Limits of one job. 0 means no limit.
	MaxCPU   int `json:"max_cpu,omitempty"`
	MaxRAMGB int `json:"max_ram_gb,omitempty"`
	// Arch lists the accepted arch values. Empty means ["x64"].
	Arch []string `json:"arch,omitempty"`
	// Images lists the accepted image= values. Empty means: only jobs
	// without image=.
	Images []string `json:"images,omitempty"`
	// GPU allows jobs with gpu=.
	GPU bool `json:"gpu,omitempty"`
	// OverflowAfter (seconds) lets a job wait for this pool when the pool
	// is healthy but busy. After this time, the job goes to the next pool.
	OverflowAfter int `json:"overflow_after,omitempty"`
	// LabeledOnly: the pool takes only jobs whose worker-pool= rule names it.
	// It is not a security control: each workflow can name the pool.
	LabeledOnly bool `json:"labeled_only,omitempty"`
	// AllowedRepos lists the repositories whose jobs the pool may take:
	// "owner/repo" or "owner/*". Empty means all repositories. The
	// controller checks the repository of the webhook, which the job
	// cannot change. Security review 2026-11-22b, G-01: a job on a worker
	// with the process provider can read the pool token.
	AllowedRepos []string `json:"allowed_repos,omitempty"`
	// ClaimTimeout (seconds): the time that a worker has to claim an
	// offer. Default 30.
	ClaimTimeout int `json:"claim_timeout,omitempty"`
	// Lease (seconds): the time from the claim to the "started" status.
	// Default 600.
	Lease int `json:"lease,omitempty"`
	// HeartbeatTimeout (seconds): a pool without a heartbeat in this time
	// is not healthy. Default 60.
	HeartbeatTimeout int `json:"heartbeat_timeout,omitempty"`
}

func secs(n int, def time.Duration) time.Duration {
	if n <= 0 {
		return def
	}
	const maxSecs = int(math.MaxInt64 / time.Second)
	if n > maxSecs {
		return math.MaxInt64
	}
	return time.Duration(n) * time.Second
}

// ClaimWait returns the claim timeout.
func (p PoolConfig) ClaimWait() time.Duration { return secs(p.ClaimTimeout, DefaultClaimTimeout) }

// LeaseTime returns the lease.
func (p PoolConfig) LeaseTime() time.Duration { return secs(p.Lease, DefaultLease) }

// HeartbeatMax returns the heartbeat timeout.
func (p PoolConfig) HeartbeatMax() time.Duration {
	return secs(p.HeartbeatTimeout, DefaultHeartbeatTimeout)
}

// Overflow returns overflow_after.
func (p PoolConfig) Overflow() time.Duration { return secs(p.OverflowAfter, 0) }

// Arches returns the accepted arch values. Empty Arch is ["x64"].
func (p PoolConfig) Arches() []string {
	if len(p.Arch) == 0 {
		return []string{"x64"}
	}
	return p.Arch
}

// AllowsRepo tells if the pool may take a job of the repository
// ("owner/repo"). A pool without AllowedRepos takes all repositories.
func (p PoolConfig) AllowsRepo(repo string) bool {
	if len(p.AllowedRepos) == 0 {
		return true
	}
	repo = strings.ToLower(repo)
	owner, _, ok := strings.Cut(repo, "/")
	if !ok || owner == "" {
		return false
	}
	for _, r := range p.AllowedRepos {
		if r == repo || r == owner+"/*" {
			return true
		}
	}
	return false
}

// Config is the list of the worker pools, sorted by Order.
type Config struct {
	Pools []PoolConfig
}

// Parse reads the JSON list of JOBVM_WORKER_POOLS. Empty text gives no pools.
func Parse(text string) (Config, error) {
	var c Config
	if strings.TrimSpace(text) == "" {
		return c, nil
	}
	if err := json.Unmarshal([]byte(text), &c.Pools); err != nil {
		return c, fmt.Errorf("worker pools: bad JSON: %w", err)
	}
	return c, c.Validate()
}

// Validate checks the pools and sorts them by Order (then by name).
func (c *Config) Validate() error {
	seen := map[string]bool{}
	var errs []error
	for i := range c.Pools {
		p := &c.Pools[i]
		p.Name = strings.ToLower(strings.TrimSpace(p.Name))
		switch {
		case !nameRe.MatchString(p.Name):
			errs = append(errs, fmt.Errorf("worker pool %q: the name must match %s", p.Name, nameRe))
		case p.Name == Cloud:
			errs = append(errs, fmt.Errorf("worker pool %q: the name is reserved for the cloud launcher", p.Name))
		case seen[p.Name]:
			errs = append(errs, fmt.Errorf("worker pool %q: two pools have this name", p.Name))
		}
		seen[p.Name] = true
		if p.TokenSHA256File == "" && p.TokenSHA256 == "" {
			errs = append(errs, fmt.Errorf("worker pool %q: no token hash (token_sha256_file or token_sha256)", p.Name))
		}
		if p.TokenSHA256 != "" {
			if _, err := ParseHashes(p.TokenSHA256); err != nil {
				errs = append(errs, fmt.Errorf("worker pool %q: %w", p.Name, err))
			}
		}
		for j, r := range p.AllowedRepos {
			r = strings.ToLower(strings.TrimSpace(r))
			p.AllowedRepos[j] = r
			if !repoRe.MatchString(r) || strings.HasSuffix(r, "/.") || strings.HasSuffix(r, "/..") {
				errs = append(errs, fmt.Errorf("worker pool %q: allowed_repos entry %q must be owner/repo or owner/*", p.Name, r))
			}
		}
		for _, a := range p.Arch {
			if a != "x64" && a != "arm64" {
				errs = append(errs, fmt.Errorf("worker pool %q: arch must be x64 or arm64, got %q", p.Name, a))
			}
		}
		if p.OverflowAfter > int(MaxOverflowAfter/time.Second) {
			errs = append(errs, fmt.Errorf("worker pool %q: overflow_after is more than %v", p.Name, MaxOverflowAfter))
		}
		if p.MaxCPU < 0 || p.MaxRAMGB < 0 || p.OverflowAfter < 0 || p.ClaimTimeout < 0 || p.Lease < 0 || p.HeartbeatTimeout < 0 {
			errs = append(errs, fmt.Errorf("worker pool %q: a negative number", p.Name))
		}
	}
	slices.SortStableFunc(c.Pools, func(a, b PoolConfig) int {
		if a.Order != b.Order {
			return a.Order - b.Order
		}
		return strings.Compare(a.Name, b.Name)
	})
	return errors.Join(errs...)
}

// Pool returns the pool with this name.
func (c Config) Pool(name string) (PoolConfig, bool) {
	for _, p := range c.Pools {
		if p.Name == name {
			return p, true
		}
	}
	return PoolConfig{}, false
}

// ParseHashes reads hex SHA-256 hashes, one in each line or separated by
// commas. Empty lines and lines that start with "#" do not count. Text
// without a hash (for example "revoked") gives no hash: all tokens fail.
func ParseHashes(text string) ([][]byte, error) {
	var out [][]byte
	for _, f := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == ',' || r == '\r' }) {
		f = strings.TrimSpace(f)
		if f == "" || strings.HasPrefix(f, "#") || strings.EqualFold(f, "revoked") {
			continue
		}
		f = strings.TrimPrefix(strings.ToLower(f), "sha256:")
		b, err := hex.DecodeString(f)
		if err != nil || len(b) != sha256.Size {
			return nil, fmt.Errorf("a token hash must be 64 hex characters (SHA-256)")
		}
		out = append(out, b)
	}
	return out, nil
}
