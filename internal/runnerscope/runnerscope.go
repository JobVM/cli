// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package runnerscope resolves the runner scope of a GitHub owner.
//
// The Terraform variable runner_scope (env JOBVM_RUNNER_SCOPE) has three
// values:
//
//   - "repo": repository runners for each owner. The App needs
//     "administration: write".
//   - "org": organization runners for each owner. The App needs
//     "organization_self_hosted_runners: write".
//   - "auto" (the module default): organization runners for an
//     organization, repository runners for a personal account. A personal
//     account has no organization runners, so "administration: write" is
//     necessary there.
//
// One install can have an organization owner and a user owner. The
// Resolver thus gives the scope per owner.
package runnerscope

import (
	"context"
	"errors"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// The runner scopes. Repo and Org are the resolved values; Auto is a
// configuration value only.
const (
	Repo = "repo"
	Org  = "org"
	Auto = "auto"
)

// DefaultTTL is the cache time of the installation permissions. After an
// owner accepts "organization_self_hosted_runners: write", the scope of
// an organization goes from repo to org within this time.
const DefaultTTL = 10 * time.Minute

// ErrPermissionsUnknown tells that the credential cannot read the
// installation permissions (a personal token).
var ErrPermissionsUnknown = errors.New("runnerscope: installation permissions not known")

// Normalize returns "repo", "org" or "auto" for a configuration value.
// Empty is "repo" (the controller default before "auto"). Another value
// is returned in lower case; Valid tells if it is correct.
func Normalize(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return Repo
	}
	return v
}

// Valid tells if v is a correct runner_scope value (empty is "repo").
func Valid(v string) bool {
	switch Normalize(v) {
	case Repo, Org, Auto:
		return true
	}
	return false
}

// ForAccount returns the scope that "auto" selects for a GitHub account
// type: "repo" for "User", else "org". An unknown type ("") gets "org":
// the setup page then shows the organization form.
func ForAccount(accountType string) string {
	if strings.EqualFold(accountType, "User") {
		return Repo
	}
	return Org
}

// Resolver gives the runner scope of each owner. The zero value and a
// nil *Resolver give "repo".
type Resolver struct {
	// Config is the runner_scope value: "repo", "org" or "auto".
	Config string
	// AccountType returns "Organization" or "User" for an owner (GET
	// /users/OWNER). Only "auto" uses it, and only when the webhook did
	// not give the type.
	AccountType func(ctx context.Context, owner string, installation int64) (string, error)
	// Permissions returns the permissions of an installation. With
	// "auto", an organization whose installation has "administration:
	// write" but not "organization_self_hosted_runners: write" keeps
	// repository runners (an App made before "auto"). Nil: not checked.
	Permissions func(ctx context.Context, installation int64) (map[string]string, error)
	TTL         time.Duration
	Now         func() time.Time
	Log         *slog.Logger

	mu     sync.Mutex
	types  map[string]string // lower-case owner -> account type
	perms  map[int64]permEntry
	warned map[string]bool
}

type permEntry struct {
	perms map[string]string
	at    time.Time
}

// Fixed returns the scope and true when the configuration is not "auto".
func (r *Resolver) Fixed() (string, bool) {
	if r == nil {
		return Repo, true
	}
	c := Normalize(r.Config)
	return c, c != Auto
}

func (r *Resolver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Resolver) ttl() time.Duration {
	if r.TTL > 0 {
		return r.TTL
	}
	return DefaultTTL
}

// Note records the account type of an owner, for example from a webhook
// payload (repository.owner.type).
func (r *Resolver) Note(owner, accountType string) {
	if r == nil || owner == "" || accountType == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.types == nil {
		r.types = map[string]string{}
	}
	r.types[strings.ToLower(owner)] = accountType
}

// Cached returns the scope of an owner without a GitHub call: the fixed
// scope, or the "auto" scope of a known account type (without the
// permission fallback). ok is false when the type is not known.
func (r *Resolver) Cached(owner string) (scope string, ok bool) {
	if s, fixed := r.Fixed(); fixed {
		return s, true
	}
	r.mu.Lock()
	t, ok := r.types[strings.ToLower(owner)]
	r.mu.Unlock()
	if !ok {
		return "", false
	}
	return ForAccount(t), true
}

// Scope returns "repo" or "org" for the runners of owner. accountType is
// the type from the webhook, or empty. installation is the App
// installation of the owner (0 when not known). With "auto", an error
// tells that the scope is not known yet: the caller tries again later.
func (r *Resolver) Scope(ctx context.Context, owner string, installation int64, accountType string) (string, error) {
	if s, fixed := r.Fixed(); fixed {
		return s, nil
	}
	if accountType != "" {
		r.Note(owner, accountType)
	} else {
		r.mu.Lock()
		accountType = r.types[strings.ToLower(owner)]
		r.mu.Unlock()
	}
	if accountType == "" {
		if r.AccountType == nil {
			return "", fmt.Errorf("runner_scope auto: the account type of %s is not known", owner)
		}
		t, err := r.AccountType(ctx, owner, installation)
		if err != nil {
			return "", fmt.Errorf("runner_scope auto: account type of %s: %w", owner, err)
		}
		if t == "" {
			return "", fmt.Errorf("runner_scope auto: GitHub gave no account type for %s", owner)
		}
		r.Note(owner, t)
		accountType = t
	}
	s := ForAccount(accountType)
	if s != Org || r.Permissions == nil || installation == 0 {
		return s, nil
	}
	p, err := r.installPerms(ctx, installation)
	if errors.Is(err, ErrPermissionsUnknown) {
		return Org, nil
	}
	if err != nil {
		return "", fmt.Errorf("runner_scope auto: permissions of installation %d: %w", installation, err)
	}
	if p["organization_self_hosted_runners"] != "write" && p["administration"] == "write" {
		r.warnOnce(owner)
		return Repo, nil
	}
	return Org, nil
}

func (r *Resolver) installPerms(ctx context.Context, installation int64) (map[string]string, error) {
	r.mu.Lock()
	e, ok := r.perms[installation]
	r.mu.Unlock()
	if ok && r.now().Sub(e.at) < r.ttl() {
		return e.perms, nil
	}
	p, err := r.Permissions(ctx, installation)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.perms == nil {
		r.perms = map[int64]permEntry{}
	}
	r.perms[installation] = permEntry{perms: p, at: r.now()}
	r.mu.Unlock()
	return p, nil
}

func (r *Resolver) warnOnce(owner string) {
	r.mu.Lock()
	if r.warned == nil {
		r.warned = map[string]bool{}
	}
	seen := r.warned[strings.ToLower(owner)]
	r.warned[strings.ToLower(owner)] = true
	r.mu.Unlock()
	if !seen && r.Log != nil {
		r.Log.Warn(docsurl.Links("runner_scope auto: the App installation of this organization has administration: write but not organization_self_hosted_runners: write; JobVM keeps repository runners for it (docs/github-apps.md, \"App permissions\")"),
			"owner", owner)
	}
}
