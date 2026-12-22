// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"net/http"
	"strings"
	"time"

	"github.com/jobvm/cli/provider"
)

// InsideIDs are the GCP checks that the controller runs on itself for the
// console. They need only the controller's own env and read-only API
// calls. A call that the controller identity may not make gives SKIP.
var InsideIDs = []string{
	"gcp.run-status", "gcp.console-iap", "gcp.tasks", "gcp.tasks-completion", "gcp.subnet", "gcp.egress", "gcp.egress-proxy", "gcp.egress-nat", "gcp.firewall",
	"gcp.images", "gcp.image-aliases", "gcp.quota", "gcp.disk-fast-quota", "gcp.quota-headroom", "gcp.overflow-regions", "gcp.cache", "gcp.vms", "gcp.sticky", "gcp.janitor", "gcp.errors",
	"gcp.provisioning", "gcp.webhook-intake", "gcp.github-budget", "gcp.scale-sets", "gcp.pool-advisor", "gcp.gitlab-image",
	"gcp.gitlab-identity",
}

// secretEnv tells if an env name can hold a secret value. The console
// never copies such a value into the facts.
func secretEnv(k string) bool {
	for _, s := range []string{"TOKEN", "SECRET", "KEY", "PASSWORD", "GITHUB_APP"} {
		if strings.Contains(k, s) {
			return true
		}
	}
	return false
}

// InsideFacts builds the facts from the controller env (os.Environ form)
// instead of the Cloud Run API. Values of secret env names are dropped.
func InsideFacts(environ []string, params map[string]string) *Facts {
	env := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(k, "JOBVM_") && !secretEnv(k) {
			env[k] = v
		}
	}
	name := env["JOBVM_INSTALL"]
	if name == "" {
		ks := lookup(environ, "K_SERVICE")
		name = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(ks, "-controller"), "-console"), "-tasks")
	}
	if name == "" {
		name = "jobvm"
	}
	region := env["JOBVM_REGION"]
	if region == "" {
		region = "us-central1"
	}
	f := &Facts{Name: name, Project: env["JOBVM_PROJECT"], Region: region, Env: env,
		Secrets: map[string]SecretRef{}, Params: params}
	if f.Params == nil {
		f.Params = map[string]string{}
	}
	f.origin = &originCache{o: newOrigin(strings.TrimSpace(lookup(environ, OriginEnv)), env[OriginSinceEnv])}
	svc := &Service{URI: env["JOBVM_SERVICE_URL"]}
	svc.Template.ServiceAccount = env["JOBVM_TASKS_SA"]
	f.Service = svc
	return f
}

func lookup(environ []string, key string) string {
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// InsideChecker is the Checker of the console: its API calls run as the
// controller account.
func InsideChecker(api API, f *Facts) *Checker {
	return &Checker{API: api, F: f, HTTP: &http.Client{Timeout: 10 * time.Second}, Self: true}
}

// InsideChecks returns the console checks of the GCP provider.
func InsideChecks(api API, f *Facts) []provider.Check {
	c := InsideChecker(api, f)
	keep := map[string]bool{}
	for _, id := range InsideIDs {
		keep[id] = true
	}
	var out []provider.Check
	for _, ch := range c.Checks() {
		if keep[ch.ID] {
			out = append(out, ch)
		}
	}
	return out
}

// TelemetryIDs are the checks of the daily doctor run of the controller
// for the vendor telemetry summary (docs/telemetry.md, "Doctor results").
// They are a subset of InsideIDs with few read-only API calls each. Not
// in the list: gcp.quota, gcp.quota-headroom and gcp.overflow-regions
// (many quota reads; the quota forecast reads them already), gcp.vms (a
// list of all VMs), gcp.errors (a Cloud Logging read), gcp.egress-proxy
// and gcp.egress-nat (a self test on VMs).
var TelemetryIDs = []string{
	"gcp.run-status", "gcp.tasks", "gcp.subnet", "gcp.egress", "gcp.firewall",
	"gcp.images", "gcp.image-aliases", "gcp.cache", "gcp.sticky", "gcp.janitor",
}

// TelemetryChecks returns the checks of TelemetryIDs.
func TelemetryChecks(api API, f *Facts) []provider.Check {
	keep := map[string]bool{}
	for _, id := range TelemetryIDs {
		keep[id] = true
	}
	var out []provider.Check
	for _, ch := range InsideChecks(api, f) {
		if keep[ch.ID] {
			out = append(out, ch)
		}
	}
	return out
}
