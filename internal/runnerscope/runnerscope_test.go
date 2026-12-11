// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package runnerscope

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{"": Repo, "repo": Repo, "org": Org, "auto": Auto, "AUTO": Auto, " org ": Org} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
	if Valid("x") || !Valid("auto") || !Valid("") {
		t.Error("Valid")
	}
	if ForAccount("Organization") != Org || ForAccount("User") != Repo || ForAccount("") != Org {
		t.Error("ForAccount: an organization gets org runners, a user repo runners, an unknown account the organization form")
	}
}

func TestFixedScopeNeedsNoLookup(t *testing.T) {
	for _, cfg := range []string{"repo", "org", ""} {
		r := &Resolver{Config: cfg,
			AccountType: func(context.Context, string, int64) (string, error) {
				t.Fatal("lookup with a fixed scope")
				return "", nil
			}}
		got, err := r.Scope(context.Background(), "acme", 1, "User")
		if err != nil || got != Normalize(cfg) {
			t.Errorf("%q: %q %v", cfg, got, err)
		}
	}
}

// A mixed install: one organization owner and one user owner. Each
// owner gets its own scope.
func TestAutoMixedOwners(t *testing.T) {
	types := map[string]string{"acme": "Organization", "bob": "User"}
	lookups := 0
	r := &Resolver{Config: Auto,
		AccountType: func(_ context.Context, owner string, _ int64) (string, error) {
			lookups++
			if t, ok := types[strings.ToLower(owner)]; ok {
				return t, nil
			}
			return "", errors.New("not found")
		},
		Permissions: func(context.Context, int64) (map[string]string, error) {
			return map[string]string{"organization_self_hosted_runners": "write"}, nil
		}}
	ctx := context.Background()
	if s, err := r.Scope(ctx, "acme", 1, ""); err != nil || s != Org {
		t.Errorf("acme: %q %v", s, err)
	}
	if s, err := r.Scope(ctx, "Bob", 2, ""); err != nil || s != Repo {
		t.Errorf("bob: %q %v", s, err)
	}
	// The account type is cached (case-insensitive owner).
	r.Scope(ctx, "ACME", 1, "")
	r.Scope(ctx, "bob", 2, "")
	if lookups != 2 {
		t.Errorf("lookups %d, want 2", lookups)
	}
	// The webhook type comes first: no lookup.
	if s, _ := r.Scope(ctx, "carol", 3, "User"); s != Repo || lookups != 2 {
		t.Errorf("carol from the webhook: %q, lookups %d", s, lookups)
	}
	if s, ok := r.Cached("carol"); !ok || s != Repo {
		t.Errorf("Cached carol: %q %v", s, ok)
	}
	// An unknown owner: an error, not a guess.
	if _, err := r.Scope(ctx, "ghost", 4, ""); err == nil {
		t.Error("ghost: want an error")
	}
}

// An organization App made before "auto" has "administration: write" and
// no "organization_self_hosted_runners: write". It keeps repository
// runners until the permission is there.
func TestAutoOrgFallsBackToRepoRunners(t *testing.T) {
	perms := map[string]string{"administration": "write"}
	now := time.Unix(1000, 0)
	r := &Resolver{Config: Auto, Now: func() time.Time { return now },
		AccountType: func(context.Context, string, int64) (string, error) { return "Organization", nil },
		Permissions: func(context.Context, int64) (map[string]string, error) {
			out := map[string]string{}
			for k, v := range perms {
				out[k] = v
			}
			return out, nil
		}}
	ctx := context.Background()
	if s, _ := r.Scope(ctx, "acme", 7, ""); s != Repo {
		t.Errorf("old org App: %q, want repo", s)
	}
	// The owner accepts the new permission. After the cache time, org.
	perms["organization_self_hosted_runners"] = "write"
	if s, _ := r.Scope(ctx, "acme", 7, ""); s != Repo {
		t.Errorf("cached: %q", s)
	}
	now = now.Add(DefaultTTL + time.Second)
	if s, _ := r.Scope(ctx, "acme", 7, ""); s != Org {
		t.Errorf("after the permission: %q, want org", s)
	}
	// Neither permission: org (the registration error and the doctor tell why).
	r2 := &Resolver{Config: Auto,
		AccountType: func(context.Context, string, int64) (string, error) { return "Organization", nil },
		Permissions: func(context.Context, int64) (map[string]string, error) { return map[string]string{}, nil }}
	if s, _ := r2.Scope(ctx, "acme", 7, ""); s != Org {
		t.Errorf("no runner permission: %q", s)
	}
	// Permissions not known (a token credential): org.
	r3 := &Resolver{Config: Auto,
		AccountType: func(context.Context, string, int64) (string, error) { return "Organization", nil },
		Permissions: func(context.Context, int64) (map[string]string, error) { return nil, ErrPermissionsUnknown }}
	if s, err := r3.Scope(ctx, "acme", 7, ""); s != Org || err != nil {
		t.Errorf("unknown permissions: %q %v", s, err)
	}
	// A lookup error of the permissions: an error (try again later).
	r4 := &Resolver{Config: Auto,
		AccountType: func(context.Context, string, int64) (string, error) { return "Organization", nil },
		Permissions: func(context.Context, int64) (map[string]string, error) { return nil, errors.New("HTTP 502") }}
	if _, err := r4.Scope(ctx, "acme", 7, ""); err == nil {
		t.Error("permission lookup error: want an error")
	}
}

func TestAutoWithoutLookup(t *testing.T) {
	r := &Resolver{Config: Auto}
	if _, err := r.Scope(context.Background(), "acme", 1, ""); err == nil {
		t.Error("no lookup and no type: want an error")
	}
	if s, err := r.Scope(context.Background(), "acme", 1, "Organization"); err != nil || s != Org {
		t.Errorf("%q %v", s, err)
	}
	var nilR *Resolver
	if s, err := nilR.Scope(context.Background(), "acme", 1, ""); err != nil || s != Repo {
		t.Errorf("nil resolver: %q %v", s, err)
	}
}
