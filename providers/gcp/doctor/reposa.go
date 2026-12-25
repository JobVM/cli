// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"net/url"
	"slices"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/identity"
	"github.com/jobvm/cli/provider"
)

// --- Repository service accounts (repo_service_accounts, docs/cloud-access.md) ---

// broadRoles are project roles that give a job more than its own cloud
// work: with them, job code can change other VMs, read the JIT configs in
// the metadata of other VMs (roles/viewer, roles/compute.viewer), read
// other secrets, or act as other service accounts (also the accounts of
// other repositories).
var broadRoles = []string{"roles/owner", "roles/editor", "roles/viewer", "roles/compute.viewer", "roles/compute.admin", "roles/compute.instanceAdmin.v1",
	"roles/compute.instanceAdmin", "roles/iam.serviceAccountUser", "roles/iam.serviceAccountTokenCreator",
	"roles/iam.serviceAccountAdmin", "roles/storage.admin", "roles/secretmanager.secretAccessor",
	"roles/secretmanager.admin", "roles/resourcemanager.projectIamAdmin"}

// impliedBucket lists bucket roles that include a wanted bucket role.
var impliedBucket = map[string][]string{
	"roles/storage.objectViewer":  {"roles/storage.objectUser", "roles/storage.objectAdmin", "roles/storage.admin", "roles/storage.legacyObjectReader"},
	"roles/storage.objectUser":    {"roles/storage.objectAdmin", "roles/storage.admin"},
	"roles/storage.objectCreator": {"roles/storage.objectUser", "roles/storage.objectAdmin", "roles/storage.admin"},
}

func hasBucketRole(have []string, want string) bool {
	if hasRole(have, want) {
		return true
	}
	for _, r := range impliedBucket[want] {
		if slices.Contains(have, r) {
			return true
		}
	}
	return false
}

// saProject returns PROJECT of NAME@PROJECT.iam.gserviceaccount.com.
func saProject(email string) string {
	_, d, _ := strings.Cut(email, "@")
	p, _ := strings.CutSuffix(d, ".iam.gserviceaccount.com")
	return p
}

// repoSAProblems collects the findings for one account.
type repoSAProblems struct {
	fail, warn []string
	fix        string
}

func (p *repoSAProblems) addFail(fix, format string, a ...any) {
	p.fail = append(p.fail, fmt.Sprintf(format, a...))
	if p.fix == "" {
		p.fix = fix
	}
}

func (p *repoSAProblems) addWarn(fix, format string, a ...any) {
	p.warn = append(p.warn, fmt.Sprintf(format, a...))
	if p.fix == "" {
		p.fix = fix
	}
}

// repoServiceAccounts checks each account of JOBVM_REPO_SERVICE_ACCOUNTS:
// it exists, the controller can attach it to a VM (FAIL), it has the
// roles that the JobVM agent needs (WARN), and it has no broad project
// roles (WARN).
func (c *Checker) repoServiceAccounts(ctx context.Context) provider.Result {
	raw := c.F.Get("JOBVM_REPO_SERVICE_ACCOUNTS", "")
	m, err := identity.Parse(raw, nil)
	if err != nil {
		return fail("fix repo_service_accounts in Terraform", "%v", err)
	}
	if m == nil {
		return skip("no repository service accounts: all jobs use the runner service account")
	}
	pp, err := c.projectPolicy(ctx)
	if err != nil {
		return c.apiErr("project IAM policy", err)
	}
	ctl := c.F.ControllerSA()
	var fails, warns, details []string
	fix := ""
	accounts := m.Accounts()
	problems := make([]repoSAProblems, len(accounts))
	together(len(accounts), func(i int) { problems[i] = c.checkRepoSA(ctx, pp, ctl, accounts[i]) })
	for i, sa := range accounts {
		p := problems[i]
		for _, s := range p.fail {
			fails = append(fails, sa+": "+s)
		}
		for _, s := range p.warn {
			warns = append(warns, sa+": "+s)
		}
		if fix == "" && (len(p.fail) > 0 || len(p.warn) > 0) {
			fix = p.fix
		}
		if len(p.fail) == 0 && len(p.warn) == 0 {
			details = append(details, sa+": ok")
		}
	}
	details = append(append(fails, warns...), details...)
	switch {
	case len(fails) > 0:
		r := fail(fix, "%d of %d repository service accounts cannot run jobs", countAccounts(fails), len(m.Accounts()))
		r.Items = append(core.FactItems(provider.High, fails...), core.FactItems(provider.Medium, warns...)...)
		r.Details = details
		return r
	case len(warns) > 0 && fix == "":
		// Each line is about a refused or failed read (addWarn with no fix).
		r := skip("%d of %d repository service accounts not checked: cannot read the accounts or their roles", countAccounts(warns), len(m.Accounts()))
		r.Fix = "give your account the right to read IAM policies (roles/iam.securityReviewer) on project " + c.F.Project + ", then run " + runThis
		r.Details = details
		return r
	case len(warns) > 0:
		r := warn(fix, "%d of %d repository service accounts lack roles, have broad roles or are not checked", countAccounts(warns), len(m.Accounts()))
		r.Items = core.FactItems(provider.Medium, warns...)
		r.Details = details
		return r
	}
	r := pass("%d repository service accounts (%d entries): exist, the controller can attach them, JobVM roles present",
		len(m.Accounts()), m.Len())
	r.Details = details
	return r
}

// countAccounts counts the different accounts in "account: text" lines.
func countAccounts(lines []string) int {
	var seen []string
	for _, l := range lines {
		a, _, _ := strings.Cut(l, ": ")
		if !slices.Contains(seen, a) {
			seen = append(seen, a)
		}
	}
	return len(seen)
}

func (c *Checker) checkRepoSA(ctx context.Context, pp *policy, ctl, sa string) repoSAProblems {
	var p repoSAProblems
	if sa == ctl {
		p.addFail("map the repository to another service account", "this is the controller service account; the controller refuses it")
		return p
	}
	// Exists and enabled. "projects/-" also finds an account of another project.
	var info struct {
		Disabled bool `json:"disabled"`
	}
	if err := c.API.Get(ctx, iamAPI+"projects/-/serviceAccounts/"+sa, &info); err != nil {
		if IsNotFound(err) {
			p.addFail("create the service account, or fix repo_service_accounts", "not found")
		} else {
			p.addWarn("", "cannot read the account: %v", err)
		}
		return p
	}
	if info.Disabled {
		p.addFail("gcloud iam service-accounts enable "+sa, "disabled")
		return p
	}
	// The controller must act as the account to attach it to a VM.
	member := "serviceAccount:" + ctl
	canAct := saProject(sa) == c.F.Project && hasRole(pp.roles(member), "roles/iam.serviceAccountUser")
	if !canAct {
		var sp policy
		if err := c.API.Post(ctx, iamAPI+"projects/-/serviceAccounts/"+sa+":getIamPolicy", map[string]any{}, &sp); err != nil {
			p.addWarn("", "cannot read the IAM policy of the account: %v", err)
		} else if !hasRole(sp.roles(member), "roles/iam.serviceAccountUser") {
			p.addFail("terraform apply (the module grants it), or grant roles/iam.serviceAccountUser on "+sa+" to "+ctl,
				"the controller has no roles/iam.serviceAccountUser on it; VM creates fail")
		}
	}
	// The roles that the JobVM agent needs on the VM.
	saMember := "serviceAccount:" + sa
	have := pp.roles(saMember)
	floor := []string{"roles/logging.logWriter", "roles/monitoring.metricWriter"}
	if v := c.F.Get("JOBVM_VM_TELEMETRY", "off"); v == "gcp" || v == "both" {
		floor = append(floor, "roles/telemetry.tracesWriter")
	}
	var missing []string
	for _, want := range floor {
		if !hasRole(have, want) {
			missing = append(missing, want)
		}
	}
	if len(missing) > 0 {
		p.addWarn("terraform apply with repo_service_accounts_grant_roles = true, or grant "+strings.Join(missing, " "),
			"no %s in the project (no VM logs, metrics or traces)", strings.Join(missing, ", "))
	}
	// Buckets: the bundles (artifacts bucket) and the direct-mode cache bucket.
	for _, b := range c.bundleBuckets() {
		c.wantBundleRead(ctx, &p, b, saMember, have)
	}
	if cb := c.F.Get("JOBVM_CACHE_BUCKET", ""); cb != "" && c.F.Get("JOBVM_CACHE_KEYLESS", "") != "true" {
		c.wantBucketRole(ctx, &p, cb, saMember, have, "roles/storage.objectUser", "cannot use the cache bucket gs://"+cb+" (direct mode)")
	}
	// The profiles bucket of the job profile (create only): only for the
	// old images (ebpf_profiles_legacy_upload). The current plugin uses
	// the signed upload policy of the controller (F-06).
	if u := c.F.Get("JOBVM_EBPF_UPLOAD_URL", ""); strings.HasPrefix(u, "gs://") && c.F.Get("JOBVM_EBPF_LEGACY_UPLOAD", "") == "true" {
		b, _, _ := strings.Cut(strings.TrimPrefix(u, "gs://"), "/")
		c.wantBucketRole(ctx, &p, b, saMember, have, "roles/storage.objectCreator", "cannot upload the job profile files to gs://"+b+" (no pprof files)")
	}
	// Artifact Registry: the mirrors (read) and the Docker layer cache (write).
	if mirrors, err := parseMirrors(c.F.Get("JOBVM_REGISTRY_MIRRORS", "")); err == nil {
		for _, mr := range mirrors {
			c.wantRepoRole(ctx, &p, mr.Name, saMember, have, "roles/artifactregistry.reader", "cannot read the "+mr.Key+" mirror (pulls go to the upstream)")
		}
	}
	if dc := c.F.Get("JOBVM_DOCKER_CACHE", ""); dc != "" {
		// docker_layer_cache_per_account: the account writes its own
		// repository, not the shared one (security review 2026-11-22, F-13).
		var own map[string]string
		_ = json.Unmarshal([]byte(c.F.Get("JOBVM_DOCKER_CACHE_ACCOUNTS", "{}")), &own)
		if r, ok := own[sa]; ok {
			dc = r
		}
		if name, err := dockerCacheRepo(dc); err == nil {
			c.wantRepoRole(ctx, &p, name, saMember, have, "roles/artifactregistry.writer", "cannot write the Docker layer cache (extras=docker-cache fails to push)")
		}
	}
	// Broad project roles: job code gets them in standard isolation.
	var broad []string
	for _, h := range have {
		if slices.Contains(broadRoles, h) {
			broad = append(broad, h)
		}
	}
	if len(broad) > 0 {
		p.addWarn(docsurl.Links("give the account only the roles of its own cloud work (docs/cloud-access.md)"),
			"broad project roles: %s; job code of the repository gets them", strings.Join(broad, ", "))
	}
	return p
}

// bundleObjects returns the bundle objects of a bucket ({arch} stays).
func (c *Checker) bundleObjects(bucket string) []string {
	var out []string
	for _, k := range []string{"JOBVM_CACHE_BUNDLE", "JOBVM_VM_OTELCOL_BUNDLE"} {
		v := c.F.Get(k, "")
		b, obj, ok := strings.Cut(strings.TrimPrefix(v, "gs://"), "/")
		if ok && strings.HasPrefix(v, "gs://") && b == bucket && obj != "" {
			out = append(out, obj)
		}
	}
	return out
}

// wantBundleRead adds a warning when the member cannot read each boot
// bundle of the bucket. The module grants roles/storage.objectViewer with
// a condition on the bundle prefixes (TM-2), so a conditional binding
// counts when one of its startsWith prefixes covers the object.
func (c *Checker) wantBundleRead(ctx context.Context, p *repoSAProblems, bucket, member string, project []string) {
	const role = "roles/storage.objectViewer"
	why := "cannot read the boot bundles in gs://" + bucket + " (no cache server or collector)"
	if hasBucketRole(project, role) {
		return
	}
	var bp condPolicy
	if err := c.API.Get(ctx, storageAPI+"b/"+url.PathEscape(bucket)+"/iam?optionsRequestedPolicyVersion=3", &bp); err != nil {
		p.addWarn("", "cannot read the IAM policy of gs://%s: %v", bucket, err)
		return
	}
	for _, obj := range c.bundleObjects(bucket) {
		if !bp.canRead(member, bucket, obj) {
			p.addWarn("terraform apply with repo_service_accounts_grant_roles = true, or grant "+role+" on gs://"+bucket+" with a condition on the bundle prefixes", "%s", why)
			return
		}
	}
}

// canRead tells if a binding of the policy gives the member
// roles/storage.objectViewer (or a role that includes it) on the object.
// A condition counts only when it is a list of resource.name.startsWith
// tests joined with || and one prefix covers the object.
func (p *condPolicy) canRead(member, bucket, obj string) bool {
	full := "projects/_/buckets/" + bucket + "/objects/" + obj
	for _, b := range p.Bindings {
		if !slices.Contains(b.Members, member) || !hasBucketRole([]string{b.Role}, "roles/storage.objectViewer") {
			continue
		}
		if b.Condition == nil {
			return true
		}
		if conditionPrefixCovers(b.Condition.Expression, full) {
			return true
		}
	}
	return false
}

// conditionPrefixCovers tells if expr is only startsWith tests joined with
// || and one of the prefixes is a prefix of name.
func conditionPrefixCovers(expr, name string) bool {
	const call = "resource.name.startsWith(\""
	covered := false
	for _, part := range strings.Split(expr, "||") {
		part = strings.TrimSpace(part)
		rest, ok := strings.CutPrefix(part, call)
		if !ok {
			return false
		}
		prefix, ok := strings.CutSuffix(rest, "\")")
		if !ok || strings.ContainsAny(prefix, "\"\\") {
			return false
		}
		if prefix != "" && strings.HasPrefix(name, prefix) {
			covered = true
		}
	}
	return covered
}

// bundleBuckets returns the buckets of the boot bundles (cache server and
// collector), sorted, without duplicates.
func (c *Checker) bundleBuckets() []string {
	var out []string
	for _, k := range []string{"JOBVM_CACHE_BUNDLE", "JOBVM_VM_OTELCOL_BUNDLE"} {
		v := c.F.Get(k, "")
		b, _, ok := strings.Cut(strings.TrimPrefix(v, "gs://"), "/")
		if ok && strings.HasPrefix(v, "gs://") && b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	slices.Sort(out)
	return out
}

func (c *Checker) wantBucketRole(ctx context.Context, p *repoSAProblems, bucket, member string, project []string, role, why string) {
	if hasBucketRole(project, role) {
		return
	}
	var bp policy
	if err := c.API.Get(ctx, storageAPI+"b/"+url.PathEscape(bucket)+"/iam", &bp); err != nil {
		p.addWarn("", "cannot read the IAM policy of gs://%s: %v", bucket, err)
		return
	}
	if !hasBucketRole(bp.roles(member), role) {
		p.addWarn("terraform apply with repo_service_accounts_grant_roles = true, or grant "+role+" on gs://"+bucket, "%s", why)
	}
}

func (c *Checker) wantRepoRole(ctx context.Context, p *repoSAProblems, repo, member string, project []string, role, why string) {
	if hasRole(project, role) {
		return
	}
	var rp policy
	if err := c.API.Get(ctx, artifactAPI+repo+":getIamPolicy", &rp); err != nil {
		p.addWarn("", "cannot read the IAM policy of %s: %v", repo, err)
		return
	}
	if !hasRole(rp.roles(member), role) {
		p.addWarn("terraform apply with repo_service_accounts_grant_roles = true, or grant "+role+" on "+repo, "%s", why)
	}
}
