// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"slices"
	"testing"

	"github.com/jobvm/cli/internal/identity"
)

func TestPoolsOnlyOwnIdentity(t *testing.T) {
	c, err := Parse([]byte(`{
	"presets": {"big": {"labels": "cpu=8", "pool": {"size": 1}}},
	"fleets": {
		"e2e":    {"labels": "cpu=2", "pool": {"size": 1}, "allowed_repos": ["acme/e2e"]},
		"mixed":  {"labels": "cpu=2", "pool": {"size": 1}, "allowed_repos": ["acme/e2e", "acme/web"]},
		"owner":  {"labels": "cpu=2", "pool": {"size": 1}, "allowed_repos": ["corp/*"]},
		"glob":   {"labels": "cpu=2", "pool": {"size": 1}, "allowed_repos": ["*/e2e"]},
		"prefix": {"labels": "cpu=2", "pool": {"size": 1}, "allowed_repos": ["corp/svc-*"]},
		"open":   {"labels": "cpu=2", "pool": {"size": 1}},
		"nopool": {"labels": "cpu=2", "allowed_repos": ["acme/e2e"]},
		"ss":     {"labels": "cpu=2", "pool": {"size": 1}, "scale_set": true, "scale_set_url": "https://github.com/corp", "allowed_repos": ["corp/*"]}
	}}`))
	if err != nil {
		t.Fatal(err)
	}
	m, err := identity.Parse(`{"acme/e2e": "e2e@p.iam.gserviceaccount.com", "corp/*": "corp@p.iam.gserviceaccount.com"}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		m         *identity.Map
		repoScope bool
		owners    []string
		want      []string
	}{
		{"no map", nil, true, nil, nil},
		{"repo scope", m, true, nil, []string{"fleet-e2e", "fleet-owner", "fleet-prefix"}},
		// With org or auto scope, the owner/repo key can miss a job.
		{"org scope", m, false, nil, []string{"fleet-owner", "fleet-prefix"}},
		// acme has no owner/* key: the open pools serve acme jobs.
		{"owners with a gap", m, true, []string{"corp", "acme"}, []string{"fleet-e2e", "fleet-owner", "fleet-prefix"}},
		{"all owners", m, true, []string{"corp", "CORP"}, []string{"fleet-e2e", "fleet-open", "fleet-owner", "fleet-prefix", "runner-big"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := c.PoolsOnlyOwnIdentity(tc.m, tc.repoScope, tc.owners)
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
	var nilCat *Catalog
	if got := nilCat.PoolsOnlyOwnIdentity(m, true, nil); got != nil {
		t.Errorf("nil catalog: %v", got)
	}
}
