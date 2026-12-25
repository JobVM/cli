// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	core "github.com/jobvm/cli/internal/doctor"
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
	want(t, preflightRun(t, f, nil, "pre.gcp.quota"), provider.Pass, "The quotas are large enough for 10 jobs at the same time")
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

// TestPreflightOrgPolicyImages: the image projects that
// compute.trustedImageProjects must trust. A dev CLI with the default
// runner images needs stock Ubuntu (FAIL) and maybe the release image
// project (WARN). A release CLI needs the release image project (FAIL)
// and maybe stock Ubuntu (WARN). Images in an own project need only that
// project. The proxy VMs need stock Ubuntu, the NAT VMs Debian.
// requireShieldedVm names the two Shielded VM settings.
func TestPreflightOrgPolicyImages(t *testing.T) {
	rp := "projects/" + ReleaseImageProject
	policy := func(allowed ...string) *fakeAPI {
		f := preflightFake()
		f.set("POST", crmAPI+"projects/p1:getEffectiveOrgPolicy", map[string]any{
			"booleanPolicy": map[string]any{"enforced": true},
			"listPolicy":    map[string]any{"allowedValues": append([]string{"us-central1", "all"}, allowed...)}})
		return f
	}
	own := map[string]string{
		"image-x64":   "projects/acme-images/global/images/family/runner-x64",
		"image-arm64": "projects/acme-images/global/images/family/runner-arm64",
	}
	with := func(m map[string]string, kv ...string) map[string]string {
		out := map[string]string{}
		for k, v := range m {
			out[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}
		return out
	}
	cases := []struct {
		name    string
		allowed []string
		params  map[string]string
		st      provider.Status
		has     []string
		hasNot  []string
	}{
		{"dev, ubuntu trusted", []string{"is:" + ubuntuImageProject}, nil, provider.Warn,
			[]string{"WARN " + rp + " is not a trusted image project", "set vm_secure_boot = true and vm_vtpm = true"},
			[]string{"ubuntu-os-cloud is not a trusted"}},
		{"dev, ubuntu not trusted", []string{"is:" + rp}, map[string]string{"jobvm-version": "dev"}, provider.Fail,
			[]string{"FAIL " + ubuntuImageProject + " is not a trusted image project"},
			[]string{rp + " is not a trusted"}},
		{"release, release project not trusted", []string{"is:" + ubuntuImageProject}, map[string]string{"jobvm-version": "0.1.2"}, provider.Fail,
			[]string{"FAIL " + rp + " is not a trusted image project; the default runner images of a release"},
			[]string{"ubuntu-os-cloud is not a trusted"}},
		{"release, only the release project", []string{"is:" + rp}, map[string]string{"jobvm-version": "0.1.2"}, provider.Warn,
			[]string{"WARN " + ubuntuImageProject + " is not a trusted image project"},
			[]string{"FAIL " + ubuntuImageProject, "FAIL " + rp}},
		{"own images, only the own project", []string{"is:projects/acme-images"}, with(own, "jobvm-version", "0.1.2"), provider.Pass,
			nil, []string{"is not a trusted image project"}},
		{"own images, own project not trusted", []string{"is:" + ubuntuImageProject, "is:" + rp}, own, provider.Fail,
			[]string{"FAIL projects/acme-images is not a trusted image project; the image_x64 image"},
			[]string{"ubuntu-os-cloud is not a trusted", rp + " is not a trusted"}},
		{"image in the install project", []string{"is:projects/p1"}, map[string]string{"image-x64": "global/images/family/x", "image-arm64": "my-arm-image"}, provider.Pass,
			nil, []string{"is not a trusted image project"}},
		{"managed_proxy needs ubuntu", []string{"is:projects/acme-images"}, with(own, "egress", "managed_proxy"), provider.Fail,
			[]string{"FAIL " + ubuntuImageProject + " is not a trusted image project; the proxy VMs"}, nil},
		{"self_nat needs debian", []string{"is:projects/acme-images"}, with(own, "egress", "self_nat"), provider.Fail,
			[]string{"FAIL " + debianImageProject + " is not a trusted image project; the NAT VMs"}, nil},
	}
	for _, c := range cases {
		r := preflightRun(t, policy(c.allowed...), c.params, "pre.gcp.orgpolicy")
		d := strings.Join(r.Details, "\n")
		// The fake gives one policy for all constraints: look only at
		// the lines of compute.trustedImageProjects.
		st := provider.Pass
		for _, l := range r.Details {
			if l, ok := strings.CutPrefix(l, "compute.trustedImageProjects: "); ok {
				st = core.Worse(st, provider.Status(strings.Fields(l)[0]))
			}
		}
		if st != c.st {
			t.Errorf("%s: image status %s, want %s:\n%s", c.name, st, c.st, d)
		}
		for _, s := range c.has {
			if !strings.Contains(d, s) {
				t.Errorf("%s: details have no %q:\n%s", c.name, s, d)
			}
		}
		for _, s := range c.hasNot {
			if strings.Contains(d, s) {
				t.Errorf("%s: details have %q:\n%s", c.name, s, d)
			}
		}
	}
}

func TestImageProject(t *testing.T) {
	for v, want := range map[string]string{
		"projects/acme/global/images/family/x":                                  "projects/acme",
		"https://www.googleapis.com/compute/v1/projects/acme/global/images/img": "projects/acme",
		"global/images/family/x":                                                "projects/p1",
		"my-image":                                                              "projects/p1",
	} {
		if got := imageProject(v, "p1"); got != want {
			t.Errorf("%s: %s, want %s", v, got, want)
		}
	}
}

// TestReleaseImageProject: ReleaseImageProject is the value of
// local.release_project in terraform/release.tf.
func TestReleaseImageProject(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../../terraform/release.tf")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*release_project\s*=\s*"([^"]+)"`).FindSubmatch(b)
	if m == nil {
		t.Fatal("terraform/release.tf has no release_project")
	}
	if string(m[1]) != ReleaseImageProject {
		t.Errorf("release_project %q, ReleaseImageProject %q", m[1], ReleaseImageProject)
	}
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
