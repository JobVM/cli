// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.serverless-scaling: the maximum instances of the serverless Cloud
// Run services (serverless_mode = "service"). Only an install with
// service targets in JOBVM_SERVERLESS_SHAPES has this check. All calls
// are read-only (one get call for each service). The result has the
// service names and the instance counts only.
//
// A burst test on a test install (2026-11-29, bug 36): each service had
// a service-level maximum of 20 (1 vCPU) or 10 (2 vCPU), next to a
// template maximum of 50. The service-level value limits all revisions
// together, so at most 20 jobs ran at the same time. The module did not
// set the service-level value: Cloud Run set it, and the google provider
// sent it back with each update (the block is "default from API"). Now
// the module sets it to serverless_max_instances (google provider 7.0 or
// later).
//
// WARN: the service-level maximum of a service is lower than its
// template maximum, or the service-level minimum is above 0 while the
// pre-scale is off (serverless_prescale; only the pre-scale sets it).
// One service can have the two WARNs. The fix of a minimum has one
// gcloud command for each such service, with the project and the region
// of its target. FAIL: a service is missing. The check does not read
// the Cloud Run CPU quota of the region (docs/quotas.md).

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// serverlessServices returns the Cloud Run service targets of
// JOBVM_SERVERLESS_SHAPES (projects/P/locations/R/services/S), with the
// vCPU count of each. A job target or a bad value gives none.
func (f *Facts) serverlessServices() []provider.ServerlessShape {
	v := f.Get("JOBVM_SERVERLESS_SHAPES", "")
	if v == "" {
		return nil
	}
	var shapes []provider.ServerlessShape
	if json.Unmarshal([]byte(v), &shapes) != nil {
		return nil
	}
	var out []provider.ServerlessShape
	for _, s := range shapes {
		if strings.Contains(s.Target, "/services/") && strings.HasPrefix(s.Target, "projects/") {
			out = append(out, s)
		}
	}
	return out
}

// runScaling is the part of a Cloud Run service that the check reads.
type runScaling struct {
	Scaling struct {
		MinInstanceCount int `json:"minInstanceCount"`
		MaxInstanceCount int `json:"maxInstanceCount"`
	} `json:"scaling"`
	Template struct {
		Scaling struct {
			MaxInstanceCount int `json:"maxInstanceCount"`
		} `json:"scaling"`
	} `json:"template"`
}

var serverlessScalingFix = docsurl.Links("tofu apply (or terraform apply) with this module version: it sets the service-level maximum to serverless_max_instances (google provider 7.0 or later). " +
	"When Cloud Run keeps the lower value, ask for more Cloud Run CPU quota in the region (docs/quotas.md)")

func (c *Checker) serverlessScaling(ctx context.Context) provider.Result {
	shapes := c.F.serverlessServices()
	r := pass("%d serverless services; the service-level maximum is not below the template maximum", len(shapes))
	bad := func(st provider.Status, detail string) {
		r.Status = core.Worse(r.Status, st)
		r.Details = append(r.Details, detail)
		r.Items = append(r.Items, core.FactItem(core.SeverityOf(st), detail))
	}
	low, missing := 0, 0
	// warm has one gcloud command for each service with a minimum above 0.
	var warm []string
	// The pre-scale (serverless_prescale) owns the service-level minimum.
	prescale := c.F.Get("JOBVM_SERVERLESS_PRESCALE", "false") == "true"
	for _, sh := range shapes {
		name := lastPart(sh.Target)
		var s runScaling
		if err := c.API.Get(ctx, runAPI+sh.Target, &s); err != nil {
			if IsNotFound(err) {
				missing++
				bad(provider.Fail, "service "+name+" not found: the serverless jobs of this shape get no runner")
				continue
			}
			return c.apiErr("get service "+name, err)
		}
		svc, tpl := s.Scaling.MaxInstanceCount, s.Template.Scaling.MaxInstanceCount
		line := fmt.Sprintf("%s: service-level maximum %s, template maximum %s, %d vCPU", name, maxText(svc), maxText(tpl), sh.CPU)
		var issues []string
		if floor := s.Scaling.MinInstanceCount; floor > 0 {
			line += fmt.Sprintf(", service-level minimum %d", floor)
			if !prescale {
				// The pre-scale is off, so nothing sets the value back
				// (for example after serverless_prescale went to false
				// during a burst). Each idle instance costs money.
				warm = append(warm, minZeroCommand(sh.Target))
				issues = append(issues, "warm instances cost money while idle, and serverless_prescale is off")
			}
		}
		if svc > 0 && tpl > 0 && svc < tpl {
			low++
			issues = append(issues, fmt.Sprintf("at most %d jobs of this shape run at the same time, not %d", svc, tpl))
		}
		if len(issues) == 0 {
			r.Details = append(r.Details, line)
			continue
		}
		bad(provider.Warn, line+": "+strings.Join(issues, "; "))
	}
	// The fix has a part for each kind of problem, the worst first.
	var fix []string
	if missing > 0 {
		fix = append(fix, "terraform apply: the module makes one service for each image and shape")
	}
	if low > 0 {
		fix = append(fix, serverlessScalingFix)
	}
	if len(warm) > 0 {
		fix = append(fix, strings.Join(warm, "; ")+
			" (the module does not set the service-level minimum; use serverless_min_instances for warm instances)")
	}
	r.Fix = strings.Join(fix, ". Then: ")
	switch {
	case missing > 0:
		r.Reason = fmt.Sprintf("%d of %d serverless services not found", missing, len(shapes))
	case low > 0:
		r.Reason = fmt.Sprintf("%d of %d serverless services have a service-level maximum below the template maximum", low, len(shapes))
	case len(warm) > 0:
		r.Reason = fmt.Sprintf("%d of %d serverless services have a service-level minimum above 0, and serverless_prescale is off", len(warm), len(shapes))
	}
	return r
}

// minZeroCommand is the gcloud command that sets the service-level
// minimum of the service target (projects/P/locations/R/services/S) to 0.
// The project and the region come from the target.
func minZeroCommand(target string) string {
	p := strings.Split(target, "/")
	if len(p) != 6 || p[0] != "projects" || p[2] != "locations" || p[4] != "services" {
		return "gcloud run services update " + lastPart(target) + " --region REGION --min 0"
	}
	return fmt.Sprintf("gcloud run services update %s --project %s --region %s --min 0", p[5], p[1], p[3])
}

// maxText is a maximum instance count; 0 is "not set".
func maxText(n int) string {
	if n <= 0 {
		return "not set"
	}
	return fmt.Sprint(n)
}
