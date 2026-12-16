// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// TestPreflightIAMDefaults: pre.gcp.iam tests the permissions of the
// default resources and names the role for each missing permission.
func TestPreflightIAMDefaults(t *testing.T) {
	for _, p := range []string{
		"artifactregistry.repositories.create", // docker_layer_cache, registry_mirrors
		"logging.buckets.create",               // insights
		"logging.sinks.create",
		"logging.links.create",
		"bigquery.datasets.create",
		"bigquery.transfers.update",
		"secretmanager.secrets.create",
		"run.services.create",
		"iam.serviceAccounts.create",
		"compute.instanceTemplates.create",
		"pubsub.topics.create", // egress_baseline alerts
		"pubsub.topics.setIamPolicy",
	} {
		if !slices.Contains(applyPerms, p) {
			t.Errorf("applyPerms has no %s", p)
		}
	}
	seen := map[string]bool{}
	for _, p := range applyPermRoles {
		if seen[p.Perm] {
			t.Errorf("%s two times", p.Perm)
		}
		seen[p.Perm] = true
		if !strings.HasPrefix(p.Role, "roles/") {
			t.Errorf("%s: role %q", p.Perm, p.Role)
		}
	}
	if len(applyPerms) > 100 {
		t.Errorf("%d permissions; testIamPermissions takes 100 at most", len(applyPerms))
	}

	f := preflightFake()
	var have []string
	for _, p := range applyPerms {
		if p != "logging.sinks.create" && p != "artifactregistry.repositories.create" && p != "logging.buckets.create" {
			have = append(have, p)
		}
	}
	f.set("POST", crmAPI+"projects/p1:testIamPermissions", map[string]any{"permissions": have})
	r := preflightRun(t, f, nil, "pre.gcp.iam")
	want(t, r, provider.Fail, "3 of")
	wantDetails := []string{
		"artifactregistry.repositories.create (roles/artifactregistry.admin)",
		"logging.buckets.create (roles/logging.configWriter)",
		"logging.sinks.create (roles/logging.configWriter)",
	}
	if !slices.Equal(r.Details, wantDetails) {
		t.Errorf("details: %v", r.Details)
	}
	if !strings.Contains(r.Fix, "roles/artifactregistry.admin, roles/logging.configWriter") || strings.Count(r.Fix, "roles/logging.configWriter") != 1 {
		t.Errorf("fix: %q", r.Fix)
	}
}
