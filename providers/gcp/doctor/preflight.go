// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/pages"
	jobvmversion "github.com/jobvm/cli/internal/version"
	"github.com/jobvm/cli/provider"
)

// More API roots for the preflight checks.
const (
	billingAPI  = "https://cloudbilling.googleapis.com/v1/"
	registryAPI = "https://artifactregistry.googleapis.com/v1/"
)

// Preflight implements core.Preflighter: checks that run before terraform
// apply. All calls are read-only. testIamPermissions and
// getEffectiveOrgPolicy are POST methods that change nothing.
func (d *Doctor) Preflight(ctx context.Context, o provider.DoctorOptions) ([]provider.Check, error) {
	if o.Project == "" {
		return nil, errors.New("gcp: --project is required")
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
			return nil, err
		}
		api = a
	}
	p := &Preflight{API: api, Project: o.Project, Region: o.Region, Name: o.Name, Params: o.Params, Account: d.Account}
	return p.Checks(), nil
}

// Preflight holds the inputs of the preflight checks.
type Preflight struct {
	API             API
	Project, Region string
	Name            string
	Params          map[string]string // egress, controller-image, image-x64, image-arm64, jobvm-version, max-vms, vm-cpus, families
	// Account returns the active account for the report. Nil: gcloud config.
	Account func(ctx context.Context) string

	project *projectInfo
	projErr error
	enabled map[string]bool
	apiErr  error
}

// Checks returns the preflight checks. Their IDs start with "pre.".
func (p *Preflight) Checks() []provider.Check {
	cs := []provider.Check{
		{ID: "pre.gcp.project", Title: "Credentials can read the project", Run: p.checkProject},
		{ID: "pre.gcp.billing", Title: "Billing is enabled", Run: p.billing},
		{ID: "pre.gcp.apis", Title: "APIs are on or can be turned on", Run: p.apis},
		{ID: "pre.gcp.iam", Title: "Your account can apply the module", Run: p.iam},
		{ID: "pre.gcp.orgpolicy", Title: "Organization policies allow the install", Run: p.orgPolicy},
		{ID: "pre.gcp.quota", Title: "Region and quotas fit the default fleet", Run: p.quota},
		{ID: "pre.gcp.controller-image", Title: "The controller image exists", Run: p.controllerImage},
		{ID: "pre.gcp.installs", Title: "No other install in the project has the same env", Run: p.installsPre},
	}
	for i := range cs {
		cs[i] = fillID(cs[i])
	}
	return cs
}

// DefaultEgress is the egress of a new network when the egress variable
// is null (terraform/main.tf). An existing subnet has "existing".
const DefaultEgress = "external_ip"

func (p *Preflight) param(k, def string) string {
	if v := strings.TrimSpace(p.Params[k]); v != "" {
		return v
	}
	return def
}

type projectInfo struct {
	ProjectNumber  string `json:"projectNumber"`
	ProjectID      string `json:"projectId"`
	LifecycleState string `json:"lifecycleState"`
	Parent         struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"parent"`
}

func (p *Preflight) getProject(ctx context.Context) (*projectInfo, error) {
	if p.project == nil && p.projErr == nil {
		var pi projectInfo
		if err := p.API.Get(ctx, crmAPI+"projects/"+p.Project, &pi); err != nil {
			p.projErr = err
		} else {
			p.project = &pi
		}
	}
	return p.project, p.projErr
}

func (p *Preflight) account(ctx context.Context) string {
	if p.Account != nil {
		return p.Account(ctx)
	}
	out, err := exec.CommandContext(ctx, "gcloud", "config", "get-value", "account").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// newProjectFix is the fix for the HTTP 403 of IsProjectNotReady.
func newProjectFix(project string) string {
	return "the project can be new: wait some minutes, then run the preflight again; if the error stays, ask for roles/serviceusage.serviceUsageConsumer on " + project
}

func (p *Preflight) checkProject(ctx context.Context) provider.Result {
	who := p.account(ctx)
	if who == "" {
		who = "the active credentials"
	}
	pi, err := p.getProject(ctx)
	if err != nil {
		if IsDenied(err) && apiOff(err) {
			// A new project has the Cloud Resource Manager API off
			// (measured on 2026-11-26). The 403 is not an IAM problem.
			return fail("gcloud services enable cloudresourcemanager.googleapis.com --project "+p.Project+"; wait 1 minute, then run the preflight again",
				"the Cloud Resource Manager API is off in %s (a new project has it off)", p.Project)
		}
		if IsProjectNotReady(err) {
			// Right after "gcloud projects create", the owner role can
			// need 1 to 2 minutes before this call works.
			return fail(newProjectFix(p.Project),
				"%s cannot use project %s yet: %v", who, p.Project, err)
		}
		if IsDenied(err) || IsNotFound(err) {
			return fail("check the project ID; gcloud auth application-default login; or ask for roles/viewer on "+p.Project,
				"%s cannot read project %s: %v", who, p.Project, err)
		}
		return fail("gcloud auth application-default login", "get project %s: %v", p.Project, err)
	}
	if pi.LifecycleState != "ACTIVE" {
		return fail("use an active project: gcloud projects describe PROJECT, or restore it with gcloud projects undelete PROJECT", "project %s is %s", p.Project, pi.LifecycleState)
	}
	r := pass("%s can read %s (number %s)", who, p.Project, pi.ProjectNumber)
	if pi.Parent.Type == "" {
		r.Details = append(r.Details, "no organization: organization policies do not apply")
	} else {
		r.Details = append(r.Details, "parent: "+pi.Parent.Type+" "+pi.Parent.ID)
	}
	// The checks can use a gcloud token, but terraform and tofu need
	// Application Default Credentials. jobvm install gives them the
	// gcloud token. A manual terraform or tofu run fails in init.
	if h, ok := p.API.(*HTTPAPI); ok && h.Token != "" {
		r.Status = provider.Warn
		r.Details = append(r.Details, r.Reason+" with a gcloud token")
		r.Reason = "no Application Default Credentials: your own terraform or tofu commands will fail in init (jobvm install works: it gives them a gcloud token)"
		r.Fix = "gcloud auth application-default login"
	}
	return r
}

func (p *Preflight) billing(ctx context.Context) provider.Result {
	var b struct {
		BillingEnabled bool `json:"billingEnabled"`
	}
	if err := p.API.Get(ctx, billingAPI+"projects/"+p.Project+"/billingInfo", &b); err != nil {
		if IsDenied(err) {
			fix := "gcloud billing projects describe " + p.Project
			if strings.Contains(err.Error(), "has not been used") || strings.Contains(err.Error(), "disabled") {
				fix = "check by hand: " + fix + " (this check needs cloudbilling.googleapis.com on in " + p.Project + ")"
				return provider.Result{Status: provider.Skip, Reason: "the Cloud Billing API is off in " + p.Project, Fix: fix}
			}
			return provider.Result{Status: provider.Skip, Reason: "cannot read the billing info: " + core.Trunc(err.Error(), 120), Fix: fix}
		}
		return readErr(false, p.Project, "get billing info", err)
	}
	if !b.BillingEnabled {
		return fail("gcloud billing projects link "+p.Project+" --billing-account=ACCOUNT_ID", "billing is off for %s", p.Project)
	}
	return pass("billing is enabled")
}

// newProjectQuotas are the Compute Engine limits of a new project that
// stop jobs first. Measured in a new project on 2026-11-26 (a study).
// Google can give other values to other accounts.
var newProjectQuotas = []string{
	"a new project usually has: CPUS_ALL_REGIONS 32 (4 jobs with cpu=8), IN_USE_ADDRESSES 8 per region (8 VMs with external IPs),",
	"HDB-TOTAL-GB 500 per region (6 jobs with the 75 GB hyperdisk-balanced boot disk of the default c4d job), SSD_TOTAL_GB 500 per region (pd-balanced disks of n2d, t2d and n2),",
	"N2D_CPUS 16, C3_CPUS 24, T2D_CPUS 24, GPUS_ALL_REGIONS 0 (no gpu= job); the C4D vCPU limit (CPUS-PER-VM-FAMILY) differs per project",
}

// apiOff tells if err is the answer of an API that is off in the project.
func apiOff(err error) bool {
	m := err.Error()
	return strings.Contains(m, "SERVICE_DISABLED") || strings.Contains(m, "has not been used in project")
}

// bootstrapAPIs must be on before terraform can turn on the other APIs.
var bootstrapAPIs = []string{"serviceusage.googleapis.com", "cloudresourcemanager.googleapis.com"}

func (p *Preflight) enabledAPIs(ctx context.Context) (map[string]bool, error) {
	if p.enabled != nil || p.apiErr != nil {
		return p.enabled, p.apiErr
	}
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
		u := usageAPI + "projects/" + p.Project + "/services?filter=state:ENABLED&pageSize=200"
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := p.API.Get(ctx, u, &out); err != nil {
			return "", err
		}
		for _, s := range out.Services {
			on[s.Config.Name] = true
		}
		return out.Next, nil
	})
	if err != nil {
		p.apiErr = err
		return nil, err
	}
	p.enabled = on
	return on, nil
}

func (p *Preflight) apis(ctx context.Context) provider.Result {
	on, err := p.enabledAPIs(ctx)
	if err != nil {
		if IsProjectNotReady(err) {
			return provider.Result{Status: provider.Skip, Fix: newProjectFix(p.Project),
				Reason: "list services: cannot use project " + p.Project + " yet: " + core.Trunc(err.Error(), 120)}
		}
		return readErr(false, p.Project, "list services", err)
	}
	var boot, rest []string
	for _, a := range bootstrapAPIs {
		if !on[a] {
			boot = append(boot, a)
		}
	}
	for _, a := range InitAPIs {
		if !on[a] && !slices.Contains(bootstrapAPIs, a) {
			rest = append(rest, a)
		}
	}
	if len(boot) > 0 {
		r := fail("jobvm init turns them on (without --no-enable-apis); or: "+EnableCommand(p.Project, append(boot, rest...)),
			"%d APIs that Terraform needs first are off", len(boot))
		r.Details = append(boot, rest...)
		return r
	}
	if len(rest) > 0 {
		// terraform apply turns the module APIs on, but the quota check
		// (compute), the image push (artifactregistry) and the billing
		// check (cloudbilling) need them before the apply.
		r := provider.Result{Status: provider.Warn,
			Reason: fmt.Sprintf("%d of %d APIs off; the quota check, the image push and the billing check need them before the apply", len(rest), len(InitAPIs)),
			Fix:    "jobvm init turns them on (without --no-enable-apis); or: " + EnableCommand(p.Project, rest) + "; wait 1 minute, then run the preflight again"}
		r.Details = rest
		return r
	}
	return pass("%d/%d APIs on", len(InitAPIs), len(InitAPIs))
}

// applyPerm is one permission of terraform apply and a predefined role
// that has it. pre.gcp.iam names the role for a missing permission.
type applyPerm struct{ Perm, Role string }

// applyPermRoles are the permissions that terraform apply of the module
// needs with the defaults: a new VPC, Cloud NAT, the cache, the GitHub
// App setup page, the Docker layer cache and the registry mirrors
// (Artifact Registry), the custom roles of narrow_compute_iam, and the
// insights (a log bucket, a sink, a linked dataset, BigQuery datasets
// and a scheduled query), and the egress alert topic. The roles were
// read with "gcloud iam roles describe" on 2026-11-27 (roles/iam.roleAdmin on 2026-11-28). roles/owner
// has all permissions of the list (testIamPermissions on the dev
// project, 2026-11-27; the iam.roles permissions on 2026-11-28). testIamPermissions takes 100 permissions at most.
var applyPermRoles = []applyPerm{
	{"resourcemanager.projects.get", "roles/browser"},
	{"resourcemanager.projects.getIamPolicy", "roles/resourcemanager.projectIamAdmin"},
	{"resourcemanager.projects.setIamPolicy", "roles/resourcemanager.projectIamAdmin"},
	{"serviceusage.services.enable", "roles/serviceusage.serviceUsageAdmin"},
	{"iam.serviceAccounts.create", "roles/iam.serviceAccountAdmin"},
	{"iam.serviceAccounts.get", "roles/iam.serviceAccountAdmin"},
	{"iam.serviceAccounts.setIamPolicy", "roles/iam.serviceAccountAdmin"},
	{"iam.serviceAccounts.actAs", "roles/iam.serviceAccountUser"},
	// The two custom roles of narrow_compute_iam (default true,
	// terraform/narrow_compute_iam.tf). The Google provider undeletes a
	// role that was deleted less than 7 days ago.
	{"iam.roles.create", "roles/iam.roleAdmin"},
	{"iam.roles.get", "roles/iam.roleAdmin"},
	{"iam.roles.update", "roles/iam.roleAdmin"},
	{"iam.roles.delete", "roles/iam.roleAdmin"},
	{"iam.roles.undelete", "roles/iam.roleAdmin"},
	{"compute.networks.create", "roles/compute.networkAdmin"},
	{"compute.subnetworks.create", "roles/compute.networkAdmin"},
	{"compute.routers.create", "roles/compute.networkAdmin"},
	{"compute.routers.update", "roles/compute.networkAdmin"},
	{"compute.firewalls.create", "roles/compute.securityAdmin"},
	{"compute.instanceTemplates.create", "roles/compute.instanceAdmin.v1"},
	{"run.services.create", "roles/run.admin"},
	{"run.services.setIamPolicy", "roles/run.admin"},
	{"cloudtasks.queues.create", "roles/cloudtasks.queueAdmin"},
	{"cloudtasks.queues.setIamPolicy", "roles/cloudtasks.queueAdmin"},
	{"cloudscheduler.jobs.create", "roles/cloudscheduler.admin"},
	{"secretmanager.secrets.create", "roles/secretmanager.admin"},
	{"secretmanager.secrets.setIamPolicy", "roles/secretmanager.admin"},
	{"secretmanager.versions.add", "roles/secretmanager.admin"},
	// Not storage.buckets.setIamPolicy: roles/owner does not have it at
	// project level. The creator of a bucket gets it on the bucket through
	// the projectOwner convenience binding (seen 2026-11-21 in the dev
	// project).
	{"storage.buckets.create", "roles/storage.admin"},
	{"monitoring.dashboards.create", "roles/monitoring.dashboardEditor"},
	{"artifactregistry.repositories.create", "roles/artifactregistry.admin"},
	{"artifactregistry.repositories.setIamPolicy", "roles/artifactregistry.admin"},
	{"logging.buckets.create", "roles/logging.configWriter"},
	{"logging.sinks.create", "roles/logging.configWriter"},
	{"logging.links.create", "roles/logging.configWriter"},
	// Not bigquery.tables.create: roles/owner does not have it at project
	// level (testIamPermissions, 2026-11-27). The creator of a dataset is
	// an owner of the dataset and creates the tables.
	{"bigquery.datasets.create", "roles/bigquery.dataEditor"},
	{"bigquery.datasets.setIamPolicy", "roles/bigquery.dataOwner"},
	{"bigquery.transfers.update", "roles/bigquery.admin"},
	// The egress alert topic and its publisher grant (egress_baseline,
	// alerts on by default; terraform/egress_baseline.tf). roles/owner
	// has both ("gcloud iam roles describe roles/owner", 2026-12-15).
	{"pubsub.topics.create", "roles/pubsub.admin"},
	{"pubsub.topics.setIamPolicy", "roles/pubsub.admin"},
}

// applyPerms are the permission names of applyPermRoles.
var applyPerms = func() []string {
	s := make([]string, len(applyPermRoles))
	for i, p := range applyPermRoles {
		s[i] = p.Perm
	}
	return s
}()

// iam tests applyPerms with testIamPermissions on the project. The
// result names the missing permissions and the roles that have them. It
// holds no secret: only permission and role names.
func (p *Preflight) iam(ctx context.Context) provider.Result {
	var out struct {
		Permissions []string `json:"permissions"`
	}
	err := p.API.Post(ctx, crmAPI+"projects/"+p.Project+":testIamPermissions",
		map[string]any{"permissions": applyPerms}, &out)
	if err != nil {
		return readErr(false, p.Project, "read the permissions of your account", err)
	}
	var missing, roles []string
	for _, ap := range applyPermRoles {
		if slices.Contains(out.Permissions, ap.Perm) {
			continue
		}
		missing = append(missing, ap.Perm+" ("+ap.Role+")")
		if !slices.Contains(roles, ap.Role) {
			roles = append(roles, ap.Role)
		}
	}
	if len(missing) > 0 {
		slices.Sort(roles)
		r := fail("ask for roles/owner on "+p.Project+" for the install, or for these roles: "+strings.Join(roles, ", ")+docsurl.Links(" (docs/ai/gcp.md, \"IAM for apply\")"),
			"%d of %d permissions for apply are missing", len(missing), len(applyPerms))
		r.Details = missing
		return r
	}
	return pass("all %d permissions for apply", len(applyPerms))
}

// orgPolicy reads the effective organization policies that can block or
// change the install.
type effPolicy struct {
	Constraint    string `json:"constraint"`
	BooleanPolicy *struct {
		Enforced bool `json:"enforced"`
	} `json:"booleanPolicy"`
	ListPolicy *struct {
		AllowedValues []string `json:"allowedValues"`
		DeniedValues  []string `json:"deniedValues"`
		AllValues     string   `json:"allValues"`
	} `json:"listPolicy"`
}

func (e effPolicy) enforced() bool { return e.BooleanPolicy != nil && e.BooleanPolicy.Enforced }

// restricts tells if a list policy limits the values at all.
func (e effPolicy) restricts() bool {
	l := e.ListPolicy
	return l != nil && (l.AllValues == "DENY" || len(l.AllowedValues) > 0 || len(l.DeniedValues) > 0)
}

// allows tells if a list policy allows a value. match compares one
// policy value with the value.
func (e effPolicy) allows(match func(string) bool) bool {
	l := e.ListPolicy
	if l == nil {
		return true
	}
	if l.AllValues == "DENY" {
		return false
	}
	for _, v := range l.DeniedValues {
		if match(v) {
			return false
		}
	}
	if len(l.AllowedValues) == 0 {
		return true
	}
	for _, v := range l.AllowedValues {
		if match(v) {
			return true
		}
	}
	return false
}

// ReleaseImageProject is the project of the public runner image
// families of a release: local.release_project in terraform/release.tf.
// TestReleaseImageProject checks that the two values agree.
const ReleaseImageProject = "jobvm-public"

// Image projects of the default boot images: stock Ubuntu (the runner
// images of a release without public images, and the proxy VMs of
// egress managed_proxy) and Debian (the NAT VMs of egress self_nat).
const (
	ubuntuImageProject = "projects/ubuntu-os-cloud"
	debianImageProject = "projects/debian-cloud"
)

// imageNeed is an image project that the planned install boots VMs
// from. status is the result when the organization policy does not
// trust the project; why is the rest of the detail line.
type imageNeed struct {
	project string
	status  provider.Status
	why     string
}

// imageProjects returns the image projects of the planned install, for
// compute.trustedImageProjects. The params image-x64 and image-arm64
// are the planned image_x64 and image_arm64; jobvm-version is the CLI
// version.
//
// With a default runner image, the module uses the family of the
// release image project when the release has public runner images, else
// stock Ubuntu. The preflight cannot read the release. A release CLI
// expects the release images: FAIL for the release image project, WARN
// for stock Ubuntu. A dev CLI expects stock Ubuntu: FAIL for stock
// Ubuntu, WARN for the release image project.
func (p *Preflight) imageProjects(egress string) []imageNeed {
	var out []imageNeed
	add := func(project string, st provider.Status, why string) {
		for i, n := range out {
			if n.project == project {
				if core.Worse(n.status, st) != n.status {
					out[i].status, out[i].why = st, why
				}
				return
			}
		}
		out = append(out, imageNeed{project, st, why})
	}
	defaultImages := false
	for _, k := range []string{"image-x64", "image-arm64"} {
		v := strings.TrimSpace(p.Params[k])
		if v == "" {
			defaultImages = true
			continue
		}
		knob := strings.ReplaceAll(k, "-", "_")
		add(imageProject(v, p.Project), provider.Fail, "the "+knob+" image comes from it; add it")
	}
	if defaultImages {
		rp := "projects/" + ReleaseImageProject
		v := strings.TrimSpace(p.Params["jobvm-version"])
		fix := "; add it, or set image_x64 and image_arm64 (preflight: --image-x64 and --image-arm64)"
		if v != "" && v != jobvmversion.Dev {
			add(rp, provider.Fail, "the default runner images of a release come from it"+fix)
			add(ubuntuImageProject, provider.Warn, "the default runner images come from it when the release has no public runner images"+fix)
		} else {
			add(ubuntuImageProject, provider.Fail, "the default runner images of a dev install come from it"+fix)
			add(rp, provider.Warn, "the default runner images come from it when the release has public runner images"+fix)
		}
	}
	switch egress {
	case "managed_proxy":
		add(ubuntuImageProject, provider.Fail, "the proxy VMs (egress managed_proxy) boot from it; add it or set proxy_image")
	case "self_nat":
		add(debianImageProject, provider.Fail, "the NAT VMs (egress self_nat) boot from it; add it or set self_nat_image")
	}
	return out
}

// imageProject returns "projects/X" for an image path. A path without a
// project (a family or image name, or global/images/...) is in the
// install project.
func imageProject(v, install string) string {
	if i := strings.Index(v, "projects/"); i >= 0 {
		rest := v[i+len("projects/"):]
		if j := strings.IndexByte(rest, '/'); j > 0 {
			return "projects/" + rest[:j]
		}
	}
	return "projects/" + install
}

// OrgConstraints are the constraints that preflight reads.
var OrgConstraints = []string{
	"constraints/gcp.resourceLocations",
	"constraints/run.allowedIngress",
	"constraints/compute.vmExternalIpAccess",
	"constraints/compute.restrictCloudNATUsage",
	"constraints/compute.trustedImageProjects",
	"constraints/compute.requireShieldedVm",
	"constraints/compute.requireOsLogin",
	"constraints/iam.allowedPolicyMemberDomains",
	"constraints/iam.disableServiceAccountKeyCreation",
	"constraints/gcp.restrictNonCmekServices",
}

// cmekServices are the services where kms_key sets a CMEK (terraform/cmek.tf).
var cmekServices = []string{"compute.googleapis.com", "storage.googleapis.com", "artifactregistry.googleapis.com"}

// noCMEKServices are services of JobVM that keep the Google default
// encryption also with kms_key.
var noCMEKServices = []string{"run.googleapis.com", "cloudtasks.googleapis.com", "secretmanager.googleapis.com", "logging.googleapis.com"}

// cmekNote reads gcp.restrictNonCmekServices. A denied service needs
// CMEK on its resources. kms_key covers Compute Engine, Cloud Storage and
// Artifact Registry (docs/cmek.md); the other services of JobVM have no
// CMEK.
func cmekNote(e effPolicy) (provider.Status, string) {
	denied := func(list []string) []string {
		var out []string
		for _, svc := range list {
			if !e.allows(func(v string) bool { return strings.TrimPrefix(v, "is:") == svc }) {
				out = append(out, svc)
			}
		}
		return out
	}
	if other := denied(noCMEKServices); len(other) > 0 {
		return provider.Fail, "CMEK is required for " + strings.Join(other, ", ") + docsurl.Links("; JobVM has no CMEK there (docs/cmek.md); ask for an exception")
	}
	if cmek := denied(cmekServices); len(cmek) > 0 {
		return provider.Warn, "CMEK is required for " + strings.Join(cmek, ", ") + docsurl.Links("; set kms_key (docs/cmek.md)")
	}
	return provider.Pass, ""
}

// regionMatch tells if a gcp.resourceLocations value covers the region.
// Values: "us-central1", "in:us-central1-locations", "in:us-locations",
// "in:europe-locations", "in:eu-locations", "in:asia-locations".
func regionMatch(region string) func(string) bool {
	return func(v string) bool {
		v = strings.TrimPrefix(strings.TrimPrefix(v, "under:"), "is:")
		if v == region || v == "in:"+region+"-locations" {
			return true
		}
		g, ok := strings.CutPrefix(v, "in:")
		if !ok {
			return false
		}
		g = strings.TrimSuffix(g, "-locations")
		switch g {
		case "eu":
			return strings.HasPrefix(region, "europe-")
		case "global":
			return true
		}
		return strings.HasPrefix(region, g+"-")
	}
}

func (p *Preflight) orgPolicy(ctx context.Context) provider.Result {
	pi, err := p.getProject(ctx)
	if err == nil && pi.Parent.Type == "" {
		return pass("no organization: no organization policies")
	}
	egress := p.param("egress", DefaultEgress)
	imgs := p.imageProjects(egress)
	r := pass("%d constraints read, none blocks the install", len(OrgConstraints))
	denied := 0
	for _, c := range OrgConstraints {
		var e effPolicy
		err := p.API.Post(ctx, crmAPI+"projects/"+p.Project+":getEffectiveOrgPolicy", map[string]string{"constraint": c}, &e)
		name := strings.TrimPrefix(c, "constraints/")
		if err != nil {
			if IsDenied(err) {
				denied++
				continue
			}
			r.Details = append(r.Details, r.ReadErrors.Line(name+": "+core.Trunc(err.Error(), 80)))
			r.Status = core.Worse(r.Status, provider.Warn)
			continue
		}
		note := func(st provider.Status, s string) {
			r.Status = core.Worse(r.Status, st)
			if st != provider.Pass {
				s = string(st) + " " + s
			}
			r.Details = append(r.Details, name+": "+s)
		}
		switch name {
		case "gcp.resourceLocations":
			if !e.allows(regionMatch(p.Region)) {
				note(provider.Fail, "region "+p.Region+" is not allowed; choose an allowed region")
			} else if e.restricts() {
				note(provider.Pass, "allows "+p.Region)
			}
		case "run.allowedIngress":
			if !e.allows(func(v string) bool { return strings.TrimPrefix(v, "is:") == "all" }) {
				note(provider.Fail, "Cloud Run ingress \"all\" is blocked; GitHub webhooks cannot reach the controller (use scale-set intake or ask for an exception)")
			}
		case "compute.vmExternalIpAccess":
			if e.restricts() {
				switch egress {
				case "external_ip":
					note(provider.Fail, "external IPs are restricted; use egress nat or managed_proxy (allow the 2 proxy VMs), or ask for an exception")
				case "managed_proxy":
					note(provider.Warn, "external IPs are restricted; the policy must allow the 2 proxy VMs (NAME-proxy-*)")
				case "self_nat":
					note(provider.Warn, "external IPs are restricted; the policy must allow the NAT VMs (NAME-nat-REGION-*)")
				default:
					note(provider.Pass, "external IPs restricted; fine with egress "+egress)
				}
			}
		case "compute.restrictCloudNATUsage":
			if e.restricts() && egress == "nat" {
				note(provider.Warn, "Cloud NAT use is restricted; the NAT for the runner subnet can fail")
			}
		case "compute.trustedImageProjects":
			if e.restricts() {
				for _, ip := range imgs {
					if !e.allows(func(v string) bool { return strings.TrimPrefix(v, "is:") == ip.project }) {
						note(ip.status, ip.project+" is not a trusted image project; "+ip.why)
					}
				}
			}
		case "compute.requireShieldedVm":
			if e.enforced() {
				note(provider.Warn, "enforced: runner VMs need Secure Boot, vTPM and integrity monitoring; set vm_secure_boot = true and vm_vtpm = true")
			}
		case "compute.requireOsLogin":
			if e.enforced() {
				note(provider.Pass, "enforced; fine: the ssh label uses OS Login")
			}
		case "iam.allowedPolicyMemberDomains":
			if e.restricts() {
				note(provider.Pass, "restricted; fine: the module turns off the Cloud Run invoker check instead of granting allUsers")
			}
		case "gcp.restrictNonCmekServices":
			if st, msg := cmekNote(e); msg != "" {
				note(st, msg)
			}
		case "iam.disableServiceAccountKeyCreation":
			if e.enforced() {
				note(provider.Pass, "enforced; fine: JobVM creates no service account keys")
			}
		}
	}
	if denied == len(OrgConstraints) {
		return provider.Result{Status: provider.Skip, Reason: "no permission to read organization policies",
			Fix: docsurl.Links("ask for roles/orgpolicy.policyViewer, or ask an admin about the constraints in docs/ai/gcp.md")}
	}
	if denied > 0 {
		r.Details = append(r.Details, fmt.Sprintf("%d constraints: no permission to read", denied))
	}
	switch r.Status {
	case provider.Fail:
		r.Reason = "an organization policy blocks the install"
		r.Fix = "change the inputs (region, egress, images) or ask the organization admin for an exception"
	case provider.Warn:
		r.Reason = "an organization policy can affect the install"
		r.Fix = "read the WARN lines"
	}
	return r
}

func (p *Preflight) quota(ctx context.Context) provider.Result {
	if on, err := p.enabledAPIs(ctx); err == nil && !on["compute.googleapis.com"] {
		return provider.Result{Status: provider.Skip, Reason: "the Compute Engine API is off, so quotas cannot be read",
			Fix: "to check the quotas before apply: gcloud services enable compute.googleapis.com --project " + p.Project +
				", then run the preflight again; or apply first and read gcp.quota (stage deployed)",
			Details: newProjectQuotas}
	}
	var region struct {
		Status string `json:"status"`
		Zones  []string
	}
	if err := p.API.Get(ctx, computeAPI+"projects/"+p.Project+"/regions/"+p.Region, &region); err != nil {
		if IsNotFound(err) {
			return fail("gcloud compute regions list", "region %s does not exist", p.Region)
		}
		return readErr(false, p.Project, "get region", err)
	}
	f := &Facts{Name: p.Name, Project: p.Project, Region: p.Region, Env: map[string]string{}, Params: p.Params}
	if f.Params == nil {
		f.Params = map[string]string{}
	}
	f.Env["JOBVM_EGRESS"] = p.param("egress", DefaultEgress)
	if f.Env["JOBVM_EGRESS"] == "external_ip" {
		f.Env["JOBVM_EXTERNAL_IP"] = "true"
	}
	c := &Checker{API: p.API, F: f}
	r := c.quota(ctx)
	if region.Status != "" && region.Status != "UP" {
		r.Status = core.Worse(r.Status, provider.Warn)
		r.Details = append([]string{"region status: " + region.Status}, r.Details...)
		if r.Fix == "" {
			r.Reason = "the region " + p.Region + " has the status " + region.Status + "; " + r.Reason
			r.Fix = "wait until the region is UP (gcloud compute regions describe " + p.Region + " --project " + p.Project + "), or choose another --region"
		}
	}
	return r
}

// controllerImage checks an Artifact Registry image path:
// LOCATION-docker.pkg.dev/PROJECT/REPO/IMAGE:TAG. The public JobVM image
// (ghcr.io, or a mirror) is public: the check skips it.
func (p *Preflight) controllerImage(ctx context.Context) provider.Result {
	img := p.Params["controller-image"]
	if img == "" {
		return skip("no --controller-image given")
	}
	if src := ClassifyImage(img); src.Kind == "public" || src.Kind == "mirror" {
		return skip("%s; not checked (Cloud Run pulls it without credentials)", src)
	}
	host, rest, ok := strings.Cut(img, "/")
	loc, isAR := strings.CutSuffix(host, "-docker.pkg.dev")
	if !ok || !isAR {
		return skip("not an Artifact Registry image; not checked")
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 3 {
		return fail("use LOCATION-docker.pkg.dev/PROJECT/REPO/IMAGE:TAG", "image path %s is not complete", img)
	}
	proj, repo, pkg := parts[0], parts[1], parts[2]
	tag := "latest"
	if i := strings.LastIndex(pkg, ":"); i > 0 {
		pkg, tag = pkg[:i], pkg[i+1:]
	}
	if i := strings.Index(pkg, "@"); i > 0 {
		return skip("digest reference; not checked")
	}
	repoPath := fmt.Sprintf("projects/%s/locations/%s/repositories/%s", proj, loc, repo)
	build := fmt.Sprintf("docker build -t %s controller/ && docker push %s", img, img)
	if err := p.API.Get(ctx, registryAPI+repoPath, &map[string]any{}); err != nil {
		if IsNotFound(err) {
			return fail("gcloud artifacts repositories create "+repo+" --repository-format=docker --location="+loc+" --project="+proj+"; then "+build,
				"Artifact Registry repository %s does not exist", repo)
		}
		if IsDenied(err) {
			return skip("cannot read the repository %s: %v", repo, core.Trunc(err.Error(), 80))
		}
		return readErr(false, p.Project, "get repository", err)
	}
	tagPath := repoPath + "/packages/" + url.PathEscape(pkg) + "/tags/" + url.PathEscape(tag)
	if err := p.API.Get(ctx, registryAPI+tagPath, &map[string]any{}); err != nil {
		if IsNotFound(err) {
			return fail(build, "tag %s of %s is not pushed", tag, pkg)
		}
		return readErr(false, p.Project, "get tag", err)
	}
	return pass("%s:%s exists", pkg, tag)
}
