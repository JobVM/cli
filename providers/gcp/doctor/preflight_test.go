// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// preflightFake answers for a healthy, empty project in an organization.
func preflightFake() *fakeAPI {
	f := newFake()
	f.set("GET", crmAPI+"projects/p1", map[string]any{"projectNumber": "42", "projectId": "p1", "lifecycleState": "ACTIVE",
		"parent": map[string]any{"type": "organization", "id": "9"}})
	f.set("GET", billingAPI+"projects/p1/billingInfo", map[string]any{"billingEnabled": true})
	f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": []any{
		map[string]any{"config": map[string]any{"name": "serviceusage.googleapis.com"}},
		map[string]any{"config": map[string]any{"name": "cloudresourcemanager.googleapis.com"}},
		map[string]any{"config": map[string]any{"name": "compute.googleapis.com"}},
	}})
	f.set("POST", crmAPI+"projects/p1:testIamPermissions", map[string]any{"permissions": applyPerms})
	f.set("POST", crmAPI+"projects/p1:getEffectiveOrgPolicy", map[string]any{})
	f.set("GET", computeAPI+"projects/p1/regions/us-central1", map[string]any{"status": "UP", "quotas": []any{
		map[string]any{"metric": "CPUS", "limit": 200, "usage": 0},
		map[string]any{"metric": "N2D_CPUS", "limit": 100, "usage": 0},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 4096, "usage": 0},
	}})
	f.set("GET", computeAPI+"projects/p1", map[string]any{"quotas": []any{map[string]any{"metric": "CPUS_ALL_REGIONS", "limit": 32, "usage": 0}}})
	return f
}

func preflightRun(t *testing.T, f *fakeAPI, params map[string]string, id string) provider.Result {
	t.Helper()
	d := &Doctor{API: f, Account: func(context.Context) string { return "me@example.com" }}
	cs, err := d.Preflight(context.Background(), provider.DoctorOptions{Project: "p1", Params: params})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if !strings.HasPrefix(c.ID, "pre.") {
			t.Errorf("preflight check %s has no pre. prefix", c.ID)
		}
		if c.ID == id {
			return c.Run(context.Background())
		}
	}
	t.Fatalf("no check %s", id)
	return provider.Result{}
}

func TestPreflightHealthy(t *testing.T) {
	f := preflightFake()
	want(t, preflightRun(t, f, nil, "pre.gcp.project"), provider.Pass, "me@example.com can read p1")
	want(t, preflightRun(t, f, nil, "pre.gcp.billing"), provider.Pass, "billing is enabled")
	r := preflightRun(t, f, nil, "pre.gcp.apis")
	want(t, r, provider.Warn, "APIs off;")
	want(t, preflightRun(t, f, nil, "pre.gcp.iam"), provider.Pass, "permissions for apply")
	want(t, preflightRun(t, f, nil, "pre.gcp.orgpolicy"), provider.Pass, "none blocks")
	want(t, preflightRun(t, f, nil, "pre.gcp.quota"), provider.Pass, "the quotas fit 10 concurrent jobs")
	want(t, preflightRun(t, f, nil, "pre.gcp.controller-image"), provider.Skip, "no --controller-image")
}

func TestPreflightProblems(t *testing.T) {
	f := preflightFake()
	f.set("GET", billingAPI+"projects/p1/billingInfo", map[string]any{"billingEnabled": false})
	want(t, preflightRun(t, f, nil, "pre.gcp.billing"), provider.Fail, "billing is off")

	f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": []any{}})
	want(t, preflightRun(t, f, nil, "pre.gcp.apis"), provider.Fail, "Terraform needs first")
	r0 := preflightRun(t, f, nil, "pre.gcp.quota")
	want(t, r0, provider.Skip, "Compute Engine API is off")
	if !strings.Contains(r0.Fix, "gcloud services enable compute.googleapis.com --project p1") || len(r0.Details) == 0 {
		t.Errorf("quota skip: fix %q, details %v", r0.Fix, r0.Details)
	}

	f = preflightFake()
	f.set("POST", crmAPI+"projects/p1:testIamPermissions", map[string]any{"permissions": []string{"resourcemanager.projects.get"}})
	r := preflightRun(t, f, nil, "pre.gcp.iam")
	want(t, r, provider.Fail, "permissions for apply are missing")
	if len(r.Details) != len(applyPerms)-1 {
		t.Errorf("details: %v", r.Details)
	}

	f.set("GET", computeAPI+"projects/p1/regions/us-central1", &HTTPError{Code: 404, Msg: "not found"})
	want(t, preflightRun(t, f, nil, "pre.gcp.quota"), provider.Fail, "does not exist")

	f.set("GET", crmAPI+"projects/p1", &HTTPError{Code: 403, Msg: "denied"})
	want(t, preflightRun(t, f, nil, "pre.gcp.project"), provider.Fail, "cannot read project p1")

	f.set("GET", crmAPI+"projects/p1", &HTTPError{Code: 403, Msg: "Cloud Resource Manager API has not been used in project p1 before or it is disabled."})
	r = preflightRun(t, f, nil, "pre.gcp.project")
	want(t, r, provider.Fail, "Cloud Resource Manager API is off")
	if !strings.Contains(r.Fix, "gcloud services enable cloudresourcemanager.googleapis.com --project p1") {
		t.Errorf("fix: %q", r.Fix)
	}
	f.set("GET", crmAPI+"projects/p1", &HTTPError{Code: 403, Msg: "Caller does not have required permission to use project p1. Grant the caller the roles/serviceusage.serviceUsageConsumer role, or a custom role with the serviceusage.services.use permission"})
	r = preflightRun(t, f, nil, "pre.gcp.project")
	want(t, r, provider.Fail, "cannot use project p1 yet")
	if !strings.Contains(r.Fix, "wait some minutes") || !strings.Contains(r.Fix, "serviceUsageConsumer") {
		t.Errorf("fix: %q", r.Fix)
	}
}

func TestPreflightOrgPolicy(t *testing.T) {
	f := preflightFake()
	// One answer for all constraints: a list policy that allows only
	// "in:europe-locations". It blocks the region and the Cloud Run
	// ingress "all", and restricts external IPs.
	f.set("POST", crmAPI+"projects/p1:getEffectiveOrgPolicy", map[string]any{
		"listPolicy": map[string]any{"allowedValues": []string{"in:europe-locations"}}})
	r := preflightRun(t, f, nil, "pre.gcp.orgpolicy")
	want(t, r, provider.Fail, "blocks the install")
	d := strings.Join(r.Details, "\n")
	for _, s := range []string{"region us-central1 is not allowed", "ingress \"all\" is blocked", "use egress nat or managed_proxy", "projects/ubuntu-os-cloud is not a trusted"} {
		if !strings.Contains(d, s) {
			t.Errorf("details have no %q:\n%s", s, d)
		}
	}
	f.set("POST", crmAPI+"projects/p1:getEffectiveOrgPolicy", &HTTPError{Code: 403, Msg: "denied"})
	want(t, preflightRun(t, f, nil, "pre.gcp.orgpolicy"), provider.Skip, "no permission")

	f.set("GET", crmAPI+"projects/p1", map[string]any{"projectNumber": "42", "lifecycleState": "ACTIVE"})
	want(t, preflightRun(t, f, nil, "pre.gcp.orgpolicy"), provider.Pass, "no organization")
}

func TestRegionMatch(t *testing.T) {
	cases := []struct {
		v, region string
		ok        bool
	}{
		{"us-central1", "us-central1", true},
		{"in:us-locations", "us-central1", true},
		{"in:us-central1-locations", "us-central1", true},
		{"in:eu-locations", "europe-west4", true},
		{"in:europe-locations", "us-central1", false},
		{"in:asia-locations", "asia-east1", true},
		{"under:in:us-locations", "us-east1", true},
	}
	for _, c := range cases {
		if got := regionMatch(c.region)(c.v); got != c.ok {
			t.Errorf("%s %s: %v", c.v, c.region, got)
		}
	}
}

func TestPreflightControllerImage(t *testing.T) {
	f := preflightFake()
	img := "us-central1-docker.pkg.dev/p1/jobvm/controller:v1"
	repo := registryAPI + "projects/p1/locations/us-central1/repositories/jobvm"
	params := map[string]string{"controller-image": img}
	want(t, preflightRun(t, f, params, "pre.gcp.controller-image"), provider.Fail, "repository jobvm does not exist")
	f.set("GET", repo, map[string]any{"name": "jobvm"})
	want(t, preflightRun(t, f, params, "pre.gcp.controller-image"), provider.Fail, "tag v1 of controller is not pushed")
	f.set("GET", repo+"/packages/controller/tags/v1", map[string]any{"name": "v1"})
	want(t, preflightRun(t, f, params, "pre.gcp.controller-image"), provider.Pass, "controller:v1 exists")
	want(t, preflightRun(t, f, map[string]string{"controller-image": "ghcr.io/x/y:1"}, "pre.gcp.controller-image"), provider.Skip, "not an Artifact Registry")
}

func TestCMEKNote(t *testing.T) {
	pol := func(denied ...string) effPolicy {
		var e effPolicy
		_ = json.Unmarshal(fmt.Appendf(nil, `{"listPolicy":{"deniedValues":%s}}`, must(json.Marshal(denied))), &e)
		return e
	}
	if st, msg := cmekNote(effPolicy{}); st != provider.Pass || msg != "" {
		t.Errorf("no policy: %s %q", st, msg)
	}
	if st, msg := cmekNote(pol("is:compute.googleapis.com", "storage.googleapis.com")); st != provider.Warn ||
		!strings.Contains(msg, "compute.googleapis.com, storage.googleapis.com; set kms_key") {
		t.Errorf("compute and storage: %s %q", st, msg)
	}
	if st, msg := cmekNote(pol("compute.googleapis.com", "run.googleapis.com")); st != provider.Fail || !strings.Contains(msg, "run.googleapis.com") {
		t.Errorf("cloud run: %s %q", st, msg)
	}
	if st, _ := cmekNote(pol("bigquery.googleapis.com")); st != provider.Pass {
		t.Errorf("an other service: %s", st)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
