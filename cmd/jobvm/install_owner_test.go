// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// saChange is a change of the controller service account in a plan. An
// empty name is no value on that side.
func saChange(module, actions, beforeProject, before, afterProject, after string) string {
	side := func(project, name string) string {
		if name == "" {
			return "null"
		}
		return `{"project":"` + project + `","account_id":"` + name + `-controller"}`
	}
	return `{"address":"` + module + `.google_service_account.controller","change":{"actions":[` + actions + `],"before":` +
		side(beforeProject, before) + `,"after":` + side(afterProject, after) + `}}`
}

// serviceChange is a change of the controller service: a replace from the
// region before to the region after.
func serviceChange(before, after string) string {
	side := func(region string) string {
		return `{"project":"` + ownProject + `","name":"ci-controller","location":"` + region + `"}`
	}
	return `{"address":"module.jobvm.google_cloud_run_v2_service.run[\"controller\"]","change":{"actions":["delete","create"],"before":` + side(before) + `,"after":` + side(after) + `}}`
}

func tainted(change string) string {
	return strings.Replace(change, `"change":`, `"action_reason":"replace_because_tainted","change":`, 1)
}

// gone is a replace of a resource of the module.
func gone(address, before string) string {
	return `{"address":"module.jobvm.` + strings.ReplaceAll(address, `"`, `\"`) + `","change":{"actions":["delete","create"],"before":` + before + `,"after":{}}}`
}

func planOf(changes ...string) string {
	return `{"resource_changes":[` + strings.Join(changes, ",") + `]}`
}

const ownProject = "acme-ci-123"

// The plan tells which install the state holds. jobvm install stops
// before the apply, also with --approve-apply, when the plan makes an
// install that the project has, or replaces the install of the state.
func TestInstallPlanOfOtherInstall(t *testing.T) {
	setVersion(t, "0.2.0")
	create := func(name string) string {
		return planOf(saChange("module.jobvm", `"create"`, "", "", ownProject, name))
	}
	for _, tc := range []struct {
		name, plan string
		exists     []string // the installs of the project
		want       []string // in the error; nil: the approval stop
	}{
		{"new", create("ci"), []string{"jobvm"}, nil},
		{"name exists", create("ci"), []string{"ci"}, []string{"already has an install with the name \"ci\"", "ci-controller", "does not have it", "--name", "--env", "--dir"}},
		// name = var.name in main.tf: the plan has the real name.
		{"name of an expression", create("jobvm"), []string{"jobvm"}, []string{"the name \"jobvm\""}},
		{"state of another install", planOf(saChange("module.jobvm", `"delete","create"`, ownProject, "jobvm", ownProject, "ci")), []string{"jobvm"},
			[]string{"is the state of the install \"jobvm\" in the project acme-ci-123", "destroys", "--dir"}},
		{"state of another project", planOf(saChange("module.jobvm", `"create","delete"`, "acme-prod-1", "jobvm", ownProject, "jobvm")), nil,
			[]string{"is the state of the install \"jobvm\" in the project acme-prod-1"}},
		{"module gone", planOf(saChange("module.jobvm", `"delete"`, ownProject, "jobvm", "", "")), []string{"jobvm"}, []string{"is the state of the install \"jobvm\""}},
		// A copied folder with another region: the service account stays.
		{"state of another region", planOf(serviceChange("europe-west4", "us-central1")), []string{"ci"}, []string{"is the state of the install \"ci\" in the project acme-ci-123 (europe-west4)", "destroys"}},
		{"service replaced in its region", planOf(serviceChange("us-central1", "us-central1")), []string{"ci"}, []string{"destroys"}},
		// A failed first apply leaves a tainted service: the next run goes on.
		{"tainted service", planOf(tainted(serviceChange("us-central1", "us-central1"))), []string{"ci"}, nil},
		{"tainted service, another region", planOf(tainted(serviceChange("europe-west4", "us-central1"))), []string{"ci"}, []string{"(europe-west4)"}},
		{"tainted account", planOf(tainted(saChange("module.jobvm", `"delete","create"`, ownProject, "ci", ownProject, "ci"))), []string{"ci"}, nil},
		// Resources with no identity and no data.
		{"parts of an upgrade", planOf(gone("google_compute_region_instance_template.runner[\"x64\"]", "{}"), gone("random_password.setup_token", "{}"), gone("time_offset.setup_token_expiry", "{}"),
			gone("google_bigquery_table.jobs_view", `{"view":[{"query":"select 1"}]}`), gone("google_cloud_run_v2_service.run[\"console\"]", `{"name":"ci-console"}`)), []string{"ci"}, nil},
		{"a bucket", planOf(gone("google_storage_bucket.cache[0]", "{}")), []string{"ci"}, []string{"module.jobvm.google_storage_bucket.cache[0]"}},
		{"a table with data", planOf(gone("google_bigquery_table.job_facts[0]", `{"view":[]}`)), []string{"ci"}, []string{"job_facts"}},
		// A new label of the module block with no moved block destroys the
		// install and creates it again. With a moved block, there is no delete.
		{"module renamed", planOf(saChange("module.jobvm", `"delete"`, ownProject, "ci", "", ""), saChange("module.ci", `"create"`, "", "", ownProject, "ci")), []string{"ci"}, []string{"is the state of the install \"ci\"", "destroys"}},
		{"module moved", planOf(`{"address":"module.ci.google_service_account.controller","previous_address":"module.jobvm.google_service_account.controller","change":{"actions":["no-op"]}}`), []string{"ci"}, nil},
		{"update", planOf(saChange("module.jobvm", `"update"`, ownProject, "ci", ownProject, "ci")), []string{"ci"}, nil},
		{"no change of the account", planOf(`{"address":"module.jobvm.google_storage_bucket.artifacts","change":{"actions":["update"]}}`), []string{"ci"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, r, _ := installFakes(t, "")
			r.showJSON = tc.plan
			dir := t.TempDir()
			// main.tf exists, so the check before main.tf does not run.
			if code, s, err := installWith(t, dir, "--name", "ci", "--env", "test"); code != exitApproval && tc.want == nil {
				t.Fatalf("run 1: %d %v\n%s", code, err, s)
			}
			for _, n := range tc.exists {
				f.get[secondSA+n+"-controller@"] = map[string]any{"email": n}
			}
			args := installArgs(dir, "--yes", "--json", "--name", "ci", "--env", "test")
			if tc.want == nil {
				if d, code, _, _ := runInstallJSON(t, args...); code != exitApproval {
					t.Errorf("exit %d, %s", code, d.Reason)
				}
				return
			}
			for range 2 {
				d, code, _, _ := runInstallJSON(t, append(args, "--approve-apply")...)
				if code != 2 || d.Step.ID != "plan" || d.ApproveCommand != "" || d.NextCommand != "" || !strings.Contains(d.Next, "for the user") {
					t.Fatalf("exit %d, %+v", code, d)
				}
				for _, w := range tc.want {
					if !strings.Contains(d.Reason, w) {
						t.Errorf("no %q in %s", w, d.Reason)
					}
				}
			}
			if r.count("tofu apply") != 0 {
				t.Errorf("applied: %v", r.calls)
			}
			for _, n := range []string{planSumFile, "tfplan"} {
				if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
					t.Errorf("%s stays", n)
				}
			}
		})
	}
}

// When the CLI cannot read the service account, it does not know if the
// name is free. It stops before the apply.
func TestInstallPlanNameNotKnown(t *testing.T) {
	setVersion(t, "0.2.0")
	f, r, _ := installFakes(t, "")
	f.get[secondSA] = &gcpdoctor.HTTPError{Code: 403, Msg: "Permission 'iam.serviceAccounts.get' denied"}
	dir := shownPlan(t, t.TempDir())
	code, s, err := installWith(t, dir, "--approve-apply")
	if code != 1 || err != nil || r.count("tofu apply") != 0 {
		t.Fatalf("%d %v\n%s", code, err, s)
	}
	for _, w := range []string{"cannot check", "\"jobvm\"", "403", "iam.serviceAccounts.get"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
}

// checkPlanOwner and pre.gcp.installs know an install by its controller
// service account: the address, the ID and the display name in main.tf.
func TestControllerAccountOfModule(t *testing.T) {
	needSourceRepo(t)
	main := mustRead(t, filepath.Join(moduleDir, "main.tf"))
	for _, want := range []string{`resource "google_service_account" "controller" {
  project      = var.project_id
  account_id   = "${var.name}-controller"
  display_name = "JobVM controller"
}`, `resource "google_cloud_run_v2_service" "run" {
  for_each            = local.run_services
  project             = var.project_id
  name                = each.value.name
  location            = var.region
`} {
		if !strings.Contains(main, want) {
			t.Errorf("terraform/main.tf has no text\n%s", want)
		}
	}
}
