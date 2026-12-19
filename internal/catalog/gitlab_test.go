// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/identity"
)

func TestPoolForge(t *testing.T) {
	c, err := Parse([]byte(`{
	"presets": {"gl": {"labels": "cpu=2", "pool": {"size": 1, "forge": "gitlab"}}},
	"fleets": {
		"gh": {"labels": "cpu=2", "pool": {"size": 1}},
		"gh2": {"labels": "cpu=2", "pool": {"size": 1, "forge": "github"}},
		"glf": {"labels": "cpu=4", "pool": {"size": 2, "forge": "gitlab", "spot": true}, "allowed_repos": ["acme/*"]}
	}}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"runner-gl": ForgeGitLab,
		"fleet-gh":  ForgeGitHub,
		"fleet-gh2": ForgeGitHub,
		"fleet-glf": ForgeGitLab,
	} {
		d, ok := c.FindPool(name)
		if !ok || d.Pool.EffectiveForge() != want {
			t.Errorf("FindPool(%q) = %+v %v, want forge %q", name, d.Pool, ok, want)
		}
	}
	if _, ok := c.FindPool("missing"); ok {
		t.Error("FindPool(missing) = true")
	}
	// repo_service_accounts covers GitHub pools only, not GitLab pools.
	m, err := identity.Parse(`{"acme/*": "acme@p.iam.gserviceaccount.com"}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.PoolsOnlyOwnIdentity(m, true, []string{"acme"}); len(got) != 2 {
		t.Errorf("PoolsOnlyOwnIdentity = %v, want only the 2 GitHub pools", got)
	}
}

func TestPoolForgeRejectsInvalid(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"unknown forge", `{"presets":{"p":{"labels":"cpu=2","pool":{"size":1,"forge":"bitbucket"}}}}`, "pool forge"},
		{"windows preset", `{"presets":{"p":{"labels":"cpu=2/os=windows","pool":{"size":1,"forge":"gitlab"}}}}`, "Linux VM"},
		{"serverless fleet", `{"fleets":{"f":{"labels":"cpu=2/runtime=serverless","pool":{"size":1,"forge":"gitlab"}}}}`, "Linux VM"},
		{"scale set fleet", `{"fleets":{"f":{"labels":"cpu=2","scale_set":true,"scale_set_url":"https://github.com/acme","pool":{"size":1,"forge":"gitlab"}}}}`, "GitHub only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
