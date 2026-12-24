// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The plan check of jobvm install: it keeps the apply away from an
// install. The plan shows what the Terraform state holds, also when
// main.tf or the state is a copy of another install.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// errRefused is a stop that the same command always gives again. next is
// the step for a person: the JSON has no next_command.
type errRefused struct{ msg, next string }

func (e errRefused) Error() string { return "refused: " + e.msg }

func refuse(next, format string, a ...any) error {
	return errRefused{fmt.Sprintf(format, a...), next}
}

// isRefused gives the next step of an errRefused.
func isRefused(err error) (next string, ok bool) {
	var r errRefused
	ok = errors.As(err, &r)
	return r.next, ok
}

// nextOtherName is the next step when the name of the install is in use.
const nextOtherName = "for the user: decide between a second install and a change of the existing install. For a second install, choose a new --name, --env and --dir. For the existing install, use its own folder. Do not run the same command again"

// tfChange is a change of a resource in a plan, with its values.
type tfChange struct {
	Address, Type, Reason string
	Name                  string // the name in the module, for example "controller"
	Actions               []string
	Before, After         map[string]any
}

var reTFType = regexp.MustCompile(`(?:^|\.)(google_[a-z0-9_]+)\.([^.\[]+)(?:\[.*\])?$`)

func newTFChange(address, reason string, actions []string, before, after any) tfChange {
	c := tfChange{Address: address, Reason: reason, Actions: actions}
	if m := reTFType.FindStringSubmatch(address); m != nil {
		c.Type, c.Name = m[1], m[2]
	}
	c.Before, _ = before.(map[string]any)
	c.After, _ = after.(map[string]any)
	return c
}

// protectedTypes are the resources that hold the identity or the data of
// an install. jobvm install never deletes one. An upgrade replaces other
// resources only: instance templates, secret versions, random_password,
// time_offset and time_sleep (TestFullModulePlans).
//
// The value tells if the resource can hold data. Then the repair of a
// tainted one needs a plan that makes the controller, see checkPlanOwner.
var protectedTypes = map[string]bool{
	"google_service_account":               false, // protectedNames
	"google_cloud_run_v2_service":          false, // the controller only, see protected
	"google_compute_network":               false,
	"google_storage_bucket":                true,
	"google_bigquery_dataset":              true,
	"google_bigquery_table":                true, // not a view
	"google_secret_manager_secret":         true, // not generatedSecrets
	"google_kms_key_ring":                  true,
	"google_kms_crypto_key":                true,
	"google_logging_project_bucket_config": true,
	"google_cloud_tasks_queue":             true, // protectedNames; the tasks are the data
}

// protectedNames are the protected resources of a type that also has
// others. The other service accounts and the serverless queues belong to
// parts that hold no data, and a setting turns these parts off.
var protectedNames = map[string][]string{
	"google_service_account":   {"controller", "runner"},
	"google_cloud_tasks_queue": {"launch", "launch_shard", "completion"},
}

// generatedSecrets hold a value that Terraform makes again.
var generatedSecrets = []string{"console_token", "serverless_seal"}

// protected tells if the plan deletes a resource that jobvm install must
// keep.
func (c tfChange) protected() bool {
	if _, ok := protectedTypes[c.Type]; !ok || !slices.Contains(c.Actions, "delete") {
		return false
	}
	if names, ok := protectedNames[c.Type]; ok && !slices.Contains(names, c.Name) {
		return false
	}
	switch c.Type {
	case "google_cloud_run_v2_service":
		// The other services (tasks, console, listener, serverless
		// runners) hold no data, and a setting turns them off.
		if name := tfStr(c.Before, "name"); name != "" && !strings.HasSuffix(name, "-controller") {
			return false
		}
	case "google_secret_manager_secret":
		return !slices.Contains(generatedSecrets, c.Name)
	case "google_bigquery_table":
		for _, k := range []string{"view", "materialized_view"} {
			if l, _ := c.Before[k].([]any); len(l) > 0 {
				return false
			}
		}
	}
	return true
}

// computedValue is the value that the provider computes for a type: the
// plan of a replace does not show it.
var computedValue = map[string]string{
	"google_service_account":               "name",
	"google_secret_manager_secret":         "name",
	"google_logging_project_bucket_config": "name",
	"google_bigquery_table":                "location",
}

// repair tells if the change replaces a tainted resource with the same
// resource. A failed create leaves a tainted resource, and the next run
// must go on.
func (c tfChange) repair() bool {
	if c.Reason != "replace_because_tainted" || c.Before == nil || c.After == nil {
		return false
	}
	for _, k := range []string{"project", "name", "account_id", "location", "dataset_id", "table_id", "secret_id", "bucket_id", "key_ring"} {
		b, a := c.Before[k], c.After[k]
		if a == nil && k == computedValue[c.Type] {
			continue
		}
		if a != b {
			return false
		}
	}
	return true
}

// module is the module address of the resource. "": the root module.
func (c tfChange) module() string {
	return reTFType.ReplaceAllString(c.Address, "")
}

// makesController tells if the plan creates or repairs the controller
// service of the module. Then no controller of this state runs yet, and
// its other resources hold no data.
func (p planSummary) makesController(module string) bool {
	return slices.ContainsFunc(p.Changes, func(c tfChange) bool {
		return c.module() == module && strings.HasSuffix(c.Address, `google_cloud_run_v2_service.run["controller"]`) &&
			slices.Contains(c.Actions, "create") && (!slices.Contains(c.Actions, "delete") || c.repair())
	})
}

func tfStr(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// controllerAccount tells if the change is of the service account of the
// controller (terraform/main.tf).
func (c tfChange) controllerAccount() bool {
	return c.Address == "google_service_account.controller" || strings.HasSuffix(c.Address, ".google_service_account.controller")
}

// installOf names the install of the values of a controller service
// account or controller service. "": other values.
func installOf(m map[string]any) string {
	id := tfStr(m, "account_id")
	if id == "" {
		id = tfStr(m, "name")
	}
	name, ok := strings.CutSuffix(id, "-controller")
	if !ok || tfStr(m, "project") == "" {
		return ""
	}
	s := fmt.Sprintf("the install %q in the project %s", name, tfStr(m, "project"))
	if r := tfStr(m, "location"); r != "" {
		s += " (" + r + ")"
	}
	return s
}

// envChange is the caution for a changed env of an existing controller.
// "": the env stays.
func (c tfChange) envChange() string {
	if c.Type != "google_cloud_run_v2_service" || !slices.Contains(c.Actions, "update") || !strings.HasSuffix(tfStr(c.Before, "name"), "-controller") {
		return ""
	}
	before, ok1 := controllerEnv(c.Before)
	after, ok2 := controllerEnv(c.After)
	if !ok1 || !ok2 || before == after {
		return ""
	}
	return fmt.Sprintf("%s: the env of %s changes from %q to %q (jobs with env=%s in runs-on no longer start on it; for a second install, use a new folder, name and env)",
		c.Address, installOf(c.Before), before, after, before)
}

// controllerEnv reads JOBVM_ENV from the values of a Cloud Run service.
// ok is false when the values have no container.
func controllerEnv(m map[string]any) (env string, ok bool) {
	list := func(v any) []any { l, _ := v.([]any); return l }
	for _, t := range list(m["template"]) {
		tm, _ := t.(map[string]any)
		for _, ct := range list(tm["containers"]) {
			ok = true
			cm, _ := ct.(map[string]any)
			for _, e := range list(cm["env"]) {
				if em, _ := e.(map[string]any); tfStr(em, "name") == "JOBVM_ENV" && tfStr(em, "value") != "" {
					return tfStr(em, "value"), true
				}
			}
		}
	}
	return defaultEnvName, ok
}

// byHand tells how to apply a plan that jobvm install refuses.
func (o *initOpts) byHand() string {
	c := o.IaC + " -chdir=" + core.ShellQuote(o.Dir)
	return "run " + c + " plan, read each line, then run " + c + " apply"
}

// checkPlanOwner refuses a plan that deletes the identity or the data of
// an install, and a plan that creates an install that the project has.
//
// A delete is a delete, also when the plan creates the same resource at
// another address. A true move (a moved block) has no delete. The repair
// of a tainted resource can go on. When the resource can hold data, it can
// go on only before the first controller runs.
func (o *initOpts) checkPlanOwner(ctx context.Context, api gcpdoctor.API, p planSummary) error {
	var lost, tainted []string
	owner := ""
	for _, c := range p.Changes {
		if !c.protected() {
			continue
		}
		if c.repair() {
			if protectedTypes[c.Type] && !p.makesController(c.module()) {
				tainted = append(tainted, c.Address)
			}
			continue
		}
		lost = append(lost, c.Address)
		if in := installOf(c.Before); in != "" && (owner == "" || len(in) > len(owner)) {
			owner = in // the text with the region, when there is one
		}
	}
	if n := len(lost); n > 0 {
		slices.Sort(lost)
		list := strings.Join(lost[:min(n, 5)], ", ")
		if n > 5 {
			list += fmt.Sprintf(" and %d more", n-5)
		}
		if owner == "" {
			owner = "an install"
		}
		return refuse("for the user: decide what this folder is for. For a second install, start with a new, empty --dir and a new --name and --env; copy no state and no backend block. "+
			"To change this install on purpose (another name, region or project, or a part that you turn off), jobvm install does not do it: "+o.byHand()+". A new label of the module block needs a moved block. Do not run the same command again",
			"the Terraform state of %s is the state of %s, and this plan destroys %d of its resources that hold its identity or its data: %s. For a second install, use a new --dir, --name and --env, and copy no state. To change this install on purpose, %s",
			o.Dir, owner, n, list, o.byHand())
	}
	if len(tainted) > 0 {
		slices.Sort(tainted)
		cmd := o.IaC + " -chdir=" + core.ShellQuote(o.Dir) + " untaint "
		var cmds []string
		for _, a := range tainted {
			cmds = append(cmds, cmd+core.ShellQuote(a))
		}
		return refuse("for the user: keep the data. Run "+strings.Join(cmds, " && ")+", then run jobvm install again. To replace the resources and lose their data, "+o.byHand(),
			"the Terraform state of %s has tainted resources that can hold data, and this plan deletes them and makes them again: %s. The plan does not create the controller, so this is not the repair of a failed first apply. To keep the data, run %sADDRESS for each one",
			o.Dir, strings.Join(tainted, ", "), cmd)
	}
	for _, c := range p.Changes {
		if !c.controllerAccount() || !slices.Contains(c.Actions, "create") || slices.Contains(c.Actions, "delete") {
			continue
		}
		project := tfStr(c.After, "project")
		name, ok := strings.CutSuffix(tfStr(c.After, "account_id"), "-controller")
		if !ok || project == "" {
			return refuse("for the user: set name and project_id in main.tf to values that Terraform knows before the apply, for example a text or a variable with a value",
				"the plan does not show the name or the project of the new install (%s), so jobvm install cannot check that the name is free", c.Address)
		}
		exists, err := installExists(ctx, api, project, name)
		if err != nil {
			return errStop{fmt.Sprintf("cannot check if the project %s already has an install with the name %q (%s). The account needs iam.serviceAccounts.get on the project, for example roles/iam.serviceAccountViewer", project, name, core.Trunc(err.Error(), 120))}
		}
		if exists {
			return refuse(nextOtherName, "project %s already has an install with the name %q (the service account %s-controller exists), and the Terraform state of %s does not have it. For a second install, give another --name, --env and --dir. To change the existing install, use its folder or its state bucket", project, name, name, o.Dir)
		}
	}
	return nil
}
