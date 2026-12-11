// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

const (
	appSA   = "ci-web@p1.iam.gserviceaccount.com"
	otherSA = "ci-acme@p2.iam.gserviceaccount.com" // an account of another project
)

// repoSAFake is a healthy install with two repository service accounts.
// Both exist, the controller can act as both, and both have the JobVM
// roles. extra are more project bindings.
func repoSAFake(statusURL string, extra ...map[string]any) *fakeAPI {
	return repoSAFakeEnv(statusURL, nil, extra...)
}

// repoSAFakeEnv is repoSAFake with more controller env entries.
func repoSAFakeEnv(statusURL string, env []map[string]any, extra ...map[string]any) *fakeAPI {
	env = append(env, map[string]any{"name": "JOBVM_REPO_SERVICE_ACCOUNTS",
		"value": `{"acme/web": "` + appSA + `", "acme/*": "` + otherSA + `"}`})
	f := healthy(statusURL, env...)
	bindings := []any{
		map[string]any{"role": "roles/compute.instanceAdmin.v1", "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": "roles/cloudtasks.enqueuer", "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": "roles/logging.logWriter", "members": []string{"serviceAccount:" + ctlSA, "serviceAccount:" + runSA,
			"serviceAccount:" + appSA, "serviceAccount:" + otherSA}},
		map[string]any{"role": "roles/monitoring.metricWriter", "members": []string{"serviceAccount:" + runSA,
			"serviceAccount:" + appSA, "serviceAccount:" + otherSA}},
		map[string]any{"role": "roles/artifactregistry.writer", "members": []string{"serviceAccount:" + appSA, "serviceAccount:" + otherSA}},
	}
	for _, e := range extra {
		bindings = append(bindings, e)
	}
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": bindings})
	actAs := map[string]any{"bindings": []any{map[string]any{"role": "roles/iam.serviceAccountUser", "members": []string{"serviceAccount:" + ctlSA}}}}
	for _, sa := range []string{appSA, otherSA} {
		f.set("GET", iamAPI+"projects/-/serviceAccounts/"+sa, map[string]any{"email": sa})
		f.set("POST", iamAPI+"projects/-/serviceAccounts/"+sa+":getIamPolicy", actAs)
	}
	// The cache bucket (direct mode in healthy) and the cache bundle
	// bucket (JOBVM_CACHE_BUNDLE is gs://ab/...).
	f.set("GET", storageAPI+"b/cb/iam", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/storage.objectUser", "members": []string{"serviceAccount:" + runSA, "serviceAccount:" + appSA, "serviceAccount:" + otherSA}}}})
	f.set("GET", storageAPI+"b/ab/iam", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/storage.objectViewer", "members": []string{"serviceAccount:" + runSA, "serviceAccount:" + appSA, "serviceAccount:" + otherSA}}}})
	return f
}

func TestConditionPrefixCovers(t *testing.T) {
	const obj = "projects/_/buckets/ab/objects/jobvm-cache/1/x.tar.gz"
	for expr, wantOK := range map[string]bool{
		`resource.name.startsWith("projects/_/buckets/ab/objects/jobvm-cache/")`:                                                                     true,
		`resource.name.startsWith("projects/_/buckets/ab/objects/state/") || resource.name.startsWith("projects/_/buckets/ab/objects/jobvm-cache/")`: true,
		`resource.name.startsWith("projects/_/buckets/ab/objects/state/")`:                                                                           false,
		`resource.name.startsWith("projects/_/buckets/ab/objects/jobvm-cache/") && request.time < timestamp("2020-01-01T00:00:00Z")`:                 false,
		`resource.name.startsWith("projects/_/buckets/ab/objects/jobvm-cache/") || resource.type == "x"`:                                             false,
		``: false,
	} {
		if got := conditionPrefixCovers(expr, obj); got != wantOK {
			t.Errorf("%s: got %v, want %v", expr, got, wantOK)
		}
	}
}

func TestRepoServiceAccounts(t *testing.T) {
	srv := statusServer(t, 200)
	want(t, runCheck(t, checker(t, repoSAFake(srv.URL), srv, nil), "gcp.repo-sa"), provider.Pass, "2 repository service accounts (2 entries)")

	// Not set: no check.
	for _, ch := range checker(t, healthy(srv.URL), srv, nil).Checks() {
		if ch.ID == "gcp.repo-sa" {
			t.Error("gcp.repo-sa without repo_service_accounts")
		}
	}
	// An empty map: SKIP.
	f0 := healthy(srv.URL, map[string]any{"name": "JOBVM_REPO_SERVICE_ACCOUNTS", "value": "{}"})
	want(t, runCheck(t, checker(t, f0, srv, nil), "gcp.repo-sa"), provider.Skip, "no repository service accounts")

	// The account does not exist: FAIL.
	f := repoSAFake(srv.URL)
	f.set("GET", iamAPI+"projects/-/serviceAccounts/"+appSA, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Fail, appSA+": not found")

	// Disabled: FAIL.
	f = repoSAFake(srv.URL)
	f.set("GET", iamAPI+"projects/-/serviceAccounts/"+appSA, map[string]any{"email": appSA, "disabled": true})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Fail, "disabled")

	// The controller cannot act as the account: FAIL with a fix.
	f = repoSAFake(srv.URL)
	f.set("POST", iamAPI+"projects/-/serviceAccounts/"+otherSA+":getIamPolicy", map[string]any{})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa")
	want(t, r, provider.Fail, otherSA+": the controller has no roles/iam.serviceAccountUser")
	if r.Fix == "" {
		t.Error("no fix")
	}

	// serviceAccountUser on the project of the install is enough for an
	// account of that project (not for an account of another project).
	f = repoSAFake(srv.URL, map[string]any{"role": "roles/iam.serviceAccountUser", "members": []string{"serviceAccount:" + ctlSA}})
	f.set("POST", iamAPI+"projects/-/serviceAccounts/"+appSA+":getIamPolicy", map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Pass, "")

	// No log role and no bundle access: WARN.
	f = repoSAFake(srv.URL)
	f.set("GET", storageAPI+"b/ab/iam", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/storage.objectViewer", "members": []string{"serviceAccount:" + runSA, "serviceAccount:" + otherSA}}}})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa")
	want(t, r, provider.Warn, appSA+": cannot read the boot bundles in gs://ab")
	want(t, r, provider.Warn, "1 of 2")

	// TM-2: the module grants the bundle read with a condition on the
	// bundle prefixes. That binding counts; a condition on another prefix
	// does not.
	bundles := `resource.name.startsWith("projects/_/buckets/ab/objects/jobvm-cache/") || resource.name.startsWith("projects/_/buckets/ab/objects/jobvm-otelcol/")`
	f = repoSAFake(srv.URL)
	f.set("GET", storageAPI+"b/ab/iam", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/storage.objectViewer", "members": []string{"serviceAccount:" + runSA, "serviceAccount:" + appSA, "serviceAccount:" + otherSA},
			"condition": map[string]any{"title": "jobvm-bundles-only", "expression": bundles}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Pass, "")
	f.set("GET", storageAPI+"b/ab/iam", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/storage.objectViewer", "members": []string{"serviceAccount:" + appSA, "serviceAccount:" + otherSA},
			"condition": map[string]any{"title": "x", "expression": `resource.name.startsWith("projects/_/buckets/ab/objects/state/")`}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Warn, appSA+": cannot read the boot bundles in gs://ab")

	// No Artifact Registry roles: the mirror and the Docker layer cache.
	f = repoSAFake(srv.URL)
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/logging.logWriter", "members": []string{"serviceAccount:" + appSA, "serviceAccount:" + otherSA}},
		map[string]any{"role": "roles/iam.serviceAccountUser", "members": []string{"serviceAccount:" + ctlSA}},
	}})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa")
	want(t, r, provider.Warn, "no roles/monitoring.metricWriter")
	want(t, r, provider.Warn, "cannot read the docker.io mirror")
	want(t, r, provider.Warn, "cannot write the Docker layer cache")

	// Broad project roles: WARN.
	f = repoSAFake(srv.URL, map[string]any{"role": "roles/editor", "members": []string{"serviceAccount:" + appSA}},
		map[string]any{"role": "roles/iam.serviceAccountTokenCreator", "members": []string{"serviceAccount:" + otherSA}})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa")
	want(t, r, provider.Warn, appSA+": broad project roles: roles/editor")
	want(t, r, provider.Warn, otherSA+": broad project roles: roles/iam.serviceAccountTokenCreator")

	// The controller account in the map: FAIL.
	f = healthy(srv.URL, map[string]any{"name": "JOBVM_REPO_SERVICE_ACCOUNTS", "value": `{"acme/web": "` + ctlSA + `"}`})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Fail, "controller service account")

	// A bad map: FAIL.
	f = healthy(srv.URL, map[string]any{"name": "JOBVM_REPO_SERVICE_ACCOUNTS", "value": `{"acme": "x"}`})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Fail, "not owner/repo")
}

// With a profiles bucket (JOBVM_EBPF_UPLOAD_URL) and the legacy upload
// (JOBVM_EBPF_LEGACY_UPLOAD), each account must create objects in it:
// else the job profile files of its jobs on old images are lost. Without
// the legacy upload, the accounts need no role (the signed upload policy;
// F-06).
func TestRepoServiceAccountProfiles(t *testing.T) {
	srv := statusServer(t, 200)
	f := repoSAFakeEnv(srv.URL, []map[string]any{{"name": "JOBVM_EBPF_UPLOAD_URL", "value": "gs://pb/jobs"}})
	f.set("GET", storageAPI+"b/pb/iam", map[string]any{"bindings": []any{}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Pass, "")

	env := []map[string]any{{"name": "JOBVM_EBPF_UPLOAD_URL", "value": "gs://pb/jobs"}, {"name": "JOBVM_EBPF_LEGACY_UPLOAD", "value": "true"}}
	f = repoSAFakeEnv(srv.URL, env)
	f.set("GET", storageAPI+"b/pb/iam", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/storage.objectCreator", "members": []string{"serviceAccount:" + runSA, "serviceAccount:" + appSA, "serviceAccount:" + otherSA}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Pass, "")

	f = repoSAFakeEnv(srv.URL, env)
	f.set("GET", storageAPI+"b/pb/iam", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/storage.objectCreator", "members": []string{"serviceAccount:" + runSA, "serviceAccount:" + otherSA}}}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa")
	want(t, r, provider.Warn, appSA+": cannot upload the job profile files to gs://pb")
}

func TestSAProject(t *testing.T) {
	if got := saProject(otherSA); got != "p2" {
		t.Errorf("saProject = %q", got)
	}
	if got := saProject("x@developer.gserviceaccount.com"); got != "developer.gserviceaccount.com" {
		t.Errorf("saProject = %q", got)
	}
}

// With docker_layer_cache_per_account, the account must write its own
// cache repository, not the shared one (security review 2026-11-22,
// F-13).
func TestRepoServiceAccountOwnDockerCache(t *testing.T) {
	srv := statusServer(t, 200)
	own := "projects/p1/locations/us-central1/repositories/jobvm-bc-0123456789ab"
	f := repoSAFakeEnv(srv.URL, []map[string]any{{"name": "JOBVM_DOCKER_CACHE_ACCOUNTS",
		"value": `{"` + appSA + `": "us-central1-docker.pkg.dev/p1/jobvm-bc-0123456789ab"}`}})
	// No Artifact Registry writer role in the project.
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/logging.logWriter", "members": []string{"serviceAccount:" + appSA, "serviceAccount:" + otherSA}},
		map[string]any{"role": "roles/monitoring.metricWriter", "members": []string{"serviceAccount:" + appSA, "serviceAccount:" + otherSA}},
		map[string]any{"role": "roles/artifactregistry.reader", "members": []string{"serviceAccount:" + appSA, "serviceAccount:" + otherSA}},
		map[string]any{"role": "roles/iam.serviceAccountUser", "members": []string{"serviceAccount:" + ctlSA}},
	}})
	f.set("GET", artifactAPI+buildcacheRepoName+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/artifactregistry.writer", "members": []string{"serviceAccount:" + otherSA}}}})
	f.set("GET", artifactAPI+own+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/artifactregistry.writer", "members": []string{"serviceAccount:" + appSA}}}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa")
	if r.Status != provider.Pass {
		t.Fatalf("own repository with the writer role: %v %s %v", r.Status, r.Reason, r.Details)
	}
	// The own repository without the role: WARN.
	f.set("GET", artifactAPI+own+":getIamPolicy", map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.repo-sa"), provider.Warn, "cannot write the Docker layer cache")
}
