// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The APIs of a new install, and the API enabler of "jobvm init".
// TestInitAPIsMatchModule derives the lists from terraform/: each service
// name in the module is in InitAPIs or in OptionalAPIs.

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/pages"
)

// InitAPIs are the APIs that "jobvm init" turns on in a new project: the
// bootstrap APIs, the APIs that the module turns on with its defaults,
// and the Cloud Billing API for the preflight billing check. With these
// on before the apply, the preflight can read the quotas and the
// billing, and the controller image push works (Artifact Registry).
var InitAPIs = []string{
	// Bootstrap: Terraform and the preflight need them first.
	"serviceusage.googleapis.com",
	"cloudresourcemanager.googleapis.com",
	// The module, main.tf (RequiredAPIs).
	"compute.googleapis.com",
	"run.googleapis.com",
	"cloudtasks.googleapis.com",
	"cloudscheduler.googleapis.com",
	"secretmanager.googleapis.com",
	"iam.googleapis.com",
	"storage.googleapis.com",
	"logging.googleapis.com",
	// The module defaults: cache_keyless, insights, insights_tables, quotas.tf,
	// telemetry and vm_telemetry, docker_layer_cache and registry_mirrors.
	"iamcredentials.googleapis.com",
	"bigquery.googleapis.com",
	"bigquerydatatransfer.googleapis.com",
	"cloudquotas.googleapis.com",
	"monitoring.googleapis.com",
	"telemetry.googleapis.com",
	"cloudtrace.googleapis.com",
	"artifactregistry.googleapis.com",
	// The preflight check pre.gcp.billing.
	"cloudbilling.googleapis.com",
}

// OptionalAPIs are the module APIs that a setting turns on. The value
// names the setting. jobvm init does not turn them on.
var OptionalAPIs = map[string]string{
	"containerscanning.googleapis.com": "registry_mirror_scanning = true",
	"dns.googleapis.com":               "egress = \"self_nat\" (self_nat_private_google_dns)",
	"pubsub.googleapis.com":            "budget_amount > 0",
	"billingbudgets.googleapis.com":    "budget_amount > 0",
	// The default project_records turns it on in the apply; the controller
	// works without it (the recommendation read gives "denied").
	"recommender.googleapis.com": "project_records = true (the default)",
	// The module key of the runtime attestations (runtime_attestation.tf).
	"cloudkms.googleapis.com": "runtime_attestation = true (without runtime_attestation_kms_key)",
	// The database of the console (console_database.tf).
	"firestore.googleapis.com": "console_database = \"default\" (the default, with the console on)",
	// The IAP console service (console.tf).
	"iap.googleapis.com": "console_iap_members not empty",
}

// EnableCommand is the gcloud command that turns the APIs on.
func EnableCommand(project string, apis []string) string {
	return "gcloud services enable " + strings.Join(apis, " ") + " --project " + project
}

// APIEnabler turns APIs on with the Service Usage API. Only "jobvm init"
// uses it. It writes: services.batchEnable. Turning an API on is free.
type APIEnabler struct {
	API     API
	Project string
	// Sleep waits between the reads of the service list. Nil: time.Sleep.
	Sleep func(time.Duration)
	// Wait is the time for all APIs to show as on. 0: 3 minutes.
	Wait time.Duration
}

// Off returns the APIs of the list that are off, in the list order.
func (e *APIEnabler) Off(ctx context.Context, apis []string) ([]string, error) {
	on := map[string]bool{}
	err := pages.Each(10, func(tok string) (string, error) {
		var out struct {
			Services []struct {
				Config struct {
					Name string `json:"name"`
				} `json:"config"`
			} `json:"services"`
			Next string `json:"nextPageToken"`
		}
		u := usageAPI + "projects/" + e.Project + "/services?filter=state:ENABLED&pageSize=200"
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := e.API.Get(ctx, u, &out); err != nil {
			return "", err
		}
		for _, s := range out.Services {
			on[s.Config.Name] = true
		}
		return out.Next, nil
	})
	if err != nil {
		return nil, err
	}
	var off []string
	for _, a := range apis {
		if !on[a] && !slices.Contains(off, a) {
			off = append(off, a)
		}
	}
	return off, nil
}

// NewProjectWaits are the waits of OffWait between the tries: 3 minutes
// in total. In the M1 install of 2026-12-12, the first call failed in
// the first minute after "gcloud projects create" and passed about 1
// minute later.
var NewProjectWaits = []time.Duration{
	10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second,
	30 * time.Second, 30 * time.Second, 30 * time.Second,
}

// OffWait is Off for a project that can be new. When the list gives the
// HTTP 403 of IsProjectNotReady, OffWait waits and tries again, with the
// waits of NewProjectWaits. Before each wait it calls notify with the
// wait (notify can be nil). Other errors stop at once. After the last
// try, the error is the last error.
func (e *APIEnabler) OffWait(ctx context.Context, apis []string, notify func(time.Duration)) ([]string, error) {
	sleep := e.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	for n := 0; ; n++ {
		off, err := e.Off(ctx, apis)
		if err == nil || !IsProjectNotReady(err) || n == len(NewProjectWaits) || ctx.Err() != nil {
			return off, err
		}
		if notify != nil {
			notify(NewProjectWaits[n])
		}
		sleep(NewProjectWaits[n])
	}
}

// Enable turns on the APIs of the list that are off and waits until the
// service list shows them as on. It returns the APIs that it turned on.
// Google needs some seconds to some minutes after the call (measured
// 2026-11-26: a create in Artifact Registry failed 3 s after the enable
// and worked 10 s later).
func (e *APIEnabler) Enable(ctx context.Context, apis []string) ([]string, error) {
	off, err := e.Off(ctx, apis)
	if err != nil || len(off) == 0 {
		return nil, err
	}
	// batchEnable takes at most 20 services in one call.
	for i := 0; i < len(off); i += 20 {
		part := off[i:min(i+20, len(off))]
		err := e.API.Post(ctx, usageAPI+"projects/"+e.Project+"/services:batchEnable", map[string]any{"serviceIds": part}, &map[string]any{})
		if err != nil {
			return nil, fmt.Errorf("turn on %s: %w", strings.Join(part, " "), err)
		}
	}
	sleep, wait := e.Sleep, e.Wait
	if sleep == nil {
		sleep = time.Sleep
	}
	if wait == 0 {
		wait = 3 * time.Minute
	}
	const step = 5 * time.Second
	var left []string
	waited := time.Duration(0)
	for ; waited <= wait; waited += step {
		sleep(step)
		if left, err = e.Off(ctx, off); err == nil && len(left) == 0 {
			break
		}
	}
	if err == nil && len(left) == 0 {
		// The service list can show an API as on before its calls work
		// (measured 2026-11-26: the project read failed with 403 for
		// some seconds). Wait for the APIs of the preflight reads.
		probes := map[string]string{
			"cloudresourcemanager.googleapis.com": crmAPI + "projects/" + e.Project,
			"compute.googleapis.com":              computeAPI + "projects/" + e.Project,
		}
		for _, a := range off {
			u := probes[a]
			for u != "" && waited <= wait {
				if err := e.API.Get(ctx, u, &map[string]any{}); err == nil || !IsDenied(err) {
					break
				}
				sleep(step)
				waited += step
			}
		}
		return off, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("after %s these APIs are not on yet: %s", wait, strings.Join(left, " "))
}
