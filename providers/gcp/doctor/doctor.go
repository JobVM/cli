// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"net/http"
	"time"

	"github.com/jobvm/cli/provider"
)

func init() {
	provider.RegisterDoctor("gcp", func() provider.Doctor { return &Doctor{} })
}

// Doctor is the GCP implementation of provider.Doctor.
type Doctor struct {
	API  API          // nil: Application Default Credentials
	HTTP *http.Client // for the /status probe; nil: a 15 s client
	Now  func() time.Time
	// Account returns the active account for the preflight report. Nil: gcloud config.
	Account func(ctx context.Context) string
}

// Discover implements provider.Doctor.
func (d *Doctor) Discover(ctx context.Context, o provider.DoctorOptions) (*provider.Install, []provider.Check, error) {
	if o.Project == "" {
		return nil, nil, errors.New("gcp: --project is required")
	}
	if o.Region == "" {
		o.Region = "us-central1"
	}
	if o.Name == "" {
		o.Name = "jobvm"
	}
	api := d.API
	if api == nil {
		a, err := NewHTTPAPI(ctx, o.Project)
		if err != nil {
			return nil, nil, err
		}
		api = a
	}
	hc := d.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	f := Discover(ctx, api, o)
	c := &Checker{API: api, F: f, HTTP: hc, Now: d.Now}
	inst := &provider.Install{
		Provider:      "gcp",
		Name:          o.Name,
		ControllerURL: f.ControllerURL(),
		ServiceURLs:   f.URLs(),
		RunnerScope:   f.Get("JOBVM_RUNNER_SCOPE", "repo"),
		Owners:        f.List("JOBVM_ALLOWED_OWNERS"),
		GitHubHost:    f.Get("JOBVM_GITHUB_HOST", ""),
		RunnerVersion: f.Get("JOBVM_RUNNER_VERSION", ""),
		Env:           f.Get("JOBVM_ENV", ""),
		GitHubCredential: func(ctx context.Context) (provider.Credential, error) {
			return f.Credential(ctx, api)
		},
	}
	inst.Labels = f.Labels()
	inst.GitLab = f.GitLab(api)
	return inst, c.Checks(), nil
}

// Checker holds the facts and runs the GCP checks.
type Checker struct {
	API  API
	F    *Facts
	HTTP *http.Client
	Now  func() time.Time
	// GitLabTags returns the tags of the JobVM runners of the install in
	// GitLab (gcp.gitlab-image). Nil: read them with the GitLab API token
	// of the controller (gitlabRunnerTags). Tests set it.
	GitLabTags func(ctx context.Context) ([]string, error)

	// Self tells that the API calls run as the controller account (the
	// console, InsideChecks). Then a permission test of the caller tells
	// the right of the controller.
	Self bool

	memos map[string]*memoEntry
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Checks returns the GCP checks in print order.
func (c *Checker) Checks() []provider.Check {
	cs := []provider.Check{
		{ID: "gcp.apis", Title: "Required APIs are enabled", Run: c.apis},
		{ID: "gcp.run", Title: "Cloud Run controller service", Run: c.run},
		{ID: "gcp.run-status", Title: "Controller answers /status", Run: c.runStatus},
		{ID: "gcp.controller-startup", Title: "Controller startup probe (/healthz/startup) and warm instances", Run: c.controllerStartup},
		{ID: "gcp.sa-controller", Title: "Controller service account and roles", Run: c.saController},
		{ID: "gcp.sa-runner", Title: "Runner service account and roles", Run: c.saRunner},
		{ID: "gcp.tasks", Title: "Cloud Tasks queue and enqueue right", Run: c.tasks},
		{ID: "gcp.tasks-completion", Title: "Completion queues (cleanup, swap, sticky, rerun, cancelstop, freestop, prestart-expire) and enqueue right", Run: c.tasksCompletion},
		{ID: "gcp.secrets", Title: "Secrets have enabled versions", Run: c.secrets},
		{ID: "gcp.subnet", Title: "Runner subnet and Private Google Access", Run: c.subnet},
		{ID: "gcp.egress", Title: "Runner egress (external IP, NAT or proxy)", Run: c.egress},
		{ID: "gcp.firewall", Title: "No wide ingress to runner VMs", Run: c.firewall},
		{ID: "gcp.images", Title: "Runner images", Run: c.images},
		{ID: "gcp.image-aliases", Title: "Image aliases (image=NAME)", Run: c.imageAliases},
		{ID: "gcp.quota", Title: "Regional quotas for the fleet", Run: c.quota},
		{ID: "gcp.quota-view", Title: "Quota-aware launches: the controller can read the family limits; PREEMPTIBLE_CPUS of the home region", Run: c.quotaView},
		{ID: "gcp.disk-fast-quota", Title: "Hyperdisk Balanced IOPS and throughput quotas for disk=fast (max_vms x disk_fast_iops, x disk_fast_mbps)", Run: c.diskFastQuota},
		{ID: "gcp.quota-headroom", Title: "Quota headroom: the peak of the last 7 days against the limits", Run: c.quotaHeadroom},
		{ID: "gcp.cache", Title: "Cache bucket and cache bundle", Run: c.cache},
		{ID: "gcp.state-lifecycle", Title: "State objects in the artifacts bucket: Delete rules of state/items/ (3 days), state/rerun/ and state/maxpar/ (45 days) and state/claims/ (40 days)", Run: c.stateLifecycle},
		{ID: "gcp.versions", Title: "Controller, cache bundle and collector bundle versions match", Run: c.versions},
		{ID: "gcp.bundle-hash", Title: "Bundle hash check: the VMs check each bundle against the release manifest", Run: c.bundleHash},
		{ID: "gcp.registry-mirrors", Title: "Registry mirrors (Artifact Registry remote repositories)", Run: c.registryMirrors},
		{ID: "gcp.docker-cache", Title: "Docker layer cache (Artifact Registry standard repository)", Run: c.dockerCache},
		{ID: "gcp.vms", Title: "Orphan runner VMs", Run: c.vms},
		{ID: "gcp.sticky", Title: "Sticky disk images: quota, count per key, leftovers", Run: c.sticky},
		{ID: "gcp.installs", Title: "Other JobVM installs in the project", Run: c.installs},
		{ID: "gcp.janitor", Title: "Janitor schedule", Run: c.janitor},
		{ID: "gcp.errors", Title: "Controller errors in Cloud Logging", Run: c.errors},
		{ID: "gcp.billing-export", Title: "Billing export to BigQuery (real cost)", Run: c.billingExport},
		{ID: "gcp.cost-accuracy", Title: "Cost estimate against the billing export, per day", Run: c.costAccuracy},
		{ID: "gcp.insights-coverage", Title: "Insights data coverage: jobs with a timeline, use, health, cost and step record, per day", Run: c.insightsCoverage},
		{ID: "gcp.worker-pools", Title: "Worker pools: heartbeats, healthy workers and free slots", Run: c.workerPools},
		{ID: "gcp.job-usage", Title: "Job usage this month and the soft job limit", Run: c.jobUsage},
		{ID: "gcp.capacity-advice", Title: "Capacity advice cache: age and scores", Run: c.capacityAdvice},
		{ID: "gcp.pool-advisor", Title: "Pool advisor: warm pool mode, size and hours from the job history", Run: c.poolAdvisor},
		{ID: "gcp.license", Title: "License lease (never fails: a job is never refused)", Run: c.licenseCheck},
		{ID: "gcp.vendor-telemetry", Title: "Vendor telemetry: on or off (information; never fails)", Run: c.vendorTelemetryCheck},
		{ID: "gcp.provisioning", Title: "Launch brake and jobs with no runner after all retries (24 h)", Run: c.provisioning},
		{ID: "gcp.webhook-intake", Title: "Webhooks arrive: queued webhooks against jobs that only the queued-job scan found (24 h)", Run: c.webhookIntake},
		{ID: "gcp.event-origin", Title: "Event origin: log entries that look like events of the install and are not from the controller (24 h)", Run: c.eventOrigin},
		{ID: "gcp.github-budget", Title: "GitHub budget guard: optional GitHub steps skipped for a low rate limit (24 h)", Run: c.githubBudget},
		{ID: "gcp.boot-failures", Title: "VM boot failures (24 h): the class and signature of each, and the agent loader reason (stage first-job)", Run: c.bootFailures},
		{ID: "gcp.osv-scan", Title: "OSV lookup of the job packages (opt-in; sends package names to osv.dev)", Run: c.osvScan},
		{ID: "gcp.insights-tests", Title: "Test names in BigQuery (opt-in insights_tests; test names can show internal product names)", Run: c.insightsTests},
		{ID: "gcp.project-records", Title: "Project records: NAT and disk metrics, IAM recommendations (read roles and the last read)", Run: c.projectRecords},
		{ID: "gcp.features", Title: "Feature switches: the state of each switch (information; WARN when a risk switch is on)", Run: c.features},
		{ID: "gcp.optimizer-source", Title: "Optimizer data source: Cloud Logging or BigQuery, with the insights tables and the roles", Run: c.optimizerSource},
		{ID: "gcp.egress-baseline", Title: "Egress baseline: flow data, the alert topic and its subscriptions", Run: c.egressBaseline},
		{ID: "gcp.ebpf-metrics", Title: "eBPF network metrics: host label, series cap and the image age", Run: c.ebpfMetrics},
		{ID: "gcp.attest-key", Title: "Runtime attestation: the signing key, its algorithm and roles, create-only attestations/ (PASS when off)", Run: c.attestKey},
		{ID: "gcp.paid-logs", Title: "Paid Google logs: Data Access audit, Cloud DNS query and VPC Flow Logs (information; never fails)", Run: c.paidLogs},
	}
	if c.F.Get("JOBVM_REPO_SERVICE_ACCOUNTS", "") != "" {
		// Only an install with repo_service_accounts has this check.
		cs = append(cs, provider.Check{ID: "gcp.repo-sa", Title: "Repository service accounts (repo_service_accounts)", Run: c.repoServiceAccounts})
		// A job of such a repository never takes a warm pool VM.
		cs = append(cs, provider.Check{ID: "gcp.pool-repo-sa", Title: "Warm pools: a pool that only repositories with their own service account can use serves no job", Run: c.poolRepoSA})
	}
	if c.F.Get("JOBVM_STATE_BUCKET", "") != "" {
		// Only an install with a shared state bucket has an operator mode.
		cs = append(cs, provider.Check{ID: "gcp.control", Title: "Operator mode: active, draining or paused (WARN when not active)", Run: c.controlCheck})
	}
	if c.F.Spend().Any() {
		// Only an install with spend limits, caps or a budget stop has this check.
		cs = append(cs, provider.Check{ID: "gcp.spend", Title: "Spend limits, caps and the budget stop", Run: c.spendCheck})
	}
	if len(c.F.OverflowRegions()) > 0 {
		// Only an install with overflow_regions has this check (docs/multi-region.md).
		cs = append(cs, provider.Check{ID: "gcp.overflow-regions", Title: "Overflow regions: subnet, templates, egress and quotas", Run: c.overflowRegions})
	}
	if c.F.Get("JOBVM_KMS_KEY", "") != "" {
		// Only an install with kms_key has this check (docs/cmek.md).
		cs = append(cs, provider.Check{ID: "gcp.cmek", Title: "Customer-managed encryption key (kms_key): key, service agents, buckets, repositories", Run: c.cmek})
	}
	if c.F.Get("JOBVM_EBPF_PROFILE_EXPORT", "") != "" {
		// Only an install with ebpf_profile_export has this check (docs/ebpf.md).
		cs = append(cs, provider.Check{ID: "gcp.profile-export", Title: "Profile export: endpoint, auth secret and the read right of the runner", Run: c.profileExport})
	}
	if c.egressMode() == "managed_proxy" {
		cs = append(cs, provider.Check{ID: "gcp.egress-proxy", Title: "Managed proxy pair: VM health and self test", Run: c.egressProxy})
	}
	if c.hasNATVMs() {
		cs = append(cs, provider.Check{ID: "gcp.egress-nat", Title: "Self-managed NAT VMs: health, zones, spot, egress IPs", Run: c.egressNAT})
	}
	if c.F.Get("JOBVM_TASKS_URL", "") != "" {
		// Only an install with tasks_service has this check
		// (the design notes).
		cs = append(cs, provider.Check{ID: "gcp.tasks-service", Title: "Tasks service: image, role, invoker IAM check and the task URLs", Run: c.tasksService})
	}
	if c.F.Get("JOBVM_CONSOLE_IAP_URL", "") != "" {
		// Only an install with console_iap_members has this check
		// (the design notes).
		cs = append(cs, provider.Check{ID: "gcp.console-iap", Title: "Console IAP service: image, role, IAP flag, invoker IAM and IAP members", Run: c.consoleIAP})
	}
	if len(c.F.serverlessServices()) > 0 {
		// Only an install with serverless_mode = "service" has this check
		// (docs/serverless.md, "Large bursts").
		cs = append(cs, provider.Check{ID: "gcp.serverless-scaling", Title: "Serverless Cloud Run services: the service-level maximum against the template maximum", Run: c.serverlessScaling})
	}
	if c.hasScaleSets() {
		// Only an install with scale_set fleets has this check (docs/scale-sets.md).
		cs = append(cs, provider.Check{ID: "gcp.scale-sets", Title: "Scale set listener: label mismatches and forced reconnects (24 h)", Run: c.scaleSets})
	}
	if c.gitlabLaunch() {
		// Only an install with gitlab.launch = true has this check (docs/gitlab.md).
		cs = append(cs, provider.Check{ID: "gcp.gitlab-image", Title: "GitLab: the runner images have gitlab-runner (preview)", Run: c.gitlabImage})
		cs = append(cs, provider.Check{ID: "gcp.gitlab-identity", Title: "GitLab: the GitLab VMs have their own service account (preview)", Run: c.gitlabIdentity})
	}
	if c.F.TFOutputs != nil || c.F.TFErr != nil || c.F.TFLocked || c.F.TFRemote {
		cs = append(cs, provider.Check{ID: "gcp.terraform", Title: "Terraform outputs match the live install", Run: c.terraform})
	}
	return cs
}

func pass(format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Pass, Reason: fmt.Sprintf(format, a...)}
}

func warn(fix, format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Warn, Reason: fmt.Sprintf(format, a...), Fix: fix}
}

func fail(fix, format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Fail, Reason: fmt.Sprintf(format, a...), Fix: fix}
}

func skip(format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Skip, Reason: fmt.Sprintf(format, a...)}
}

// apiErr turns an API error into a result: SKIP on 403, FAIL otherwise.
func apiErr(what string, err error) provider.Result {
	if IsDenied(err) {
		return skip("%s: no permission to read (%v)", what, err)
	}
	return fail(docsurl.Links("run gcloud auth application-default login; check the roles of the account (docs/ai/gcp.md); then run jobvm doctor again"), "%s: %v", what, err)
}
