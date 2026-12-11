// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package identity maps a GitHub repository to the cloud identity of its
// runner VMs (the install setting repo_service_accounts,
// docs/cloud-access.md).
//
// The install decides the map. A job, a workflow label or a repository
// config file cannot choose an identity: a repository could then name the
// identity of another repository.
//
// Keys:
//
//	owner/repo  one repository
//	owner/*     each repository of the owner without its own entry
//
// The match ignores case (GitHub names ignore case). An owner/repo entry
// wins over the owner/* entry of the same owner. A repository with no
// entry gets the default identity of the install (the runner service
// account).
package identity

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Scope tells which entries apply to a VM.
type Scope int

const (
	// ScopeRepo: the VM runs a job of one known repository. Both entry
	// kinds apply.
	ScopeRepo Scope = iota
	// ScopeOwner: GitHub can give the VM a job of any repository of the
	// owner (organization runners). Only owner/* entries apply.
	ScopeOwner
	// ScopeNone: the repository of the job is not known for certain (an
	// organization or enterprise scale set). No entry applies.
	ScopeNone
)

// Map is the parsed setting. A nil *Map has no entries.
type Map struct {
	repos  map[string]string // "owner/repo" -> account
	owners map[string]string // "owner" -> account
}

var nameRE = regexp.MustCompile(`^[a-z0-9_.-]+$`)

// Parse reads the setting: a JSON object {"owner/repo": "account", ...}
// (Terraform jsonencode of a map). An empty string or "{}" gives nil.
// check, when it is not nil, checks each account (the provider rule).
func Parse(s string, check func(string) error) (*Map, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	var raw map[string]string
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return nil, fmt.Errorf("repo_service_accounts: want a JSON object of \"owner/repo\" or \"owner/*\" to an account: %v", err)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	m := &Map{repos: map[string]string{}, owners: map[string]string{}}
	for k, v := range raw {
		key := strings.ToLower(strings.TrimSpace(k))
		acct := strings.TrimSpace(v)
		owner, repo, ok := strings.Cut(key, "/")
		if !ok || !nameRE.MatchString(owner) || (repo != "*" && !nameRE.MatchString(repo)) {
			return nil, fmt.Errorf("repo_service_accounts: key %q is not owner/repo or owner/*", k)
		}
		if acct == "" || strings.ContainsAny(acct, " \t\r\n,") {
			return nil, fmt.Errorf("repo_service_accounts: %q: bad account %q", k, v)
		}
		if check != nil {
			if err := check(acct); err != nil {
				return nil, fmt.Errorf("repo_service_accounts: %q: %w", k, err)
			}
		}
		target := m.repos
		if repo == "*" {
			target, key = m.owners, owner
		}
		if old, dup := target[key]; dup && old != acct {
			return nil, fmt.Errorf("repo_service_accounts: %q is in the map twice (keys ignore case)", k)
		}
		target[key] = acct
	}
	return m, nil
}

// Len returns the number of entries.
func (m *Map) Len() int {
	if m == nil {
		return 0
	}
	return len(m.repos) + len(m.owners)
}

// For returns the account of a VM for a job of owner/repo, or "" for the
// default identity of the install.
func (m *Map) For(owner, repo string, scope Scope) string {
	if m == nil || owner == "" || scope == ScopeNone {
		return ""
	}
	owner = strings.ToLower(owner)
	if scope == ScopeRepo && repo != "" {
		if a, ok := m.repos[owner+"/"+strings.ToLower(repo)]; ok {
			return a
		}
	}
	return m.owners[owner]
}

// Accounts returns the different accounts of the map, sorted.
func (m *Map) Accounts() []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, src := range []map[string]string{m.repos, m.owners} {
		for _, a := range src {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	slices.Sort(out)
	return out
}

// RepoKeys returns the owner/repo keys (not the owner/* keys), sorted.
func (m *Map) RepoKeys() []string {
	if m == nil {
		return nil
	}
	var out []string
	for k := range m.repos {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
