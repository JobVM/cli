// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// planRun makes the folder, then runs the command with the plan: one run
// that shows it and one with --approve-apply. It returns the last run.
func planRun(t *testing.T, plan string, exists ...string) (installDoc, *fakeRunner) {
	t.Helper()
	setVersion(t, "0.2.0")
	f, r, _ := installFakes(t, "")
	dir := t.TempDir()
	if code, s, err := installWith(t, dir); code != exitApproval {
		t.Fatalf("setup: %d %v\n%s", code, err, s)
	}
	r.showJSON = plan
	for _, n := range exists {
		f.get[secondSA+n+"-controller@"] = map[string]any{"email": n}
	}
	args := installArgs(dir, "--yes", "--json")
	runInstallJSON(t, args...)
	d, _, _, _ := runInstallJSON(t, append(args, "--approve-apply")...)
	return d, r
}

func noApply(t *testing.T, d installDoc, r *fakeRunner) {
	t.Helper()
	if n := r.count("tofu apply"); n != 0 {
		t.Errorf("the guard did not stop: %d apply, exit %d", n, d.ExitCode)
	}
}

// A delete at one address and a create at another address destroys the
// install. It is not a move: a move is a no-op with previous_address.
func TestPlanCheckModuleRenamedDestroysInstall(t *testing.T) {
	d, r := planRun(t, planOf(
		saChange("module.jobvm", `"delete"`, ownProject, "jobvm", "", ""),
		saChange("module.ci", `"create"`, "", "", ownProject, "jobvm"),
		`{"address":"module.jobvm.google_storage_bucket.artifacts","change":{"actions":["delete"]}}`), "jobvm")
	noApply(t, d, r)
}

// Another env on the existing controller can be a normal edit, or a
// copied folder. The plan has a caution, in the text and in the JSON.
func TestInstallEnvChangeCaution(t *testing.T) {
	setVersion(t, "0.2.0")
	service := func(env string) string {
		return `{"project":"` + ownProject + `","name":"jobvm-controller","location":"us-central1","template":[{"containers":[{"env":[` + env + `]}]}]}`
	}
	const test = `{"name":"JOBVM_ENV","value":"test"}`
	for _, tc := range []struct{ before, after, want string }{
		{"", test, `the env of the install "jobvm" in the project acme-ci-123 (us-central1) changes from "production" to "test"`},
		{test, "", `from "test" to "production"`},
		{test, test, ""},
		{`{"name":"JOBVM_ENV","value":"production"}`, "", ""},
	} {
		_, r, _ := installFakes(t, "")
		r.showJSON = planOf(`{"address":"module.jobvm.google_cloud_run_v2_service.run[\"controller\"]","change":{"actions":["update"],"before":` + service(tc.before) + `,"after":` + service(tc.after) + `}}`)
		d, code, _, text := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...)
		if code != exitApproval || d.Plan == nil {
			t.Fatalf("exit %d, %+v", code, d)
		}
		c := strings.Join(d.Plan.Cautions, "\n")
		if (tc.want == "") != (c == "") || !strings.Contains(c, tc.want) || (tc.want != "" && !strings.Contains(text, "CAUTION: ")) {
			t.Errorf("%q to %q: cautions %q", tc.before, tc.after, c)
		}
	}
}

// The values of the controller account are not in the plan (a name from
// a resource that does not exist yet): the check passes in silence.
func TestPlanCheckNameNotKnownInPlan(t *testing.T) {
	d, r := planRun(t, planOf(`{"address":"module.jobvm.google_service_account.controller","change":{"actions":["create"],"after":{"project":"`+ownProject+`"},"after_unknown":{"account_id":true}}}`), "jobvm")
	noApply(t, d, r)
}

// The state has no controller account (a first apply that failed early).
func TestPlanCheckStateWithoutControllerAccount(t *testing.T) {
	d, r := planRun(t, planOf(
		saChange("module.jobvm", `"create"`, "", "", ownProject, "ci"),
		`{"address":"module.jobvm.google_compute_network.this[0]","change":{"actions":["delete","create"],"before":{"name":"jobvm-net"},"after":{"name":"ci-net"}}}`))
	noApply(t, d, r)
}

// A plan JSON that is not readable: a typed yes applies with no check.
func TestPlanCheckUnreadablePlanTypedYes(t *testing.T) {
	setVersion(t, "0.2.0")
	f, r, _ := installFakes(t, "yes\n")
	r.showJSON = "{"
	f.get[secondSA+"jobvm-controller@"] = &gcpdoctor.HTTPError{Code: 403, Msg: "denied"}
	code, s, err := installWith(t, t.TempDir())
	if r.count("tofu apply") != 0 {
		t.Errorf("applied with no owner check: %d %v\n%s", code, err, s)
	}
}

// The JSON of a refusal: next_command must not be the refused command.
func TestPlanCheckRefusedNextCommand(t *testing.T) {
	d, r := planRun(t, planOf(saChange("module.jobvm", `"delete","create"`, ownProject, "prod", ownProject, "jobvm")), "prod")
	noApply(t, d, r)
	if strings.Contains(d.NextCommand, "jobvm install --project") {
		t.Error("next_command is the refused command again")
	}
	if strings.Contains(d.NextCommand, "--approve-apply") {
		t.Error("next_command has --approve-apply after a refusal")
	}
}

// same is a replace of a tainted resource with the same values. The plan
// does not show the values of computed: the provider makes them.
func same(address, values, computed string) string {
	before := values
	if computed != "" {
		before = strings.Replace(values, "{", "{"+computed+",", 1)
	}
	return tainted(`{"address":"module.jobvm.` + strings.ReplaceAll(address, `"`, `\"`) + `","change":{"actions":["delete","create"],"before":` + before + `,"after":` + values + `}}`)
}

const controllerCreate = `{"address":"module.jobvm.google_cloud_run_v2_service.run[\"controller\"]","change":{"actions":["create"],"before":null,"after":{"project":"` + ownProject + `","name":"jobvm-controller","location":"us-central1"}}}`

// A tainted resource that can hold data: the repair deletes it. That is
// safe only before the first controller runs, so the same plan must make
// or repair the controller service (S1). The repair must not stop for a
// value that the provider computes (S2).
func TestPlanCheckTaintedData(t *testing.T) {
	const p = `"project":"` + ownProject + `"`
	controllerRepair := tainted(strings.ReplaceAll(serviceChange("us-central1", "us-central1"), "ci-controller", "jobvm-controller"))
	for _, tc := range []struct{ name, address, values, computed string }{
		{"bucket", "google_storage_bucket.artifacts", `{` + p + `,"name":"jobvm-artifacts-x","location":"US-CENTRAL1","force_destroy":true}`, ""},
		{"secret", "google_secret_manager_secret.github_app[0]", `{` + p + `,"secret_id":"jobvm-github-app"}`, `"name":"projects/1/secrets/jobvm-github-app"`},
		{"key", "google_kms_crypto_key.attest[0]", `{"name":"runtime-attestation","key_ring":"a"}`, ""},
		{"key ring", "google_kms_key_ring.attest[0]", `{` + p + `,"name":"jobvm-attest-x","location":"us-central1"}`, ""},
		{"dataset", "google_bigquery_dataset.insights[0]", `{` + p + `,"dataset_id":"jobvm_insights","location":"us-central1"}`, ""},
		{"table", `google_bigquery_table.insights_tables["jobs"]`, `{` + p + `,"dataset_id":"jobvm_insights","table_id":"jobs"}`, `"location":"us-central1"`},
		{"log bucket", "google_logging_project_bucket_config.insights[0]", `{` + p + `,"bucket_id":"jobvm-insights","location":"us-central1"}`, `"name":"projects/x/locations/us-central1/buckets/jobvm-insights"`},
		{"queue", "google_cloud_tasks_queue.launch", `{` + p + `,"name":"jobvm-tasks-x","location":"us-central1"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := same(tc.address, tc.values, tc.computed)
			d, r := planRun(t, planOf(c), "jobvm")
			noApply(t, d, r)
			if !strings.Contains(d.Next, "untaint 'module.jobvm."+tc.address+"'") && !strings.Contains(d.Next, "untaint module.jobvm."+tc.address) || !strings.Contains(d.Reason, "tainted") || d.NextCommand != "" {
				t.Errorf("no untaint of the address in %q\n%s", d.Next, d.Reason)
			}
			for n, svc := range map[string]string{"create": controllerCreate, "repair": controllerRepair} {
				if d, r := planRun(t, planOf(c, svc), "jobvm"); r.count("tofu apply") != 1 {
					t.Errorf("controller %s: a false stop: %s", n, d.Reason)
				}
			}
			// The controller of another module block is another install.
			d, r = planRun(t, planOf(c, strings.Replace(controllerCreate, "module.jobvm.", "module.ci.", 1)), "jobvm")
			noApply(t, d, r)
		})
	}
	// Another key ring is another key, also before the first controller.
	other := strings.Replace(same("google_kms_crypto_key.attest[0]", `{"name":"runtime-attestation","key_ring":"a"}`, ""), `"key_ring":"a"`, `"key_ring":"b"`, 1)
	d, r := planRun(t, planOf(other, controllerCreate), "jobvm")
	noApply(t, d, r)
}

// A part that holds no data can go: its service account or its generated
// secret goes with it (S3). The queues of the launches and the completed
// jobs hold tasks, and no setting deletes them.
func TestPlanCheckProtectedNames(t *testing.T) {
	for address, stop := range map[string]bool{
		"google_service_account.controller":                        true,
		"google_service_account.runner":                            true,
		"google_service_account.budget_push[0]":                    false,
		"google_service_account.egress_push[0]":                    false,
		"google_service_account.serverless[0]":                     false,
		"google_secret_manager_secret.webhook":                     true,
		"google_secret_manager_secret.github_app[0]":               true,
		"google_secret_manager_secret.console_token[0]":            false,
		"google_secret_manager_secret.serverless_seal[0]":          false,
		"google_cloud_tasks_queue.launch":                          true,
		"google_cloud_tasks_queue.launch_shard[3]":                 true,
		"google_cloud_tasks_queue.completion[0]":                   true,
		"google_cloud_tasks_queue.serverless[0]":                   false,
		"google_artifact_registry_repository.controller_images[0]": false,
		"google_compute_subnetwork.runners[0]":                     false,
	} {
		d, r := planRun(t, planOf(gone(address, `{"project":"`+ownProject+`"}`)), "jobvm")
		if applied := r.count("tofu apply") == 1; applied == stop {
			t.Errorf("%s: applied %v: %s", address, applied, d.Reason)
		}
	}
}

// A removed block only takes a resource out of the state (forget). The
// text has the same caution as the JSON (S4).
func TestPlanCheckForgetCaution(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	r.showJSON = planOf(`{"address":"module.jobvm.google_storage_bucket.artifacts","change":{"actions":["forget"],"before":{"name":"b"}}}`)
	d, _, _, text := runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...)
	const want = "module.jobvm.google_storage_bucket.artifacts (forget)"
	if d.Plan == nil || strings.Join(d.Plan.Cautions, "\n") != want || !strings.Contains(text, "CAUTION: "+want) {
		t.Errorf("%+v\n%s", d.Plan, text)
	}
}
