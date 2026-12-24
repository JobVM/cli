// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.controller-startup: the startup probe and the warm instances of the
// controller service (Terraform controller_startup_probe and
// controller_min_instances; docs/architecture.md, "Startup probe").
//
// The check reads the Cloud Run service of the discovery (no new API
// read) and sends one GET /healthz/startup to the controller URL.
//
// PASS: the image answers /healthz/startup. FAIL: the service has the
// startup probe, and the image answers 404 (an image built before the
// route: a new revision does not start). WARN: no probe and a 404 (the
// next apply with the default controller_startup_probe = true does not
// start), or another answer. The warm instances give a details line
// with their idle cost; they never change the status.

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"net/http"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/provider"
)

// startupPath is the route of the startup probe (internal/warmup.Path).
const startupPath = "/healthz/startup"

// warmInstanceUSD is the idle cost of one warm controller instance in a
// month: 1 vCPU, 512 MiB, us-central1 list price, before the free tier
// (docs/cost.md).
const warmInstanceUSD = 9.86

// fixStartupOldImage is the fix for an image without /healthz/startup.
const fixStartupOldImage = "build and deploy the controller image of the same release as the module, or set controller_startup_probe = false and terraform apply"

func (c *Checker) controllerStartup(ctx context.Context) provider.Result {
	s := c.F.Service
	if s == nil {
		return skip("controller service unknown")
	}
	probe := ""
	if len(s.Template.Containers) > 0 {
		if p := s.Template.Containers[0].StartupProbe; p != nil && p.HTTPGet != nil {
			probe = p.HTTPGet.Path
			if probe == "" {
				probe = "/"
			}
		}
	}
	var details []string
	if probe != "" {
		details = append(details, "startup probe: HTTP GET "+probe)
	} else {
		details = append(details, "startup probe: none (the TCP probe of Cloud Run): a new instance can get requests before its warm-up (controller_startup_probe = false, or a module before 2026-11-28)")
	}
	if n := s.Template.Scaling.MinInstanceCount; n > 0 {
		details = append(details, fmt.Sprintf(docsurl.Links("controller_min_instances = %d: about %.2f USD a month at the idle rate (%.2f USD for each warm instance; docs/cost.md)"),
			n, float64(n)*warmInstanceUSD, warmInstanceUSD))
	} else {
		details = append(details, "controller_min_instances = 0: no warm instance; the first request after an idle time waits for a cold start")
	}
	u := c.F.ControllerURL()
	if u == "" {
		r := skip("controller URL unknown")
		r.Details = details
		return r
	}
	code, err := getCode(ctx, c.HTTP, strings.TrimRight(u, "/")+startupPath)
	var r provider.Result
	switch {
	case err != nil:
		r = warn("run gcloud run services describe NAME-controller --project PROJECT --region REGION and check the ingress setting", "GET %s: %v", startupPath, core.Trunc(err.Error(), 80))
	case code == http.StatusOK:
		r = pass("GET %s: HTTP 200 (the warm-up is done)", startupPath)
	case code == http.StatusNotFound && probe == startupPath:
		r = fail(fixStartupOldImage, "the service has the startup probe %s, but the image answers HTTP 404: a revision of this image does not start", startupPath)
	case code == http.StatusNotFound:
		r = warn(fixStartupOldImage, "the image answers HTTP 404 on %s (an image built before the route): the next terraform apply with controller_startup_probe = true (the default) gives a revision that does not start", startupPath)
	case code == http.StatusServiceUnavailable:
		r = warn("run jobvm doctor again in one minute; or run gcloud run services logs read NAME-controller --project PROJECT --region REGION and look for warmup", "GET %s: HTTP 503: the warm-up of this instance is not done", startupPath)
	default:
		r = warn("run gcloud run services logs read NAME-controller --project PROJECT --region REGION", "GET %s: HTTP %d", startupPath, code)
	}
	r.Details = append(details, r.Details...)
	return r
}

// getCode sends one GET and returns the HTTP status code.
func getCode(ctx context.Context, hc *http.Client, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	progress.Say(ctx, "asks the controller")
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}
