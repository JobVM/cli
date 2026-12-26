// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

const (
	runLocations = "https://run.googleapis.com/v1/projects/acme-ci-123/locations"
	runUS        = "https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services"
	runUSJobs    = "https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/jobs"
	runEU        = "https://run.googleapis.com/v2/projects/acme-ci-123/locations/europe-west1/services"
	repoURL      = "https://artifactregistry.googleapis.com/v1/projects/acme-ci-123/locations/us-central1/repositories/jobvm"
	storageURL   = "https://storage.googleapis.com/storage/v1/b?project=acme-ci-123&prefix=jobvm-"
	secretsURL   = "https://secretmanager.googleapis.com/v1/projects/acme-ci-123/secrets/"
)

// The fake project has: a runner VM and a sticky disk of this install, a
// VM of another install, a NAT VM of Terraform (destroy deletes it), an
// unlabeled pool VM of an old controller (the default install), a sticky
// image and snapshot, a runner image of an image build (no install
// label), a VM and a disk of a running image build, and the controller
// image repository.
func uninstallFake(t *testing.T) *fakeAPI {
	t.Helper()
	f := newFakeAPI()
	c := "https://compute.googleapis.com/compute/v1/projects/acme-ci-123/"
	f.get[c+"aggregated/instances"] = map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{
			map[string]any{"name": "jobvm-123-a1", "zone": "https://x/zones/us-central1-a", "status": "RUNNING", "labels": map[string]any{"jobvm": "runner", "jobvm-install": "jobvm"}},
			map[string]any{"name": "other-9-a1", "zone": "https://x/zones/us-central1-a", "status": "RUNNING", "labels": map[string]any{"jobvm": "runner", "jobvm-install": "other"}},
			map[string]any{"name": "jobvm-nat-a", "zone": "https://x/zones/us-central1-a", "status": "RUNNING", "labels": map[string]any{"jobvm": "nat"}},
			map[string]any{"name": "jobvm-pool-old", "zone": "https://x/zones/us-central1-b", "status": "TERMINATED", "labels": map[string]any{"jobvm": "pool"}},
			map[string]any{"name": "packer-abc", "zone": "https://x/zones/us-central1-a", "status": "RUNNING", "labels": map[string]any{"jobvm": "packer-build"}},
		}},
	}}
	f.get[c+"aggregated/disks"] = map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"disks": []any{
			map[string]any{"name": "jobvm-sticky-deps-a", "zone": "https://x/zones/us-central1-a", "status": "READY", "labels": map[string]any{"jobvm": "sticky", "jobvm-install": "jobvm"}},
			map[string]any{"name": "packer-abc", "zone": "https://x/zones/us-central1-a", "status": "READY", "labels": map[string]any{"jobvm": "packer-build"}},
		}},
	}}
	f.get[c+"global/images"] = map[string]any{"items": []any{
		map[string]any{"name": "jobvm-sticky-deps-1", "status": "READY", "labels": map[string]any{"jobvm": "sticky", "jobvm-install": "jobvm"}},
		map[string]any{"name": "jobvm-runner-ubuntu-2404-v7", "status": "READY", "labels": map[string]any{"jobvm": "runner"}},
	}}
	f.get[c+"global/snapshots"] = map[string]any{"items": []any{
		map[string]any{"name": "jobvm-sticky-snap-1", "status": "READY", "labels": map[string]any{"jobvm-sticky": "deps", "jobvm-install": "jobvm"}},
	}}
	f.get[repoURL] = map[string]any{"name": "projects/acme-ci-123/locations/us-central1/repositories/jobvm"}
	// The controller of the default install uses the image repository.
	f.get[runUS] = map[string]any{"services": []any{
		controllerSvc("us-central1", "jobvm", "us-central1-docker.pkg.dev/acme-ci-123/jobvm/controller:v1", ""),
	}}
	// The controller of the default install, with its settings.
	ctl := controllerSvc("us-central1", "jobvm", "us-central1-docker.pkg.dev/acme-ci-123/jobvm/controller:v1", "")
	ctl["uri"] = "https://jobvm-controller-x.a.run.app"
	env := ctl["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	for k, v := range map[string]string{"JOBVM_STATE_BUCKET": "jobvm-artifacts-acme-ci-123-0a1b2c", "JOBVM_CACHE_BUCKET": "jobvm-cache-acme-ci-123-0a1b2c",
		"JOBVM_CONSOLE_DB": "firestore://acme-ci-123/jobvm-console", "JOBVM_INSIGHTS_DATASET": "acme-ci-123.jobvm_insights", "JOBVM_ALLOWED_OWNERS": "acme"} {
		env["env"] = append(env["env"].([]any), map[string]any{"name": k, "value": v})
	}
	env["env"] = append(env["env"].([]any), map[string]any{"name": "JOBVM_GITHUB_APP", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "jobvm-github-app", "version": "latest"}}})
	f.get[runUS+"/jobvm-controller"] = ctl
	f.get[runUS+"/"] = &gcpdoctor.HTTPError{Code: 404, Msg: "not found"}
	f.get[storageURL] = map[string]any{"items": []any{
		map[string]any{"name": "jobvm-artifacts-acme-ci-123-0a1b2c"}, map[string]any{"name": "jobvm-cache-acme-ci-123-0a1b2c"},
		map[string]any{"name": "jobvm-two-cache-acme-ci-123-0a1b2c"}, map[string]any{"name": "jobvm-notes"},
	}}
	f.get[strings.TrimSuffix(repoURL, "/jobvm")+"?"] = map[string]any{"repositories": []any{
		map[string]any{"name": "projects/p/locations/l/repositories/jobvm-mirror", "labels": map[string]any{"jobvm-install": "jobvm"}},
		map[string]any{"name": "projects/p/locations/l/repositories/other-mirror", "labels": map[string]any{"jobvm-install": "other"}},
	}}
	// Three Cloud Run regions; europe-west1 has no service. The project
	// cannot use me-central2: the list answers 403 for it, as Google does.
	f.get[runLocations] = map[string]any{"locations": []any{
		map[string]any{"locationId": "us-central1"}, map[string]any{"locationId": "europe-west1"}, map[string]any{"locationId": "me-central2"},
	}}
	f.get[runEU] = map[string]any{}
	// No Cloud Run job in a region (the longest prefix wins in the fake).
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/"] = map[string]any{}
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/me-central2/services"] = &gcpdoctor.HTTPError{Code: 403,
		Msg: "Permission denied on 'locations/me-central2' (or it may not exist)."}
	old := uninstallAPI
	t.Cleanup(func() { uninstallAPI = old })
	uninstallAPI = func(context.Context, string) (gcpdoctor.API, error) { return f, nil }
	return f
}

// controllerSvc is a controller service of the fake project. token is
// the GITHUB_TOKEN secret reference; "" is App mode.
func controllerSvc(region, install, image, token string) map[string]any {
	env := []any{map[string]any{"name": "JOBVM_PROJECT", "value": "acme-ci-123"}}
	if token != "" {
		env = append(env, map[string]any{"name": "GITHUB_TOKEN", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": token, "version": "latest"}}})
	} else {
		env = append(env, map[string]any{"name": "GITHUB_APP_PRIVATE_KEY", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": install + "-github-app", "version": "latest"}}})
	}
	return map[string]any{"name": "projects/acme-ci-123/locations/" + region + "/services/" + install + "-controller",
		"labels":   map[string]any{"jobvm": "controller", "jobvm-install": install},
		"template": map[string]any{"containers": []any{map[string]any{"image": image, "env": env}}}}
}

// dryRun runs jobvm uninstall --dry-run with args and wants exit 0.
func dryRun(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if code, err := run(context.Background(), append([]string{"uninstall", "--dry-run", "--project", "acme-ci-123"}, args...), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	return out.String()
}

func TestUninstallDryRun(t *testing.T) {
	f := uninstallFake(t)
	s := dryRun(t, "--name", "jobvm")
	for _, want := range []string{
		"nothing changes",
		"Other installs in the project: other. Nothing below is of them.",
		"The steps for this install (8). JobVM does none of them for you:",
		"\n1. Stop new jobs\n", "\n2. Wait for the running jobs\n", "jobvm status --project acme-ci-123",
		"The install has 2 runner VMs now.",
		"\n3. Copy the data that you want to keep\n", "gcloud storage cp -r gs://jobvm-artifacts-acme-ci-123-0a1b2c/state ./jobvm-state-backup",
		"\n4. Destroy the resources of the Terraform module\n   CAUTION: ", "terraform -chdir=jobvm-install destroy",
		"- bucket jobvm-cache-acme-ci-123-0a1b2c: ", "- Firestore database jobvm-console: ", "- log bucket jobvm-insights: ",
		"- BigQuery dataset jobvm_insights: ", "- secret jobvm-github-app: ", "- image repository jobvm-mirror: ",
		"\n5. Delete what the controller made\n",
		"gcloud compute instances delete jobvm-123-a1 --zone us-central1-a --project acme-ci-123 --quiet",
		"gcloud compute instances delete jobvm-pool-old --zone us-central1-b --project acme-ci-123 --quiet",
		"gcloud compute disks delete jobvm-sticky-deps-a --zone us-central1-a --project acme-ci-123",
		"gcloud compute images delete jobvm-sticky-deps-1 --project acme-ci-123",
		"gcloud compute snapshots delete jobvm-sticky-snap-1 --project acme-ci-123",
		"\n6. Delete the image repository jobvm (us-central1)\n",
		"gcloud artifacts repositories delete jobvm --location us-central1 --project acme-ci-123",
		"\n7. Delete the GitHub App\n", "https://github.com/organizations/acme/settings/apps", "https://jobvm-controller-x.a.run.app",
		"\n8. Delete the folder of the install\n",
		"the project cannot use 1 Cloud Run regions (no service there): me-central2",
		"not listed: 1 images with the label jobvm and no jobvm-install label",
		"build instance packer-abc (us-central1-a, RUNNING): an image build, not of this install; no command",
		"build disk packer-abc (us-central1-a, READY): an image build, not of this install; no command",
		"https://jobvm.dev/docs/uninstall",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	for _, bad := range []string{"other-9-a1", "jobvm-nat-a", "delete jobvm-runner-ubuntu-2404-v7", "delete packer-abc", "jobvm-two", "jobvm-notes", "other-mirror", "bq rm", "token", "rm -rf"} {
		if strings.Contains(s, bad) {
			t.Errorf("%s is not a leftover of this install:\n%s", bad, s)
		}
	}
	// Read-only: GET calls only.
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("not read-only: %s", c)
		}
	}

	// Another install name: only its own resources.
	s = dryRun(t, "--name", "other")
	if !strings.Contains(s, "other-9-a1") || strings.Contains(s, "jobvm-123-a1") || strings.Contains(s, "jobvm-pool-old") {
		t.Errorf("--name other:\n%s", s)
	}
	// The install jobvm uses the image repository: the second install
	// must not get a delete command for it.
	if strings.Contains(s, "repositories delete") || !strings.Contains(s, "keep it; used by the controller of install jobvm") {
		t.Errorf("--name other, shared image repository:\n%s", s)
	}
}

// With more than one install in the project, --name is required: its
// default "jobvm" is the wrong install for a second install.
func TestUninstallNeedsName(t *testing.T) {
	uninstallFake(t)
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"uninstall", "--dry-run", "--project", "acme-ci-123"}, &out)
	if code != 2 || err == nil || !strings.Contains(err.Error(), "more than one install (jobvm, other)") || !strings.Contains(err.Error(), "--name NAME") {
		t.Errorf("%d %v", code, err)
	}
	if strings.Contains(out.String(), "delete") {
		t.Errorf("delete commands before the refusal:\n%s", out.String())
	}
}

// Aggregated lists: unreachable zones and a cut list get a "not read"
// note.
func TestUninstallUnreachable(t *testing.T) {
	f := uninstallFake(t)
	c := "https://compute.googleapis.com/compute/v1/projects/acme-ci-123/"
	f.get[c+"aggregated/disks"] = map[string]any{"items": map[string]any{}, "unreachables": []string{"zones/us-east1-b"}}
	s := dryRun(t, "--name", "jobvm")
	if !strings.Contains(s, "not read: disks: the zones zones/us-east1-b did not answer") {
		t.Errorf("unreachable zone:\n%s", s)
	}
	f.get[c+"global/snapshots"] = map[string]any{"items": []any{}, "nextPageToken": "more"}
	s = dryRun(t, "--name", "jobvm")
	if !strings.Contains(s, "not read: snapshots: the list is not complete: the API gave the token of page 2 again") {
		t.Errorf("no end:\n%s", s)
	}
}

// Without --dry-run, the command refuses: it never deletes.
func TestUninstallNeedsDryRun(t *testing.T) {
	uninstallFake(t)
	code, err := run(context.Background(), []string{"uninstall", "--project", "acme-ci-123"}, &bytes.Buffer{})
	if code == 0 || err == nil || !strings.Contains(err.Error(), "--dry-run") || !strings.Contains(err.Error(), "https://jobvm.dev/docs/uninstall") {
		t.Errorf("%d %v", code, err)
	}
	if code, err := run(context.Background(), []string{"uninstall", "--dry-run"}, &bytes.Buffer{}); code == 0 || err == nil {
		t.Error("no --project accepted")
	}
}

// The token secret line comes only when the secret exists (token mode).
// In App mode the secret does not exist, and the dry run has no line
// for it (finding 11 of the fresh install test of 2026-12-05).
func TestUninstallTokenSecret(t *testing.T) {
	f := uninstallFake(t)
	if s := dryRun(t, "--name", "jobvm"); strings.Contains(s, "token") {
		t.Errorf("App mode: a token secret line:\n%s", s)
	}
	f.get[secretsURL+"tok-github-token"] = map[string]any{"name": "projects/acme-ci-123/secrets/tok-github-token"}
	if s := dryRun(t, "--name", "tok"); !strings.Contains(s, "the token secret tok-github-token (token mode)\n") || !strings.Contains(s, "gcloud secrets delete tok-github-token --project acme-ci-123") {
		t.Errorf("token mode: no delete command:\n%s", s)
	}
	// A secret that was not read, and no service uses it.
	f.get[secretsURL+"den-github-token"] = &gcpdoctor.HTTPError{Code: 403, Msg: "denied"}
	if s := dryRun(t, "--name", "den"); !strings.Contains(flat(s), "The secret: not read (HTTP 403: denied); no Cloud Run service or job of the project uses it. Run the command only if it exists. gcloud secrets delete den-github-token") {
		t.Errorf("secret not read:\n%s", s)
	}
	// A secret that was not read, and another service reads it: keep it.
	f.get[runEU] = map[string]any{"services": []any{controllerSvc("europe-west1", "eu", "x", "den-github-token")}}
	if s := dryRun(t, "--name", "den"); strings.Contains(s, "secrets delete") || !strings.Contains(s, "the token secret den-github-token (token mode): keep it; used by the controller of install eu") {
		t.Errorf("secret not read, used:\n%s", s)
	}
}

// An install in another region, the serverless runners of another
// install and a Cloud Run job of the user keep the repository.
func TestUninstallImageRepoUsers(t *testing.T) {
	f := uninstallFake(t)
	img := "us-central1-docker.pkg.dev/acme-ci-123/jobvm/"
	f.get[runEU] = map[string]any{"services": []any{
		controllerSvc("europe-west1", "eu", img+"controller:v2", ""),
	}}
	if s := dryRun(t, "--name", "jobvm"); strings.Contains(s, "repositories delete") || !strings.Contains(s, "keep it; used by the controller of install eu") {
		t.Errorf("other region:\n%s", s)
	}
	f.get[runEU] = map[string]any{"services": []any{
		map[string]any{"name": "projects/acme-ci-123/locations/europe-west1/services/byo-sl-small",
			"labels":   map[string]any{"jobvm": "serverless", "jobvm-install": "byo"},
			"template": map[string]any{"containers": []any{map[string]any{"image": img + "cloudrun-base:2.338.2"}}}},
	}}
	f.get[runUSJobs] = map[string]any{"jobs": []any{
		map[string]any{"name": "projects/acme-ci-123/locations/us-central1/jobs/nightly",
			"template": map[string]any{"template": map[string]any{"containers": []any{map[string]any{"image": img + "tools:1"}}}}},
		// The serverless jobs of this install: terraform destroy deletes them.
		map[string]any{"name": "projects/acme-ci-123/locations/us-central1/jobs/jobvm-sl-small",
			"labels":   map[string]any{"jobvm": "serverless", "jobvm-install": "jobvm"},
			"template": map[string]any{"template": map[string]any{"containers": []any{map[string]any{"image": img + "cloudrun-base:2.338.2"}}}}},
	}}
	s := dryRun(t, "--name", "jobvm")
	if strings.Contains(s, "repositories delete") ||
		!strings.Contains(s, "keep it; used by the Cloud Run job nightly (us-central1), the serverless runners of install byo") ||
		strings.Contains(s, "jobvm-sl-small") || strings.Contains(s, "serverless runners of install jobvm") {
		t.Errorf("serverless and job users:\n%s", s)
	}
	// The repository read fails, but users are known: keep it.
	f.get[repoURL] = &gcpdoctor.HTTPError{Code: 403, Msg: "denied"}
	if s := dryRun(t, "--name", "jobvm"); strings.Contains(s, "repositories delete") || !strings.Contains(s, "the image repository jobvm (us-central1): keep it; used by") {
		t.Errorf("repository not read, used:\n%s", s)
	}
	// The repository read fails, no user: the command with "if it exists".
	f.get[runEU] = map[string]any{}
	f.get[runUSJobs] = map[string]any{}
	if s := dryRun(t, "--name", "jobvm"); !strings.Contains(flat(s), "not read (HTTP 403: denied); no Cloud Run service or job of the project uses it. Run the command only if it exists. gcloud artifacts repositories delete jobvm") {
		t.Errorf("repository not read, no user:\n%s", s)
	}
}

// When the Cloud Run services of a region were not read, the dry run
// cannot prove that no other install uses the repository or the secret:
// it says "keep it" and prints no command.
func TestUninstallServicesNotRead(t *testing.T) {
	f := uninstallFake(t)
	f.get[secretsURL+"jobvm-github-token"] = map[string]any{"name": "x"}
	f.get[runEU] = &gcpdoctor.HTTPError{Code: 403, Msg: "denied"}
	s := dryRun(t, "--name", "jobvm")
	for _, w := range []string{
		"the image repository jobvm (us-central1): keep it until a read of the Cloud Run services and jobs of the project succeeds",
		"the token secret jobvm-github-token (token mode): keep it until a read of the Cloud Run services and jobs of the project succeeds",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	if strings.Contains(s, "repositories delete") || strings.Contains(s, "secrets delete") {
		t.Errorf("a delete command with no read of the services:\n%s", s)
	}
}

// The token secret name comes from GITHUB_TOKEN of the controller
// (jobvm init --token-secret). A secret that another install reads gets
// "keep it".
func TestUninstallTokenSecretFromController(t *testing.T) {
	f := uninstallFake(t)
	own := controllerSvc("us-central1", "tok", "us-central1-docker.pkg.dev/acme-ci-123/other/controller:v1", "projects/acme-ci-123/secrets/shared-token")
	f.get[runUS] = map[string]any{"services": []any{own}}
	if s := dryRun(t, "--name", "tok"); !strings.Contains(s, "gcloud secrets delete shared-token --project acme-ci-123") || strings.Contains(s, "tok-github-token") {
		t.Errorf("own secret:\n%s", s)
	}
	f.get[runEU] = map[string]any{"services": []any{
		controllerSvc("europe-west1", "tok2", "x", "shared-token"),
	}}
	if s := dryRun(t, "--name", "tok"); strings.Contains(s, "secrets delete") || !strings.Contains(s, "the token secret shared-token (token mode): keep it; used by the controller of install tok2") {
		t.Errorf("shared secret:\n%s", s)
	}
	// App mode: no token line, also when a secret with the default name exists.
	f.get[runEU] = map[string]any{}
	f.get[runUS] = map[string]any{"services": []any{controllerSvc("us-central1", "tok", "x", "")}}
	f.get[secretsURL+"tok-github-token"] = map[string]any{"name": "x"}
	if s := dryRun(t, "--name", "tok"); strings.Contains(s, "token secret") || strings.Contains(s, "tok-github-token") {
		t.Errorf("App mode:\n%s", s)
	}
}

// flat is a text with one space between the words.
func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

func dryRunJSON(t *testing.T, args ...string) uninstallPlan {
	t.Helper()
	var p uninstallPlan
	s := dryRun(t, append(args, "--json")...)
	if err := json.Unmarshal([]byte(s), &p); err != nil {
		t.Fatalf("%v\n%s", err, s)
	}
	for i, st := range p.Steps {
		if st.Number != i+1 || st.ID == "" || st.Title == "" {
			t.Errorf("step %d: %+v", i+1, st)
		}
	}
	return p
}

func stepIDs(p uninstallPlan) string {
	var ids []string
	for _, s := range p.Steps {
		ids = append(ids, s.ID)
	}
	return strings.Join(ids, " ")
}

const bqURL = "https://bigquery.googleapis.com/bigquery/v2/projects/acme-ci-123/datasets/"

// --json has the same steps. A dataset with tables gets a step before the
// destroy; the folder of the install gives the tool and the state.
func TestUninstallJSON(t *testing.T) {
	f := uninstallFake(t)
	t.Chdir(t.TempDir())
	p := dryRunJSON(t, "--name", "jobvm")
	if got := stepIDs(p); got != "stop_jobs wait backup destroy leftovers image_repository github_app folder" || !p.DryRun || p.Controller != "found" {
		t.Errorf("%s %+v", got, p)
	}
	f.get[bqURL+"jobvm_events/tables"] = map[string]any{"totalItems": 3}
	if err := os.MkdirAll("my ci/x", 0o755); err != nil {
		t.Fatal(err)
	}
	tf := strings.Replace(applyMainTF, `bucket = "acme-state"`, "bucket = \"acme-state\"\n    prefix = \"jobvm/acme-ci-123/jobvm\"", 1)
	if err := os.WriteFile("my ci/main.tf", []byte(tf), 0o600); err != nil {
		t.Fatal(err)
	}
	p = dryRunJSON(t, "--dir", "my ci", "--name", "jobvm")
	if got := stepIDs(p); got != "stop_jobs wait backup bigquery_events destroy leftovers image_repository github_app folder" {
		t.Fatal(got)
	}
	for i, want := range map[int]string{
		3: "bq rm -r -f -d acme-ci-123:jobvm_events",
		4: "-chdir='my ci' destroy",
		8: "gcloud storage rm --recursive --all-versions gs://acme-state/jobvm/acme-ci-123/jobvm\nrm -rf 'my ci'",
	} {
		if got := strings.Join(p.Steps[i].Commands, "\n"); !strings.Contains(got, want) {
			t.Errorf("step %d: no %q in %q", i+1, want, got)
		}
	}
	// No prefix: never a command for the full bucket.
	if err := os.WriteFile("my ci/main.tf", []byte(applyMainTF), 0o600); err != nil {
		t.Fatal(err)
	}
	p = dryRunJSON(t, "--dir", "my ci", "--name", "jobvm")
	if got := strings.Join(p.Steps[8].Commands, "\n"); got != "rm -rf 'my ci'" {
		t.Errorf("state bucket with no prefix: %q", got)
	}
}

// After the destroy, only the steps that are left.
func TestUninstallAfterDestroy(t *testing.T) {
	f := uninstallFake(t)
	f.get[runUS+"/jobvm-controller"] = &gcpdoctor.HTTPError{Code: 404, Msg: "gone"}
	f.get[runUS] = map[string]any{}
	// Buckets stay: the destroy did not end.
	if got := stepIDs(dryRunJSON(t, "--name", "jobvm")); got != "backup destroy leftovers image_repository github_app folder" {
		t.Errorf("a destroy that did not end: %s", got)
	}
	f.get[storageURL] = map[string]any{}
	p := dryRunJSON(t, "--name", "jobvm")
	if got := stepIDs(p); got != "leftovers image_repository github_app folder" || p.Controller != "not_found" {
		t.Errorf("after the destroy: %s", got)
	}
	// The buckets were not read: the destroy step stays.
	f.get[storageURL] = &gcpdoctor.HTTPError{Code: 403, Msg: "denied"}
	if p := dryRunJSON(t, "--name", "jobvm"); !strings.Contains(stepIDs(p), "destroy") || !strings.Contains(strings.Join(p.NotRead, " "), "buckets: HTTP 403") {
		t.Errorf("buckets not read: %+v", p)
	}
}

// The controller is in another region: the steps would be wrong.
func TestUninstallWrongRegion(t *testing.T) {
	f := uninstallFake(t)
	f.get[runUS] = map[string]any{}
	f.get[runUS+"/jobvm-controller"] = &gcpdoctor.HTTPError{Code: 404, Msg: "gone"}
	f.get[runEU] = map[string]any{"services": []any{controllerSvc("europe-west1", "jobvm", "x", "")}}
	code, err := run(context.Background(), []string{"uninstall", "--dry-run", "--project", "acme-ci-123", "--name", "jobvm"}, &bytes.Buffer{})
	if code != 2 || err == nil || !strings.Contains(err.Error(), "give --region europe-west1") {
		t.Errorf("%d %v", code, err)
	}
}

// The own database of the user and an unread controller.
func TestUninstallOwnDatabase(t *testing.T) {
	f := uninstallFake(t)
	svc := controllerSvc("us-central1", "jobvm", "x", "")
	c := svc["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	c["env"] = append(c["env"].([]any), map[string]any{"name": "JOBVM_CONSOLE_DB", "value": "firestore://acme-ci-123/shared"})
	f.get[runUS+"/jobvm-controller"] = svc
	s := dryRun(t, "--name", "jobvm")
	if strings.Contains(s, "- Firestore database") || !strings.Contains(s, "your own database of the console shared: JobVM did not make it") {
		t.Errorf("own database:\n%s", s)
	}
	f.get[runUS+"/jobvm-controller"] = &gcpdoctor.HTTPError{Code: 403, Msg: "denied"}
	p := dryRunJSON(t, "--name", "jobvm")
	if p.Controller != "not_read" || len(p.NotRead) == 0 || !strings.Contains(stepIDs(p), "destroy") {
		t.Errorf("controller not read: %+v", p)
	}
}

// One command for all resources of a kind in a zone; each name is quoted.
func TestDeleteCmds(t *testing.T) {
	ls := []leftover{{Kind: "image", Name: "a"}, {Kind: "image", Name: "b;rm x"}, {Kind: "instance", Name: "v", Zone: "z1"}, {Kind: "instance", Name: "w", Zone: "z2"}}
	got := strings.Join(deleteCmds(ls, "p"), "\n")
	want := "gcloud compute images delete a 'b;rm x' --project p --quiet\ngcloud compute instances delete v --zone z1 --project p --quiet\ngcloud compute instances delete w --zone z2 --project p --quiet"
	if got != want {
		t.Errorf("%s", got)
	}
	var many []leftover
	for range deleteBatch + 1 {
		many = append(many, leftover{Kind: "image", Name: "i"})
	}
	if n := len(deleteCmds(many, "p")); n != 2 {
		t.Errorf("%d commands", n)
	}
}
