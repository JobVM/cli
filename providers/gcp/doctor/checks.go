// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/partial"
)

var memoMu sync.Mutex

// memo runs fn once per key for this Checker. Checks run in parallel and
// share some reads (the project IAM policy, the subnet).
func (c *Checker) memo(key string, fn func() (any, error)) (any, error) {
	memoMu.Lock()
	if c.memos == nil {
		c.memos = map[string]*memoEntry{}
	}
	e, ok := c.memos[key]
	if !ok {
		e = &memoEntry{}
		c.memos[key] = e
	}
	memoMu.Unlock()
	e.once.Do(func() { e.v, e.err = fn() })
	return e.v, e.err
}

type memoEntry struct {
	once sync.Once
	v    any
	err  error
}

// lastPart returns the text after the last "/".
func lastPart(s string) string {
	if i := strings.LastIndex(s, "/"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// --- APIs ---------------------------------------------------------------

// RequiredAPIs are the services that the Terraform module enables.
var RequiredAPIs = []string{
	"compute.googleapis.com", "run.googleapis.com", "cloudtasks.googleapis.com",
	"cloudscheduler.googleapis.com", "secretmanager.googleapis.com", "iam.googleapis.com",
	"storage.googleapis.com", "logging.googleapis.com",
}

func (c *Checker) apis(ctx context.Context) provider.Result {
	required := slices.Clone(RequiredAPIs)
	if c.F.Get("JOBVM_CACHE_KEYLESS", "") == "true" || c.F.Get("JOBVM_EBPF_UPLOAD_SIGNER", "") != "" {
		// The keyless cache and the upload policy of the per-job profile
		// files sign with IAM signBlob.
		required = append(required, "iamcredentials.googleapis.com")
	}
	if c.F.Get("JOBVM_CONSOLE_IAP_URL", "") != "" {
		required = append(required, "iap.googleapis.com")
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
		u := usageAPI + "projects/" + c.F.Project + "/services?filter=state:ENABLED&pageSize=200"
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := c.API.Get(ctx, u, &out); err != nil {
			return "", err
		}
		for _, s := range out.Services {
			on[s.Config.Name] = true
		}
		return out.Next, nil
	})
	if err != nil {
		return c.apiErr("list services", err)
	}
	var missing []string
	for _, a := range required {
		if !on[a] {
			missing = append(missing, a)
		}
	}
	if len(missing) > 0 {
		r := fail("gcloud services enable "+strings.Join(missing, " "), "%d of %d APIs off", len(missing), len(required))
		r.Details = missing
		return r
	}
	return pass("%d/%d required APIs on", len(required), len(required))
}

// --- Cloud Run ----------------------------------------------------------

func (c *Checker) run(ctx context.Context) provider.Result {
	f := c.F
	if f.Service == nil {
		if IsNotFound(f.ServiceErr) {
			// The doctor reads the region from main.tf only with --tf or
			// --dir: a wrong --region or --name is a frequent cause.
			return fail(fmt.Sprintf("check --region (now %s; the doctor default is us-central1; with --tf DIR the doctor reads it from DIR/main.tf) and --name (now %s). When both are correct, apply the install: run terraform apply in the folder from jobvm init or jobvm install", f.Region, f.Name),
				"service %s not found in %s", f.ServiceName(), f.Region)
		}
		return c.apiErr("get service", f.ServiceErr)
	}
	s := f.Service
	r := pass("%s ready, %s", f.ServiceName(), lastPart(s.LatestReadyRevision))
	if len(s.Template.Containers) > 0 {
		r.Details = append(r.Details, "image "+lastPart(s.Template.Containers[0].Image))
	}
	if s.TerminalCondition.State != "CONDITION_SUCCEEDED" {
		r = fail("see: gcloud run services describe "+f.ServiceName(), "service not ready: %s", core.Trunc(s.TerminalCondition.Message, 100))
	}
	var missing []string
	for _, k := range []string{"JOBVM_PROJECT", "JOBVM_TASKS_QUEUE", "JOBVM_TASKS_SA", "JOBVM_SERVICE_URL"} {
		if f.Env[k] == "" {
			missing = append(missing, k)
		}
	}
	if _, ok := f.Secrets["JOBVM_WEBHOOK_SECRET"]; !ok && f.Env["JOBVM_WEBHOOK_SECRET"] == "" {
		missing = append(missing, "JOBVM_WEBHOOK_SECRET")
	}
	if len(missing) > 0 {
		r.Status = core.Worse(r.Status, provider.Fail)
		r.Details = append(r.Details, "missing env: "+strings.Join(missing, " "))
		r.Fix = "deploy with the Terraform module; it sets these variables"
	}
	if u := f.Env["JOBVM_SERVICE_URL"]; u != "" && !slices.Contains(s.URLs, u) && u != s.URI {
		r.Status = core.Worse(r.Status, provider.Fail)
		r.Details = append(r.Details, "JOBVM_SERVICE_URL is not a URL of the service: "+u)
		r.Fix = "the OIDC audience is wrong; set JOBVM_SERVICE_URL to " + s.URI
	}
	if f.Env["JOBVM_ROLE"] == "console" {
		r.Status = core.Worse(r.Status, provider.Fail)
		r.Details = append(r.Details, "JOBVM_ROLE is \"console\" on the controller service: it trusts X-Goog-Authenticated-User-Email without IAP and refuses /webhook")
		if r.Fix == "" {
			r.Fix = "remove JOBVM_ROLE from " + f.ServiceName() + "; only " + f.ConsoleServiceName() + " behind IAP has JOBVM_ROLE=console"
		}
	}
	if f.Env["JOBVM_ALLOWED_OWNERS"] == "" {
		r.Status = core.Worse(r.Status, provider.Warn)
		r.Details = append(r.Details, "JOBVM_ALLOWED_OWNERS is empty: any GitHub owner can start VMs")
		if r.Fix == "" {
			r.Fix = "set allowed_owners in the module"
		}
	}
	if p := f.Env["JOBVM_ALLOWED_PUBLIC_REPOS"]; p != "" {
		r.Status = core.Worse(r.Status, provider.Warn)
		if f.Env["JOBVM_FORK_PRS"] == "true" {
			r.Details = append(r.Details, "public repositories can start VMs: "+p+"; fork pull requests run under the fork rules in: "+f.Env["JOBVM_FORK_PRS_REPOS"]+" (fork_prs)")
			if r.Fix == "" {
				r.Fix = "keep fork_prs = false unless a public repository needs fork pull requests"
			}
		} else {
			r.Details = append(r.Details, "public repositories can start VMs: "+p+" (fork pull requests stay refused)")
			if r.Fix == "" {
				r.Fix = "keep allowed_public_repos empty unless a public repository needs these runners"
			}
		}
	}
	// The image source (the release process notes). A tag of the
	// public image can move; the module pins the digest.
	if len(s.Template.Containers) > 0 {
		src := ClassifyImage(s.Template.Containers[0].Image)
		r.Details = append(r.Details, "image source: "+src.String())
		if src.Public && src.Digest == "" {
			r.Status = core.Worse(r.Status, provider.Warn)
			if r.Fix == "" {
				r.Fix = "remove controller_image from main.tf: the module release pins the public image by digest (or set IMAGE@sha256:...)"
			}
		}
	}
	return r
}

func (c *Checker) runStatus(ctx context.Context) provider.Result {
	u := c.F.ControllerURL()
	if u == "" {
		return skip("controller URL unknown")
	}
	code, d, err := StatusOK(ctx, c.HTTP, u)
	if err != nil {
		return fail(fmt.Sprintf("run gcloud run services describe %s --project %s --region %s and check the ingress setting", c.F.ServiceName(), c.F.Project, c.F.Region), "GET /status: %v", core.Trunc(err.Error(), 80))
	}
	if code != http.StatusOK {
		return fail(fmt.Sprintf("run gcloud run services logs read %s --project %s --region %s", c.F.ServiceName(), c.F.Project, c.F.Region), "GET /status: HTTP %d", code)
	}
	r := pass("HTTP 200 in %dms", d.Milliseconds())
	if d > 5*time.Second {
		r.Details = append(r.Details, "slow answer: cold start (min instances 0)")
	}
	return r
}

// --- IAM ----------------------------------------------------------------

type policy struct {
	Bindings []struct {
		Role      string   `json:"role"`
		Members   []string `json:"members"`
		Condition *struct {
			Title string `json:"title"`
		} `json:"condition"`
	} `json:"bindings"`
}

// roles returns the roles of a member (unconditional bindings only).
func (p *policy) roles(member string) []string {
	var out []string
	for _, b := range p.Bindings {
		if b.Condition != nil {
			continue
		}
		if slices.Contains(b.Members, member) {
			out = append(out, b.Role)
		}
	}
	sort.Strings(out)
	return out
}

// narrowCompute tells if the member has the two custom roles of
// narrow_compute_iam (terraform/narrow_compute_iam.tf): the role
// NAME_controller_compute without a condition (project) and the role
// NAME_controller_compute_named with a condition (named). Together they
// replace roles/compute.instanceAdmin.v1.
func (p *policy) narrowCompute(member string) (project, named bool) {
	for _, b := range p.Bindings {
		if !strings.Contains(b.Role, "/roles/") || !slices.Contains(b.Members, member) {
			continue
		}
		switch {
		case strings.HasSuffix(b.Role, "_controller_compute") && b.Condition == nil:
			project = true
		case strings.HasSuffix(b.Role, "_controller_compute_named") && b.Condition != nil:
			named = true
		}
	}
	return project, named
}

// implied lists roles that include a wanted role.
var implied = map[string][]string{
	"roles/compute.instanceAdmin.v1":     {"roles/compute.admin"},
	"roles/cloudtasks.enqueuer":          {"roles/cloudtasks.admin"},
	"roles/logging.logWriter":            {"roles/logging.admin"},
	"roles/monitoring.metricWriter":      {"roles/monitoring.editor", "roles/monitoring.admin"},
	"roles/iam.serviceAccountUser":       {"roles/iam.serviceAccountAdmin"},
	"roles/secretmanager.secretAccessor": {"roles/secretmanager.admin"},
	"roles/artifactregistry.reader":      {"roles/artifactregistry.writer", "roles/artifactregistry.repoAdmin", "roles/artifactregistry.admin"},
	"roles/artifactregistry.writer":      {"roles/artifactregistry.repoAdmin", "roles/artifactregistry.admin"},
}

func hasRole(have []string, want string) bool {
	if slices.Contains(have, want) || slices.Contains(have, "roles/owner") || slices.Contains(have, "roles/editor") {
		return true
	}
	for _, r := range implied[want] {
		if slices.Contains(have, r) {
			return true
		}
	}
	return false
}

func (c *Checker) projectPolicy(ctx context.Context) (*policy, error) {
	v, err := c.memo("project-policy", func() (any, error) {
		var p policy
		// Version 3: a version 1 policy hides the conditions and gives a
		// conditional binding the role name ROLE_withcond_HASH.
		err := c.API.Post(ctx, crmAPI+"projects/"+c.F.Project+":getIamPolicy",
			map[string]any{"options": map[string]any{"requestedPolicyVersion": 3}}, &p)
		return &p, err
	})
	if err != nil {
		return nil, err
	}
	return v.(*policy), nil
}

func (c *Checker) saPolicy(ctx context.Context, email string) (*policy, error) {
	var p policy
	err := c.API.Post(ctx, iamAPI+"projects/"+c.F.Project+"/serviceAccounts/"+email+":getIamPolicy", map[string]any{}, &p)
	return &p, err
}

func (c *Checker) saExists(ctx context.Context, email string) (bool, bool, error) {
	var sa struct {
		Email    string `json:"email"`
		Disabled bool   `json:"disabled"`
	}
	err := c.API.Get(ctx, iamAPI+"projects/"+c.F.Project+"/serviceAccounts/"+email, &sa)
	if IsNotFound(err) {
		return false, false, nil
	}
	return err == nil, sa.Disabled, err
}

func (c *Checker) saController(ctx context.Context) provider.Result {
	sa := c.F.ControllerSA()
	ok, disabled, err := c.saExists(ctx, sa)
	if err != nil {
		return c.apiErr("get service account "+sa, err)
	}
	if !ok {
		return fail("terraform apply", "%s not found", sa)
	}
	if disabled {
		return fail("gcloud iam service-accounts enable "+sa, "%s is disabled", sa)
	}
	p, err := c.projectPolicy(ctx)
	if err != nil {
		return c.apiErr("project IAM policy", err)
	}
	have := p.roles("serviceAccount:" + sa)
	narrowProject, narrowNamed := p.narrowCompute("serviceAccount:" + sa)
	var missing []string
	for _, want := range []string{"roles/compute.instanceAdmin.v1", "roles/cloudtasks.enqueuer", "roles/logging.logWriter"} {
		if want == "roles/compute.instanceAdmin.v1" && narrowProject && narrowNamed {
			continue // narrow_compute_iam
		}
		if !hasRole(have, want) {
			missing = append(missing, want)
		}
	}
	r := pass("%s has the project roles", strings.Split(sa, "@")[0])
	r.Details = []string{"roles: " + strings.Join(have, " ")}
	if len(missing) > 0 {
		r = fail("grant: "+strings.Join(missing, " "), "controller lacks %s", strings.Join(missing, ", "))
	}
	switch {
	case narrowProject && narrowNamed:
		r.Details = append(r.Details, "narrow Compute IAM: the custom roles NAME_controller_compute and NAME_controller_compute_named (with a condition)")
	case narrowProject || narrowNamed:
		r.Details = append(r.Details, "narrow Compute IAM: only one of the custom roles NAME_controller_compute and NAME_controller_compute_named (with a condition); run terraform apply")
	}
	// actAs on the runner SA (to attach it to VMs) and on itself (OIDC tokens).
	for _, target := range []string{c.F.RunnerSA(), sa} {
		if hasRole(have, "roles/iam.serviceAccountUser") {
			break
		}
		sp, err := c.saPolicy(ctx, target)
		if err != nil {
			if IsNotFound(err) {
				continue
			}
			r.Details = append(r.Details, r.ReadErrors.Line("IAM policy of "+target+": "+err.Error()))
			if x := c.apiErr("IAM policy of "+target, err); r.Status != provider.Fail {
				// A refused read proves nothing: SKIP.
				r.Status, r.Reason, r.Fix = provider.Warn, "the IAM policy of "+target+" was not read", fixRead
				if x.Status == provider.Skip {
					r.Status, r.Reason, r.Fix = x.Status, x.Reason, x.Fix
				}
			}
			continue
		}
		if !hasRole(sp.roles("serviceAccount:"+sa), "roles/iam.serviceAccountUser") {
			if r.Status != provider.Fail {
				r.Status, r.Reason = provider.Fail, "the controller has no roles/iam.serviceAccountUser on "+target
			}
			r.Details = append(r.Details, "no serviceAccountUser on "+target)
			r.Fix = "grant roles/iam.serviceAccountUser on " + target + " to the controller"
		}
	}
	return r
}

// riskyRunnerRoles are project roles that a CI job must not get.
var riskyRunnerRoles = []string{"roles/owner", "roles/editor", "roles/compute.admin", "roles/compute.instanceAdmin.v1",
	"roles/iam.serviceAccountUser", "roles/iam.serviceAccountTokenCreator", "roles/storage.admin", "roles/secretmanager.secretAccessor"}

func (c *Checker) saRunner(ctx context.Context) provider.Result {
	sa := c.F.RunnerSA()
	ok, disabled, err := c.saExists(ctx, sa)
	if err != nil {
		return c.apiErr("get service account "+sa, err)
	}
	if !ok {
		return fail("terraform apply", "%s not found", sa)
	}
	if disabled {
		return fail("gcloud iam service-accounts enable "+sa, "%s is disabled", sa)
	}
	p, err := c.projectPolicy(ctx)
	if err != nil {
		return c.apiErr("project IAM policy", err)
	}
	have := p.roles("serviceAccount:" + sa)
	r := pass("%s has log and metric roles only", strings.Split(sa, "@")[0])
	r.Details = []string{"roles: " + strings.Join(have, " ")}
	var missing, risky []string
	for _, want := range []string{"roles/logging.logWriter", "roles/monitoring.metricWriter"} {
		if !hasRole(have, want) {
			missing = append(missing, want)
		}
	}
	for _, h := range have {
		if slices.Contains(riskyRunnerRoles, h) {
			risky = append(risky, h)
		}
	}
	if len(missing) > 0 {
		r = warn("grant "+strings.Join(missing, " "), "runner lacks %s (no VM logs or metrics)", strings.Join(missing, ", "))
		r.Details = []string{"roles: " + strings.Join(have, " ")}
	}
	if len(risky) > 0 {
		r.Status = provider.Fail
		r.Reason = "CI jobs get broad roles: " + strings.Join(risky, ", ")
		r.Fix = "remove these roles from the runner service account"
	}
	return r
}

// --- Cloud Tasks --------------------------------------------------------

// Task is one Cloud Tasks task (without the body).
type Task struct {
	Name          string    `json:"name"`
	CreateTime    time.Time `json:"createTime"`
	ScheduleTime  time.Time `json:"scheduleTime"`
	DispatchCount int       `json:"dispatchCount"`
	LastAttempt   *struct {
		ResponseStatus *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"responseStatus"`
	} `json:"lastAttempt"`
}

// maxTaskPages is the most pages of ListTasks: 5000 tasks.
const maxTaskPages = 50

// ListTasks returns the tasks in the queue. With an error, it returns the
// tasks that it read: more than maxTaskPages pages give the first 5000 tasks
// and pages.ErrIncomplete.
func ListTasks(ctx context.Context, api API, queue string) ([]Task, error) {
	var all []Task
	err := pages.Each(maxTaskPages, func(tok string) (string, error) {
		var out struct {
			Tasks []Task `json:"tasks"`
			Next  string `json:"nextPageToken"`
		}
		u := tasksAPI + queue + "/tasks?pageSize=100"
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := api.Get(ctx, u, &out); err != nil {
			return "", err
		}
		all = append(all, out.Tasks...)
		return out.Next, nil
	})
	return all, err
}

// atLeast is the text before a number of tasks of a list that is not
// complete.
func atLeast(err error) string {
	if err != nil {
		return "at least "
	}
	return ""
}

// canEnqueue tells if the controller can add a task to the queue q.
// unread is not empty when the check cannot tell: it has the refused
// read. A refused read is no proof that the right is missing: the console
// runs the check as the controller account, which cannot read the IAM
// policies. There the check asks Cloud Tasks for the permissions of the
// caller (testIamPermissions). That call needs no role.
func (c *Checker) canEnqueue(ctx context.Context, q string) (can bool, unread string) {
	if c.Self {
		const perm = "cloudtasks.tasks.create"
		var out struct {
			Permissions []string `json:"permissions"`
		}
		if err := c.API.Post(ctx, tasksAPI+q+":testIamPermissions", map[string]any{"permissions": []string{perm}}, &out); err == nil {
			return slices.Contains(out.Permissions, perm), ""
		}
	}
	sa := "serviceAccount:" + c.F.ControllerSA()
	pp, perr := c.projectPolicy(ctx)
	if perr == nil && hasRole(pp.roles(sa), "roles/cloudtasks.enqueuer") {
		return true, ""
	}
	var qp policy
	qerr := c.API.Post(ctx, tasksAPI+q+":getIamPolicy", map[string]any{}, &qp)
	switch {
	case qerr == nil && hasRole(qp.roles(sa), "roles/cloudtasks.enqueuer"):
		return true, ""
	case perr != nil:
		return false, "cannot read the project IAM policy (" + core.Trunc(perr.Error(), 100) + ")"
	case qerr != nil:
		return false, "cannot read the IAM policy of the queue (" + core.Trunc(qerr.Error(), 100) + ")"
	}
	return false, ""
}

// tasks checks each launch queue (JOBVM_TASKS_QUEUE has one for each
// shard). The status, the reason and the fix are those of the worst queue.
func (c *Checker) tasks(ctx context.Context) provider.Result {
	qs := c.F.Queues()
	if len(qs) == 1 {
		return c.launchQueue(ctx, qs[0])
	}
	r := pass("%d launch queues RUNNING, controller can enqueue", len(qs))
	// Two calls or more for each queue, and 16 queues by default: read the
	// queues at the same time. One after the other took 16 s.
	rs := make([]provider.Result, len(qs))
	together(len(qs), func(i int) { rs[i] = c.launchQueue(ctx, qs[i]) })
	for i, q := range qs {
		x := rs[i]
		if s := core.Worse(r.Status, x.Status); s != r.Status {
			r.Status, r.Reason, r.Fix = s, x.Reason, x.Fix
		}
		for _, d := range x.Details {
			line := lastPart(q) + ": " + d
			if slices.Contains(x.ReadErrors, d) {
				r.ReadErrors.Line(line)
			}
			r.Details = append(r.Details, line)
		}
	}
	return r
}

func (c *Checker) launchQueue(ctx context.Context, q string) provider.Result {
	var queue struct {
		State string `json:"state"`
	}
	if err := c.API.Get(ctx, tasksAPI+q, &queue); err != nil {
		if IsNotFound(err) {
			return fail("terraform apply", "queue %s not found", lastPart(q))
		}
		return c.apiErr("get queue", err)
	}
	r := pass("queue %s %s, controller can enqueue", lastPart(q), queue.State)
	if queue.State != "RUNNING" {
		r = fail("gcloud tasks queues resume "+lastPart(q), "queue %s is %s", lastPart(q), queue.State)
	}
	// Enqueue right: project roles or queue roles of the controller.
	can, unread := c.canEnqueue(ctx, q)
	switch {
	case can:
	case unread != "":
		r.Status = core.Worse(r.Status, provider.Skip)
		r.Reason = fmt.Sprintf("queue %s is %s; the enqueue right of the controller is not checked: %s", lastPart(q), queue.State, unread)
	default:
		r.Status = provider.Fail
		r.Reason = "controller cannot enqueue to " + lastPart(q)
		r.Fix = "grant roles/cloudtasks.enqueuer to " + c.F.ControllerSA()
	}
	tasks, err := ListTasks(ctx, c.API, q)
	if err != nil {
		r.Details = append(r.Details, r.ReadErrors.Line("list tasks: "+err.Error()))
		if len(tasks) == 0 && !errors.Is(err, pages.ErrIncomplete) {
			return r
		}
		if r.Status != provider.Fail { // a part of the tasks is never a PASS
			r.Status = provider.Warn
			r.Reason = fmt.Sprintf("the check cannot read all tasks of the queue %s (at least %d)", lastPart(q), len(tasks))
			r.Fix = c.taskFix()
		}
	}
	now := c.now()
	stuck := 0
	for _, t := range tasks {
		if t.DispatchCount >= 3 || now.Sub(t.CreateTime) > 30*time.Minute {
			stuck++
			msg := ""
			if t.LastAttempt != nil && t.LastAttempt.ResponseStatus != nil {
				msg = core.Trunc(t.LastAttempt.ResponseStatus.Message, 60)
			}
			if stuck <= 5 {
				r.Details = append(r.Details, fmt.Sprintf("%s: %d tries, age %s %s", lastPart(t.Name), t.DispatchCount, core.Short(now.Sub(t.CreateTime)), msg))
			}
		}
	}
	r.Details = append(r.Details, fmt.Sprintf("%s%d tasks in queue, %d retried 3+ times or older than 30m", atLeast(err), len(tasks), stuck))
	if stuck > 0 {
		if r.Status != provider.Fail {
			r.Status = provider.Warn
			r.Reason = fmt.Sprintf("%s%d tasks of the queue %s failed 3 times or more, or wait for more than 30 minutes", atLeast(err), stuck, lastPart(q))
			r.Fix = c.taskFix()
		}
	}
	return r
}

// taskFix tells how to find the reason of tasks that fail.
func (c *Checker) taskFix() string {
	return "read the errors of the controller (the check gcp.errors), or run gcloud run services logs read " + c.F.ServiceName() +
		" --project " + c.F.Project + " --region " + c.F.Region + " --limit 100. A queue tries a failed task again by itself"
}

// --- Secrets ------------------------------------------------------------

func (c *Checker) secrets(ctx context.Context) provider.Result {
	refs := map[string]SecretRef{}
	for k, v := range c.F.Secrets {
		refs[k] = v
	}
	if len(refs) == 0 {
		refs["JOBVM_WEBHOOK_SECRET"] = SecretRef{Secret: c.F.Name + "-webhook-secret", Version: "latest"}
	}
	keys := make([]string, 0, len(refs))
	for k := range refs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	r := pass("%d secrets have enabled versions", len(keys))
	sa := "serviceAccount:" + c.F.ControllerSA()
	projRoles := []string{}
	if p, err := c.projectPolicy(ctx); err == nil {
		projRoles = p.roles(sa)
	}
	bad, unread := 0, 0
	var readFail provider.Result
	for _, k := range keys {
		ref := refs[k]
		path := c.F.secretPath(ref)
		var out struct {
			Versions []struct {
				Name       string    `json:"name"`
				CreateTime time.Time `json:"createTime"`
			} `json:"versions"`
		}
		err := c.API.Get(ctx, secretsAPI+path+"/versions?filter=state:ENABLED&pageSize=100", &out)
		switch {
		case IsNotFound(err):
			bad++
			r.Status = provider.Fail
			r.Details = append(r.Details, fmt.Sprintf("%s: secret %s not found", k, lastPart(path)))
			r.Items = append(r.Items, core.FactItem(provider.High, r.Details[len(r.Details)-1]))
			continue
		case err != nil:
			// A refused read proves nothing: SKIP.
			unread++
			if x := c.apiErr("secret "+lastPart(path), err); readFail.Status != provider.Warn {
				readFail = x
				if x.Status == provider.Fail {
					readFail.Status, readFail.Fix = provider.Warn, fixRead
				}
			}
			r.Details = append(r.Details, r.ReadErrors.Line(fmt.Sprintf("%s: %v", k, err)))
			continue
		case len(out.Versions) == 0:
			bad++
			r.Status = provider.Fail
			r.Details = append(r.Details, fmt.Sprintf("%s: %s has no enabled version", k, lastPart(path)))
			r.Items = append(r.Items, core.FactItem(provider.High, r.Details[len(r.Details)-1]))
			continue
		}
		newest := out.Versions[0].CreateTime
		for _, v := range out.Versions {
			if v.CreateTime.After(newest) {
				newest = v.CreateTime
			}
		}
		line := fmt.Sprintf("%s: %s, %d versions, newest %s ago", k, lastPart(path), len(out.Versions), core.Short(c.now().Sub(newest)))
		if !hasRole(projRoles, "roles/secretmanager.secretAccessor") {
			var sp policy
			if err := c.API.Post(ctx, secretsAPI+path+":getIamPolicy", map[string]any{}, &sp); err == nil &&
				!hasRole(sp.roles(sa), "roles/secretmanager.secretAccessor") {
				bad++
				r.Status = provider.Fail
				line += "; controller cannot read it"
				r.Items = append(r.Items, provider.Item{Name: k, Problem: "The controller cannot read " + lastPart(path) + ".", Severity: provider.High})
			}
		}
		r.Details = append(r.Details, line)
	}
	if unread > 0 && bad == 0 {
		r.Status, r.Reason, r.Fix = readFail.Status, fmt.Sprintf("%d of %d secrets not read; %s", unread, len(keys), readFail.Reason), readFail.Fix
	}
	if bad > 0 {
		r.Reason = fmt.Sprintf("%d of %d secrets have a problem", bad, len(keys))
		r.Fix = "add a version (gcloud secrets versions add) or grant secretAccessor"
	}
	return r
}

// --- Network ------------------------------------------------------------

type subnet struct {
	SelfLink              string `json:"selfLink"`
	Name                  string `json:"name"`
	Network               string `json:"network"`
	IPCidrRange           string `json:"ipCidrRange"`
	PrivateIPGoogleAccess bool   `json:"privateIpGoogleAccess"`
}

func (c *Checker) subnetPath() string {
	s := c.F.Get("JOBVM_SUBNETWORK", fmt.Sprintf("projects/%s/regions/%s/subnetworks/%s-runners", c.F.Project, c.F.Region, c.F.Name))
	s = strings.TrimPrefix(s, "https://www.googleapis.com/compute/v1/")
	return strings.TrimPrefix(s, computeAPI)
}

func (c *Checker) getSubnet(ctx context.Context) (*subnet, error) {
	v, err := c.memo("subnet", func() (any, error) {
		var s subnet
		err := c.API.Get(ctx, computeAPI+c.subnetPath(), &s)
		return &s, err
	})
	if err != nil {
		return nil, err
	}
	return v.(*subnet), nil
}

// netProject returns the project of a network or subnet path.
func netProject(link string) string {
	parts := strings.Split(link, "/")
	for i, p := range parts {
		if p == "projects" && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}

// egressMode returns the egress mode from the controller env:
// external_ip, nat, managed_proxy, self_nat, proxy or existing. An install from
// before JOBVM_EGRESS gives nat, external_ip or proxy.
func (c *Checker) egressMode() string {
	if m := strings.TrimSpace(c.F.Env["JOBVM_EGRESS"]); m != "" {
		return m
	}
	switch {
	case c.F.Env["JOBVM_HTTP_PROXY"] != "":
		return "proxy"
	case c.F.Env["JOBVM_EXTERNAL_IP"] == "true":
		return "external_ip"
	case c.F.Service == nil:
		// No controller found: plan for the module default of a new network.
		return "external_ip"
	}
	return "nat"
}

// privateSelfNAT tells that the install gives VMs external IPs and has NAT
// VMs for private=true jobs (Terraform private_egress = self_nat).
func (c *Checker) privateSelfNAT() bool {
	return c.egressMode() == "external_ip" && strings.TrimSpace(c.F.Env["JOBVM_PRIVATE_EGRESS"]) == "self_nat"
}

// hasNATVMs tells that the install has self-managed NAT VMs: egress =
// self_nat, or private_egress = self_nat.
func (c *Checker) hasNATVMs() bool { return c.egressMode() == "self_nat" || c.privateSelfNAT() }

func (c *Checker) subnet(ctx context.Context) provider.Result {
	s, err := c.getSubnet(ctx)
	if err != nil {
		if IsNotFound(err) {
			return fail("check JOBVM_SUBNETWORK / existing_subnetwork", "subnet %s not found", c.subnetPath())
		}
		return c.apiErr("get subnet", err)
	}
	r := pass("%s %s in %s, Private Google Access on", s.Name, s.IPCidrRange, lastPart(s.Network))
	if !s.PrivateIPGoogleAccess {
		fix := "gcloud compute networks subnets update " + s.Name + " --enable-private-ip-google-access"
		if m := c.egressMode(); m == "proxy" || m == "managed_proxy" {
			return fail(fix, "%s has no Private Google Access; with %s egress the cache and Google APIs fail", s.Name, m)
		}
		if c.egressMode() == "self_nat" {
			return warn(fix, "%s has no Private Google Access; with self_nat egress, Google API traffic goes through the NAT VMs", s.Name)
		}
		return warn(fix, "%s has no Private Google Access; Google API traffic uses NAT", s.Name)
	}
	return r
}

type nat struct {
	Name                          string `json:"name"`
	SourceSubnetworkIPRangesToNat string `json:"sourceSubnetworkIpRangesToNat"`
	Subnetworks                   []struct {
		Name string `json:"name"`
	} `json:"subnetworks"`
	MinPortsPerVM               int      `json:"minPortsPerVm"`
	EnableDynamicPortAllocation bool     `json:"enableDynamicPortAllocation"`
	NatIPAllocateOption         string   `json:"natIpAllocateOption"`
	NatIPs                      []string `json:"natIps"`
	// TCPTimeWait is the configured TCP TIME_WAIT timeout. The API
	// leaves it out when nobody set it. EffectiveTCPTimeWait is the value
	// that the gateway uses (the API gives it on a read).
	TCPTimeWait          *int `json:"tcpTimeWaitTimeoutSec"`
	EffectiveTCPTimeWait *int `json:"effectiveTcpTimeWaitTimeoutSec"`
}

// NATTimeWaitMax is the largest TCP TIME_WAIT timeout of a Cloud NAT
// gateway that the doctor accepts. The module sets 30 s. A closed
// connection holds its NAT port for this time.
const NATTimeWaitMax = 30

// natAPIDefaultTimeWait is the TIME_WAIT timeout of the API reference
// when the gateway has no value.
const natAPIDefaultTimeWait = 120

// timeWait returns the TCP TIME_WAIT timeout of the gateway in seconds.
// known is false when the read gave no value: the API default is then
// 120 s.
func (n nat) timeWait() (sec int, known bool) {
	switch {
	case n.EffectiveTCPTimeWait != nil && *n.EffectiveTCPTimeWait > 0:
		return *n.EffectiveTCPTimeWait, true
	case n.TCPTimeWait != nil && *n.TCPTimeWait > 0:
		return *n.TCPTimeWait, true
	}
	return natAPIDefaultTimeWait, false
}

// timeWaitProblem returns a short text when the TIME_WAIT timeout of the
// gateway is more than NATTimeWaitMax or unknown. Else it returns "".
func (n nat) timeWaitProblem(ports int) string {
	sec, known := n.timeWait()
	if known && sec <= NATTimeWaitMax {
		return ""
	}
	val := fmt.Sprintf("%d s", sec)
	if !known {
		val = fmt.Sprintf("not set (API default %d s)", natAPIDefaultTimeWait)
	}
	return fmt.Sprintf("NAT %s TCP TIME_WAIT timeout is %s; a closed connection holds its port that long, so more than %d new connections of one VM to one destination in that time get dropped SYNs",
		n.Name, val, ports)
}

// timeWaitFix is the fix for a TIME_WAIT timeout that is too long.
func (c *Checker) timeWaitFix(router, gateway, region string) string {
	if c.egressMode() == "existing" {
		return fmt.Sprintf("set the TCP TIME_WAIT timeout of your NAT to 30 s: gcloud compute routers nats update %s --router=%s --region=%s --tcp-time-wait-timeout=30s", gateway, router, region)
	}
	return "run terraform apply (the module sets tcp_time_wait_timeout_sec = 30)"
}

func sameLink(a, b string) bool {
	trim := func(s string) string {
		if i := strings.Index(s, "projects/"); i >= 0 {
			return s[i:]
		}
		return s
	}
	return trim(a) == trim(b)
}

func (c *Checker) egress(ctx context.Context) provider.Result {
	s, err := c.getSubnet(ctx)
	if err != nil {
		return skip("subnet unknown: %v", err)
	}
	switch c.egressMode() {
	case "external_ip":
		if c.privateSelfNAT() {
			// private_egress = self_nat: the NAT VMs and routes for private=true jobs.
			r := c.selfNATEgress(ctx, s)
			r.Reason = "external IP per VM; private=true jobs: " + r.Reason
			r.Details = append([]string{"each VM of a public job uses one IN_USE_ADDRESSES quota unit"}, r.Details...)
			return r
		}
		r := pass("external IP per VM (no NAT)")
		r.Details = []string{"each VM uses one IN_USE_ADDRESSES quota unit",
			"no private egress: a job with private=true fails fast (set private_egress = \"self_nat\" for fixed egress IPs)"}
		return r
	case "proxy":
		return c.proxyEgress(ctx, s)
	case "managed_proxy":
		return c.managedProxyEgress(ctx, s)
	case "self_nat":
		return c.selfNATEgress(ctx, s)
	}
	var routers struct {
		Items []struct {
			Name    string `json:"name"`
			Network string `json:"network"`
			Nats    []nat  `json:"nats"`
		} `json:"items"`
	}
	proj := netProject(s.SelfLink)
	if proj == "" {
		proj = netProject(c.subnetPath())
	}
	if err := c.API.Get(ctx, fmt.Sprintf("%sprojects/%s/regions/%s/routers", computeAPI, proj, c.F.Region), &routers); err != nil {
		return c.apiErr("list routers", err)
	}
	for _, rt := range routers.Items {
		if !sameLink(rt.Network, s.Network) {
			continue
		}
		for _, n := range rt.Nats {
			covers := strings.HasPrefix(n.SourceSubnetworkIPRangesToNat, "ALL_SUBNETWORKS")
			for _, sn := range n.Subnetworks {
				if sameLink(sn.Name, s.SelfLink) || lastPart(sn.Name) == s.Name {
					covers = true
				}
			}
			if !covers {
				continue
			}
			ports := n.MinPortsPerVM
			if ports == 0 {
				ports = 64
			}
			tw, known := n.timeWait()
			twText := fmt.Sprintf("TCP TIME_WAIT %d s", tw)
			if !known {
				twText = fmt.Sprintf("TCP TIME_WAIT not set (API default %d s)", natAPIDefaultTimeWait)
			}
			details := []string{fmt.Sprintf("IPs: %s (%d fixed)", strings.ToLower(n.NatIPAllocateOption), len(n.NatIPs)), twText}
			var reasons, fixes []string
			switch {
			case n.EnableDynamicPortAllocation:
				reasons = append(reasons, fmt.Sprintf("NAT %s uses dynamic ports; new VMs lost egress up to 24s (e2e)", n.Name))
				fixes = append(fixes, "set enable_dynamic_port_allocation=false, min_ports_per_vm=1024")
			case ports < 1024:
				reasons = append(reasons, fmt.Sprintf("NAT %s gives %d ports per VM; the runner opens many connections", n.Name, ports))
				fixes = append(fixes, "set min_ports_per_vm to 1024")
			}
			if p := n.timeWaitProblem(ports); p != "" {
				reasons = append(reasons, p)
				fixes = append(fixes, c.timeWaitFix(rt.Name, n.Name, c.F.Region))
			}
			if len(reasons) > 0 {
				r := warn(strings.Join(fixes, "; "), "%s", strings.Join(reasons, "; "))
				r.Items, r.Steps = core.FactItems(provider.Medium, reasons...), fixes
				r.Details = details
				return r
			}
			r := pass("Cloud NAT %s/%s, static ports, %d per VM, TIME_WAIT %d s", rt.Name, n.Name, ports, tw)
			r.Details = details
			return r
		}
	}
	if c.egressMode() == "existing" {
		return warn("check that the network has egress (your NAT or appliance); the check gcp.egress cannot see it",
			"egress existing: no Cloud NAT covers %s; not verified", s.Name)
	}
	return fail("add Cloud NAT, or use egress=external_ip or egress=managed_proxy", "no Cloud NAT covers %s; no external IP, no proxy: VMs cannot reach GitHub", s.Name)
}

type instance struct {
	Name              string            `json:"name"`
	Zone              string            `json:"zone"`
	Status            string            `json:"status"`
	CreationTimestamp time.Time         `json:"creationTimestamp"`
	MachineType       string            `json:"machineType"`
	Labels            map[string]string `json:"labels"`
	Tags              struct {
		Items []string `json:"items"`
	} `json:"tags"`
	Scheduling struct {
		ProvisioningModel string `json:"provisioningModel"`
		Preemptible       bool   `json:"preemptible"`
	} `json:"scheduling"`
	NetworkInterfaces []struct {
		NetworkIP     string `json:"networkIP"`
		Subnetwork    string `json:"subnetwork"`
		Network       string `json:"network"`
		AccessConfigs []struct {
			NatIP string `json:"natIP"`
		} `json:"accessConfigs"`
	} `json:"networkInterfaces"`
}

// listInstances returns the instances of a project. filter is a Compute
// API filter. silent has the zones that gave no answer, in all regions: the
// list has no instance of them.
func listInstances(ctx context.Context, api API, project, filter string) (all []instance, silent []string, err error) {
	return listInstanceFields(ctx, api, project, filter, "")
}

// listInstanceFields is listInstances with a fields mask of the API; "":
// all fields. The other fields of the instances are then empty.
func listInstanceFields(ctx context.Context, api API, project, filter, fields string) (all []instance, silent []string, err error) {
	type warning struct {
		Code string `json:"code"`
	}
	err = pages.Each(maxListPages, func(tok string) (string, error) {
		var out struct {
			Items map[string]struct {
				Instances []instance `json:"instances"`
				Warning   warning    `json:"warning"`
			} `json:"items"`
			Next         string   `json:"nextPageToken"`
			Unreachables []string `json:"unreachables"`
			Warning      warning  `json:"warning"`
		}
		u := computeAPI + "projects/" + project + "/aggregated/instances?maxResults=500&returnPartialSuccess=true"
		if filter != "" {
			u += "&filter=" + url.QueryEscape(filter)
		}
		if fields != "" {
			u += "&fields=" + url.QueryEscape(fields)
		}
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := api.Get(ctx, u, &out); err != nil {
			return "", err
		}
		p := partial.Page{Unreachables: out.Unreachables, Warning: out.Warning.Code, Zones: map[string]string{}}
		for z, v := range out.Items {
			all = append(all, v.Instances...)
			p.Zones[z] = v.Warning.Code
		}
		silent = partial.Merge(silent, p.Silent(func(string) bool { return true }))
		return out.Next, nil
	})
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all, silent, nil
}

// inRegion returns the names of silent that can have VMs of the region.
func inRegion(silent []string, region string) []string {
	return slices.DeleteFunc(slices.Clone(silent), func(s string) bool { return region != "" && !partial.InRegion(s, region) })
}

type firewall struct {
	Name         string   `json:"name"`
	Network      string   `json:"network"`
	Direction    string   `json:"direction"`
	Priority     int      `json:"priority"`
	Disabled     bool     `json:"disabled"`
	SourceRanges []string `json:"sourceRanges"`
	DestRanges   []string `json:"destinationRanges"`
	TargetTags   []string `json:"targetTags"`
	TargetSAs    []string `json:"targetServiceAccounts"`
	Allowed      []rule   `json:"allowed"`
	Denied       []rule   `json:"denied"`
}

type rule struct {
	Protocol string   `json:"IPProtocol"`
	Ports    []string `json:"ports"`
}

func (r rule) String() string {
	if len(r.Ports) == 0 {
		return r.Protocol
	}
	return r.Protocol + ":" + strings.Join(r.Ports, ",")
}

func (c *Checker) firewalls(ctx context.Context, s *subnet) ([]firewall, error) {
	v, err := c.memo("firewalls", func() (any, error) {
		var out struct {
			Items []firewall `json:"items"`
		}
		proj := netProject(s.Network)
		if err := c.API.Get(ctx, computeAPI+"projects/"+proj+"/global/firewalls?maxResults=500", &out); err != nil {
			return nil, err
		}
		var mine []firewall
		for _, f := range out.Items {
			if sameLink(f.Network, s.Network) && !f.Disabled {
				mine = append(mine, f)
			}
		}
		return mine, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]firewall), nil
}

func (f firewall) appliesTo(tags []string, sa string) bool {
	if len(f.TargetTags) == 0 && len(f.TargetSAs) == 0 {
		return true
	}
	for _, t := range f.TargetTags {
		if slices.Contains(tags, t) {
			return true
		}
	}
	return slices.Contains(f.TargetSAs, sa)
}

func (c *Checker) runnerTags() []string {
	if t := c.F.List("JOBVM_NETWORK_TAGS"); len(t) > 0 {
		return t
	}
	return []string{"jobvm-runner"}
}

func (c *Checker) firewall(ctx context.Context) provider.Result {
	s, err := c.getSubnet(ctx)
	if err != nil {
		return skip("subnet unknown: %v", err)
	}
	fws, err := c.firewalls(ctx, s)
	if err != nil {
		return c.apiErr("list firewalls", err)
	}
	tags, sa := c.runnerTags(), c.F.RunnerSA()
	r := pass("no ingress from 0.0.0.0/0 to runner VMs (%d rules)", len(fws))
	for _, f := range fws {
		if !f.appliesTo(tags, sa) {
			continue
		}
		wide := slices.Contains(f.SourceRanges, "0.0.0.0/0") || slices.Contains(f.SourceRanges, "::/0")
		switch {
		case f.Direction == "INGRESS" && len(f.Allowed) > 0 && wide:
			var a []string
			for _, x := range f.Allowed {
				a = append(a, x.String())
			}
			r.Status = provider.Fail
			r.Details = append(r.Details, fmt.Sprintf("%s: allows %s from the internet", f.Name, strings.Join(a, " ")))
		case f.Direction == "EGRESS" && len(f.Denied) > 0 && (len(f.DestRanges) == 0 || slices.Contains(f.DestRanges, "0.0.0.0/0")):
			r.Status = core.Worse(r.Status, provider.Warn)
			r.Details = append(r.Details, fmt.Sprintf("%s: denies egress to all (priority %d); check allow rules for 443", f.Name, f.Priority))
		case f.Direction == "INGRESS" && len(f.Allowed) > 0:
			r.Details = append(r.Details, fmt.Sprintf("%s: ingress from %s", f.Name, strings.Join(f.SourceRanges, " ")))
		}
	}
	switch r.Status {
	case provider.Fail:
		r.Reason = "runner VMs are open to the internet"
		r.Fix = "delete each rule that the details name (gcloud compute firewall-rules delete RULE --project " + c.F.Project + "), or limit its target tags and sources"
	case provider.Warn:
		r.Reason = "an egress deny rule applies to runner VMs"
		r.Fix = "allow tcp:443 egress for the runner tags with a priority above the deny rule (gcloud compute firewall-rules create)"
	}
	return r
}

// proxyForReport returns a proxy URL that a result can show. It never
// shows the user part (a proxy URL can hold user:password@; audit
// finding A-06). A URL that parses gives SCHEME://HOST:PORT. A value
// that does not parse gives only its length.
func proxyForReport(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" && u.Scheme != "" {
		return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
	}
	return fmt.Sprintf("(%d characters, not shown)", len(raw))
}

func (c *Checker) proxyEgress(ctx context.Context, s *subnet) provider.Result {
	raw := c.F.Env["JOBVM_HTTP_PROXY"]
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return fail("set http_proxy to http://HOST:PORT", "proxy URL %s is not valid", proxyForReport(raw))
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		r := warn("set http_proxy to http://IP:PORT, or check the proxy from a runner VM: curl -x http://HOST:PORT https://github.com", "proxy %s: host name, not verified from here", u.Host)
		return r
	}
	insts, silent, err := listInstances(ctx, c.API, netProject(s.Network), "")
	if err != nil {
		return c.apiErr("list instances", err)
	}
	var px *instance
	for i := range insts {
		for _, n := range insts[i].NetworkInterfaces {
			if n.NetworkIP == ip.String() && sameLink(n.Network, s.Network) {
				px = &insts[i]
			}
		}
	}
	// A VPC network has all regions: the proxy can be in each silent zone.
	if px == nil && len(silent) > 0 {
		return warn("run `jobvm doctor` again when the zones answer", "proxy %s: %s; not verified", u.Host, noAnswer(silent))
	}
	if px == nil {
		return warn("run curl -x http://HOST:PORT https://github.com from a VM in the runner subnet; check the Terraform variable http_proxy",
			"proxy %s is not a VM in %s; not verified", u.Host, lastPart(s.Network))
	}
	if px.Status != "RUNNING" {
		return fail("start the proxy VM "+px.Name, "proxy VM %s is %s", px.Name, px.Status)
	}
	// A firewall rule must let the runner subnet reach the proxy port.
	fws, err := c.firewalls(ctx, s)
	if err != nil {
		return c.apiErr("list firewalls", err)
	}
	cidr, _ := netip.ParsePrefix(s.IPCidrRange)
	open := portOpenTo(fws, px.Tags.Items, cidr, port)
	if open == "" {
		return fail("allow tcp:"+port+" from "+s.IPCidrRange+" to the proxy VM",
			"no firewall rule lets %s reach proxy %s:%s", s.IPCidrRange, px.Name, port)
	}
	r := pass("proxy %s on VM %s (RUNNING), rule %s", u.Host, px.Name, open)
	r.Details = []string{"reachability is from firewall rules; no packet was sent"}
	return r
}

func rangesCover(src []string, p netip.Prefix) bool {
	for _, s := range src {
		q, err := netip.ParsePrefix(s)
		if err != nil {
			continue
		}
		if p.IsValid() && q.Bits() <= p.Bits() && q.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

func portIn(ports []string, port string) bool {
	if len(ports) == 0 {
		return true
	}
	for _, p := range ports {
		if p == port {
			return true
		}
		if lo, hi, ok := strings.Cut(p, "-"); ok {
			var l, h, x int
			fmt.Sscan(lo, &l)
			fmt.Sscan(hi, &h)
			fmt.Sscan(port, &x)
			if x >= l && x <= h {
				return true
			}
		}
	}
	return false
}
