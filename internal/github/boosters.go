// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// The booster Apps for the console: an extra App of the pool that adds its
// own API budget (docs/github-apps.md). All values come from the memory of
// the pool, so a page makes no GitHub call for them.

import (
	"cmp"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The advice of AppPool.
const (
	AdviceFine    = "not_needed"  // the budget is fine
	AdviceUnknown = "not_known"   // no budget was read
	AdviceInstall = "install"     // an App gives no budget: it is not installed
	AdviceAdd     = "recommended" // an owner has less than lowShare of its budget
)

// lowShare is the share of the limits of an owner under which the pool needs
// one more App.
const lowShare = 0.10

// AppPool is the primary App and the booster Apps.
type AppPool struct {
	Apps   []PoolApp     `json:"apps"`   // the primary App first
	Owners []OwnerBudget `json:"owners"` // of the primary App, sorted
	Advice string        `json:"advice"`
}

// PoolApp is one App.
type PoolApp struct {
	Name    string     `json:"name"`
	Slug    string     `json:"slug,omitempty"`
	Primary bool       `json:"primary"`
	Health  Health     `json:"health"`
	Until   time.Time  `json:"until,omitzero"` // the end of exhausted or broken
	Reason  string     `json:"reason,omitempty"`
	Owners  []AppOwner `json:"owners"`
	// NotInstalled: the App has no installation, so it gives no budget.
	NotInstalled bool   `json:"not_installed,omitempty"`
	InstallURL   string `json:"install_url,omitempty"`
}

// AppOwner is one App for one owner.
type AppOwner struct {
	Owner string `json:"owner"`
	// Installed is yes, no or not_known.
	Installed string     `json:"installed"`
	Budget    *AppBudget `json:"budget,omitempty"` // nil: not read
}

// AppBudget is a core rate limit that was read and did not reset since.
type AppBudget struct {
	Remaining int64     `json:"remaining"`
	Limit     int64     `json:"limit"`
	Reset     time.Time `json:"reset,omitzero"`
}

// OwnerBudget is the sum of the budgets that were read for one owner.
type OwnerBudget struct {
	Owner     string `json:"owner"`
	AppBudget        // the sum; Reset is the earliest one
	Read      int    `json:"apps_read"` // the Apps in the sum
	Apps      int    `json:"apps"`      // the Apps that are installed on the owner
	Low       bool   `json:"low,omitempty"`
}

// The values of AppOwner.Installed.
const (
	InstalledYes     = "yes"
	InstalledNo      = "no"
	InstalledUnknown = "not_known"
)

// Lowest is the owner with the smallest sum. Nil: no budget was read.
func (p AppPool) Lowest() *OwnerBudget {
	var low *OwnerBudget
	for i, o := range p.Owners {
		if o.Read > 0 && (low == nil || o.Remaining < low.Remaining) {
			low = &p.Owners[i]
		}
	}
	return low
}

// Boosters is the count of the Apps without the primary one.
func (p AppPool) Boosters() int { return max(len(p.Apps)-1, 0) }

// AppPool makes the view. read has budgets of the primary App that the caller
// read itself, by owner; they go before the values of the pool. web is the
// address of GitHub.
func (s PoolStatus) AppPool(web string, read map[string]AppBudget) AppPool {
	out := AppPool{Apps: []PoolApp{}, Owners: []OwnerBudget{}}
	creds := slices.Clone(s.Credentials)
	creds = slices.DeleteFunc(creds, func(c CredentialStatus) bool { return c.Kind != KindApp })
	slices.SortStableFunc(creds, func(a, b CredentialStatus) int {
		return cmp.Compare(btoi(b.Primary), btoi(a.Primary))
	})
	var owners []string
	add := func(o string) {
		if o != "" && !slices.ContainsFunc(owners, func(x string) bool { return strings.EqualFold(x, o) }) {
			owners = append(owners, o)
		}
	}
	for _, c := range creds {
		if c.Primary {
			for o := range read {
				add(o)
			}
			for _, in := range c.Installations {
				if in.ID != 0 && in.Health != HealthBroken {
					add(in.Owner)
				}
			}
		}
	}
	slices.Sort(owners)
	secondary := false
	for _, c := range creds {
		a := PoolApp{Name: c.Name, Slug: c.Slug, Primary: c.Primary, Health: c.Health, Until: c.Until, Reason: c.Reason, Owners: []AppOwner{}}
		if c.Slug != "" {
			a.InstallURL = web + "/apps/" + url.PathEscape(c.Slug) + "/installations/new"
		}
		listed := !c.InstallationsChecked.IsZero() && c.InstallationsError == ""
		installs := 0
		for _, in := range c.Installations {
			if in.ID != 0 && in.Health != HealthBroken {
				installs++
			}
			secondary = secondary || in.Health == HealthExhausted && strings.Contains(in.Reason, "secondary")
		}
		a.NotInstalled = listed && installs == 0
		for _, o := range owners {
			x := AppOwner{Owner: o, Installed: InstalledUnknown}
			if listed {
				x.Installed = InstalledNo
			}
			for _, in := range c.Installations {
				if in.ID == 0 || !strings.EqualFold(in.Owner, o) {
					continue
				}
				if x.Installed = InstalledYes; in.Health == HealthBroken {
					x.Installed = InstalledNo
					continue
				}
				x.Budget = coreBudget(in, s.Time)
			}
			if c.Primary {
				for k, b := range read {
					if strings.EqualFold(k, o) {
						x.Installed, x.Budget = InstalledYes, &b
					}
				}
			}
			a.Owners = append(a.Owners, x)
		}
		out.Apps = append(out.Apps, a)
	}
	low, install := false, false
	for i, o := range owners {
		sum := OwnerBudget{Owner: o}
		for _, a := range out.Apps {
			x := a.Owners[i]
			if x.Installed == InstalledYes {
				sum.Apps++
			}
			if b := x.Budget; b != nil {
				sum.Read++
				sum.Remaining, sum.Limit = sum.Remaining+b.Remaining, sum.Limit+b.Limit
				if !b.Reset.IsZero() && (sum.Reset.IsZero() || b.Reset.Before(sum.Reset)) {
					sum.Reset = b.Reset
				}
			}
		}
		// With an App that has no value, the sum is not the budget: it tells
		// nothing about the need.
		sum.Low = sum.Read > 0 && sum.Read >= sum.Apps && float64(sum.Remaining) < lowShare*float64(sum.Limit)
		low = low || sum.Low
		out.Owners = append(out.Owners, sum)
	}
	for _, a := range out.Apps {
		install = install || a.NotInstalled
	}
	switch {
	case install:
		out.Advice = AdviceInstall
	case low || !secondary && len(out.Apps) > 0 && !slices.ContainsFunc(out.Apps, func(a PoolApp) bool { return a.Health != HealthExhausted }):
		out.Advice = AdviceAdd
	case out.Lowest() == nil:
		out.Advice = AdviceUnknown
	default:
		out.Advice = AdviceFine
	}
	return out
}

// coreBudget is the read sequence of the core limit, which the pool uses to
// pick an App. Nil: it was not read, or it reset since.
func coreBudget(in InstallationStatus, now time.Time) *AppBudget {
	var out *AppBudget
	for _, b := range in.Buckets {
		if b.Resource == "core" && b.Reset.After(now) && (out == nil || b.Sequence == SequenceRead) {
			out = &AppBudget{Remaining: b.Remaining, Limit: b.Limit, Reset: b.Reset}
		}
	}
	return out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
