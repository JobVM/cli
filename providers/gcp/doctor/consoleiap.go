// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.console-iap: the IAP console service of Terraform console_iap_members
// (the design notes). Only an install with
// JOBVM_CONSOLE_IAP_URL on the controller has this check. All calls are
// read-only, and the result has no secret value.
//
// FAIL: the service is missing or not ready, it runs another image than
// the controller, it has no JOBVM_ROLE=console (or the controller service
// has JOBVM_ROLE=console), JOBVM_CONSOLE_IAP_URL is not its URL,
// iapEnabled is false, the invoker IAM check is off, the IAP service agent
// has no roles/run.invoker on it, or allUsers / allAuthenticatedUsers can
// invoke it or pass IAP. WARN: another member has roles/run.invoker on it,
// or IAP has no roles/iap.httpsResourceAccessor member.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

const iapAPI = "https://iap.googleapis.com/v1/"

// ConsoleServiceName is the Cloud Run service of the IAP console.
func (f *Facts) ConsoleServiceName() string { return f.Name + "-console" }

// ConsoleIAPURL is the base URL of the IAP console service
// (JOBVM_CONSOLE_IAP_URL), or "" without console_iap_members.
func (f *Facts) ConsoleIAPURL() string {
	return strings.TrimRight(f.Get("JOBVM_CONSOLE_IAP_URL", ""), "/")
}

// consoleRunService is the part of the IAP console service that the check reads.
type consoleRunService struct {
	Service
	Ingress            string `json:"ingress"`
	InvokerIAMDisabled bool   `json:"invokerIamDisabled"`
	IAPEnabled         bool   `json:"iapEnabled"`
}

// isIAPServiceAgent tells if m is a Google-managed IAP service agent:
// serviceAccount:service-NUMBER@gcp-sa-iap.iam.gserviceaccount.com.
func isIAPServiceAgent(m string) bool {
	num, ok := strings.CutPrefix(m, "serviceAccount:service-")
	if !ok {
		return false
	}
	num, ok = strings.CutSuffix(num, "@gcp-sa-iap.iam.gserviceaccount.com")
	if !ok || num == "" {
		return false
	}
	for i := 0; i < len(num); i++ {
		if num[i] < '0' || num[i] > '9' {
			return false
		}
	}
	return true
}

func (c *Checker) consoleIAP(ctx context.Context) provider.Result {
	f := c.F
	name := f.ConsoleServiceName()
	want := f.ConsoleIAPURL()
	var s consoleRunService
	err := c.API.Get(ctx, fmt.Sprintf("%sprojects/%s/locations/%s/services/%s", runAPI, f.Project, f.Region, name), &s)
	if err != nil {
		if IsNotFound(err) {
			return fail("terraform apply with console_iap_members, or set console_iap_members = []",
				"service %s not found, but JOBVM_CONSOLE_IAP_URL is %s", name, want)
		}
		return c.apiErr("get service "+name, err)
	}
	r := pass("%s ready, %s; IAP on", name, lastPart(s.LatestReadyRevision))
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
	if want != "" && !slices.Contains(s.URLs, want) && strings.TrimRight(s.URI, "/") != want {
		bad(provider.Fail, "terraform apply: JOBVM_CONSOLE_IAP_URL must be the URL of "+name, "JOBVM_CONSOLE_IAP_URL is not a URL of "+name+": "+want)
	}
	if f.Service != nil && len(f.Service.Template.Containers) > 0 && len(s.Template.Containers) > 0 {
		ci, ti := f.Service.Template.Containers[0].Image, s.Template.Containers[0].Image
		if ci != ti {
			bad(provider.Fail, "terraform apply: the two services must run one image",
				fmt.Sprintf("image %s, the controller runs %s", lastPart(ti), lastPart(ci)))
		}
	}
	if role, _ := s.plainEnv("JOBVM_ROLE"); role != "console" {
		bad(provider.Fail, "terraform apply: the module sets JOBVM_ROLE=console",
			fmt.Sprintf("JOBVM_ROLE is %q, want \"console\": the service does not trust IAP or also serves the webhook paths", role))
	}
	if f.Service != nil {
		if role, _ := f.Service.plainEnv("JOBVM_ROLE"); role == "console" {
			bad(provider.Fail, "remove JOBVM_ROLE=console from "+f.ServiceName(),
				f.ServiceName()+" has JOBVM_ROLE=console: it trusts X-Goog-Authenticated-User-Email without IAP")
		}
	}
	if !s.IAPEnabled {
		bad(provider.Fail, "terraform apply: the module sets iap_enabled = true on "+name,
			"iapEnabled is false on "+name+": the service trusts X-Goog-Authenticated-User-Email, so IAP must be on")
	}
	if s.InvokerIAMDisabled {
		bad(provider.Fail, "terraform apply: the module turns on the invoker IAM check on "+name,
			"the invoker IAM check is off on "+name+": a caller can bypass IAP and forge X-Goog-Authenticated-User-Email")
	} else {
		var p policy
		err := c.API.Post(ctx, fmt.Sprintf("%sprojects/%s/locations/%s/services/%s:getIamPolicy", runAPI, f.Project, f.Region, name), map[string]any{}, &p)
		switch {
		case err != nil && IsDenied(err):
			r.Details = append(r.Details, "invoker grants: no permission to read")
		case err != nil:
			bad(provider.Warn, fixRead, "invoker grants: "+core.Trunc(err.Error(), 100))
		default:
			hasIAP := false
			var others []string
			for _, b := range p.Bindings {
				if b.Role != "roles/run.invoker" {
					continue
				}
				for _, m := range b.Members {
					if isIAPServiceAgent(m) {
						hasIAP = true
					} else {
						others = append(others, m)
					}
				}
			}
			if !hasIAP {
				bad(provider.Fail, "terraform apply: the module grants roles/run.invoker to the IAP service agent",
					"the IAP service agent has no roles/run.invoker on "+name+": IAP cannot reach the service (HTTP 403)")
			}
			if len(others) > 0 {
				slices.Sort(others)
				st := provider.Warn
				if slices.Contains(others, "allUsers") || slices.Contains(others, "allAuthenticatedUsers") {
					st = provider.Fail
				}
				bad(st, "remove the other roles/run.invoker members of "+name,
					"other members can call "+name+" without IAP: "+strings.Join(others, " "))
			}
		}
	}
	var ip policy
	err = c.API.Post(ctx, fmt.Sprintf("%sprojects/%s/iap_web/cloud_run-%s/services/%s:getIamPolicy", iapAPI, f.Project, f.Region, name), map[string]any{}, &ip)
	switch {
	case err != nil && IsDenied(err):
		r.Details = append(r.Details, "IAP members: no permission to read (iap.webServices.getIamPolicy)")
	case err != nil:
		bad(provider.Warn, fixRead, "IAP members: "+core.Trunc(err.Error(), 100))
	default:
		var members []string
		for _, b := range ip.Bindings {
			if b.Role == "roles/iap.httpsResourceAccessor" {
				members = append(members, b.Members...)
			}
		}
		switch {
		case slices.Contains(members, "allUsers") || slices.Contains(members, "allAuthenticatedUsers"):
			bad(provider.Fail, "remove allUsers and allAuthenticatedUsers from roles/iap.httpsResourceAccessor on "+name,
				name+" grants IAP access to allUsers or allAuthenticatedUsers: any Google account can open the console")
		case len(members) == 0:
			bad(provider.Warn, "set console_iap_members in Terraform and apply",
				"no roles/iap.httpsResourceAccessor member on "+name+": IAP refuses every login")
		default:
			r.Details = append(r.Details, fmt.Sprintf("IAP accessors: %d member(s)", len(members)))
		}
	}
	if s.Ingress != "" {
		r.Details = append(r.Details, "ingress "+strings.TrimPrefix(s.Ingress, "INGRESS_TRAFFIC_"))
	}
	return r
}
