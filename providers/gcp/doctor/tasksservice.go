// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.tasks-service: the tasks service of Terraform tasks_service
// (the design notes). Only an install with
// JOBVM_TASKS_URL on the controller has this check. All calls are
// read-only, and the result has no env value except URLs, the role and
// the image.
//
// FAIL: the service is missing or not ready, it runs another image than
// the controller, it has no JOBVM_ROLE=tasks, JOBVM_TASKS_URL is not its
// URL, it does not accept the controller URL as the OIDC audience, or
// the controller service account cannot call it. WARN: Cloud Run does
// not check the tokens (invoker IAM check off), another member can call
// it, or the janitor schedule calls another URL.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// TasksServiceName is the Cloud Run service of the tasks.
func (f *Facts) TasksServiceName() string { return f.Name + "-tasks" }

// TasksURL is the URL of the task requests: JOBVM_TASKS_URL, or the
// controller URL without the tasks service.
func (f *Facts) TasksURL() string {
	if u := f.Get("JOBVM_TASKS_URL", ""); u != "" {
		return strings.TrimRight(u, "/")
	}
	return f.ControllerURL()
}

// tasksRunService is the part of the tasks service that the check reads.
type tasksRunService struct {
	Service
	Ingress            string   `json:"ingress"`
	InvokerIAMDisabled bool     `json:"invokerIamDisabled"`
	CustomAudiences    []string `json:"customAudiences"`
}

func (c *Checker) tasksService(ctx context.Context) provider.Result {
	f := c.F
	name := f.TasksServiceName()
	want := f.TasksURL()
	var s tasksRunService
	err := c.API.Get(ctx, fmt.Sprintf("%sprojects/%s/locations/%s/services/%s", runAPI, f.Project, f.Region, name), &s)
	if err != nil {
		if IsNotFound(err) {
			return fail("terraform apply with tasks_service = true, or set tasks_service = false",
				"service %s not found, but the controller sends the tasks to %s; Cloud Tasks retries them and the jobs wait", name, want)
		}
		return c.apiErr("get service "+name, err)
	}
	r := pass("%s ready, %s; the tasks go to it", name, lastPart(s.LatestReadyRevision))
	bad := func(st provider.Status, fix, detail string) {
		r.Status = core.Worse(r.Status, st)
		r.Details = append(r.Details, detail)
		r.Items = append(r.Items, core.FactItem(core.SeverityOf(st), detail))
		r.Steps = core.AddStep(r.Steps, fix)
		if r.Fix == "" {
			r.Fix = fix
		}
	}
	if s.TerminalCondition.State != "CONDITION_SUCCEEDED" {
		bad(provider.Fail, "see: gcloud run services describe "+name, "service not ready: "+core.Trunc(s.TerminalCondition.Message, 100))
	}
	if !slices.Contains(s.URLs, want) && strings.TrimRight(s.URI, "/") != want {
		bad(provider.Fail, "terraform apply: JOBVM_TASKS_URL must be the URL of "+name, "JOBVM_TASKS_URL is not a URL of "+name+": "+want)
	}
	if f.Service != nil && len(f.Service.Template.Containers) > 0 && len(s.Template.Containers) > 0 {
		ci, ti := f.Service.Template.Containers[0].Image, s.Template.Containers[0].Image
		if ci != ti {
			bad(provider.Fail, "terraform apply: the two services must run one image",
				fmt.Sprintf("image %s, the controller runs %s", lastPart(ti), lastPart(ci)))
		}
	}
	if role, _ := s.plainEnv("JOBVM_ROLE"); role != "tasks" {
		bad(provider.Fail, "terraform apply: the module sets JOBVM_ROLE=tasks", fmt.Sprintf("JOBVM_ROLE is %q, want \"tasks\": the service also serves the webhook paths", role))
	}
	if aud := f.ControllerURL(); aud != "" && !slices.Contains(s.CustomAudiences, aud) {
		bad(provider.Fail, "terraform apply: the module sets custom_audiences",
			"custom audiences do not have the controller URL "+aud+": Cloud Run refuses the task tokens (HTTP 401)")
	}
	if s.InvokerIAMDisabled {
		bad(provider.Warn, "terraform apply: the module turns on the invoker IAM check",
			"the invoker IAM check is off: only the controller checks the task tokens")
	} else {
		var p policy
		err := c.API.Post(ctx, fmt.Sprintf("%sprojects/%s/locations/%s/services/%s:getIamPolicy", runAPI, f.Project, f.Region, name), map[string]any{}, &p)
		switch {
		case err != nil && IsDenied(err):
			r.Details = append(r.Details, "invoker grants: no permission to read")
		case err != nil:
			bad(provider.Warn, fixRead, "invoker grants: "+core.Trunc(err.Error(), 100))
		default:
			sa := "serviceAccount:" + f.ControllerSA()
			if !slices.Contains(p.roles(sa), "roles/run.invoker") {
				bad(provider.Fail, "terraform apply: the module grants roles/run.invoker to the controller service account",
					f.ControllerSA()+" has no roles/run.invoker on "+name+": Cloud Run refuses the tasks (HTTP 403)")
			}
			var others []string
			for _, b := range p.Bindings {
				if b.Role != "roles/run.invoker" {
					continue
				}
				for _, m := range b.Members {
					if m != sa {
						others = append(others, m)
					}
				}
			}
			if len(others) > 0 {
				slices.Sort(others)
				st := provider.Warn
				if slices.Contains(others, "allUsers") || slices.Contains(others, "allAuthenticatedUsers") {
					st = provider.Fail
				}
				bad(st, "remove the other roles/run.invoker members of "+name, "other members can call "+name+": "+strings.Join(others, " "))
			}
		}
	}
	if s.Ingress != "" {
		r.Details = append(r.Details, "ingress "+strings.TrimPrefix(s.Ingress, "INGRESS_TRAFFIC_"))
	}
	// The janitor schedule: the lost VM check and the canary jobs use the
	// same URL in the module.
	var job struct {
		HTTPTarget struct {
			URI string `json:"uri"`
		} `json:"httpTarget"`
	}
	jn := f.Name + "-janitor"
	if err := c.API.Get(ctx, fmt.Sprintf("%sprojects/%s/locations/%s/jobs/%s", schedulerAPI, f.Project, f.Region, jn), &job); err == nil &&
		job.HTTPTarget.URI != "" && job.HTTPTarget.URI != want+"/tasks/janitor" {
		bad(provider.Warn, "terraform apply: the module points the Scheduler jobs to the tasks service",
			jn+" calls "+job.HTTPTarget.URI+", not the tasks service")
	}
	return r
}
