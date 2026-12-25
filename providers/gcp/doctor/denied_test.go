// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// denyAPI answers HTTP 403 for each call that deny selects, and records
// the calls.
type denyAPI struct {
	*fakeAPI
	deny func(call string) bool
	seen map[string]bool
}

func (d *denyAPI) refuse(method, u string) error {
	call := method + " " + u
	if i := strings.IndexByte(call, '?'); i >= 0 {
		call = call[:i]
	}
	d.mu.Lock()
	d.seen[call] = true
	d.mu.Unlock()
	if d.deny != nil && d.deny(call) {
		return &HTTPError{Code: 403, Msg: "The caller does not have permission"}
	}
	return nil
}

func (d *denyAPI) Get(ctx context.Context, u string, out any) error {
	if err := d.refuse("GET", u); err != nil {
		return err
	}
	return d.fakeAPI.Get(ctx, u, out)
}

func (d *denyAPI) Post(ctx context.Context, u string, in, out any) error {
	if err := d.refuse("POST", u); err != nil {
		return err
	}
	return d.fakeAPI.Post(ctx, u, in, out)
}

// deniedInstalls are healthy installs that together have each check of
// the doctor. Each function returns a new Checker with an empty memo.
func deniedInstalls(t *testing.T) map[string]func() *Checker {
	srv := statusServer(t, 200)
	of := func(f *fakeAPI) func() *Checker { return func() *Checker { return checker(t, f, srv, nil) } }
	_, selfNAT := selfNATFake(t)
	_, managed := managedProxyFake(t)

	// An alias of an image in another project.
	alias := healthy(srv.URL)
	const other = "projects/imgs/global/images/full-1"
	withEnv(alias, map[string]string{"JOBVM_CATALOG": `{"images": {"full": "` + other + `"}}`})
	alias.set("GET", computeAPI+other, map[string]any{"name": "full-1", "status": "READY", "architecture": "X86_64", "diskSizeGb": "75"})
	alias.set("POST", crmAPI+"projects/imgs:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/compute.imageUser", "members": []string{"serviceAccount:" + ctlSA}}}})

	// The enqueue right is on the queues, not on the project.
	queueRole := healthy(srv.URL)
	queueRole.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{})
	for _, q := range []string{queue, doneQueue} {
		queueRole.set("POST", tasksAPI+q+":getIamPolicy", map[string]any{"bindings": []any{
			map[string]any{"role": "roles/cloudtasks.enqueuer", "members": []string{"serviceAccount:" + ctlSA}}}})
	}

	gitlab := healthy(srv.URL, envItem("JOBVM_GITLAB", `{"url":"https://gitlab.com","projects":["a/b"],"launch":true}`),
		envItem("JOBVM_GITLAB_RUNNER_SA", "jobvm-gitlab@p1.iam.gserviceaccount.com"))
	for fam, arch := range map[string]string{"x": "X86_64", "a": "ARM64"} {
		gitlab.set("GET", computeAPI+"projects/p1/global/images/family/"+fam, map[string]any{"name": fam + "-1", "status": "READY",
			"architecture": arch, "creationTimestamp": ts(time.Hour), "labels": map[string]string{"gitlab-runner": "yes", "image-flavor": "lite"}})
	}

	gate := healthy(srv.URL, envItem("JOBVM_DOCKER_CACHE_GATE", "us-central1-docker.pkg.dev/p1/jobvm-buildcache-gate"))
	gate.set("GET", artifactAPI+gateRepoName, map[string]any{"format": "DOCKER", "mode": "STANDARD_REPOSITORY",
		"cleanupPolicies": map[string]any{"delete-old": map[string]any{}}})
	gate.set("GET", artifactAPI+gateRepoName+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/artifactregistry.writer", "members": []string{"serviceAccount:" + ctlSA}}}})

	export := healthy(srv.URL, exportEnv("https://profiles.example.com", true)...)
	export.set("GET", secretsAPI+exportSecret+"/versions", map[string]any{"versions": []any{map[string]any{"name": "v/1"}}})
	export.set("POST", secretsAPI+exportSecret+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/secretmanager.secretAccessor", "members": []string{"serviceAccount:" + runSA}}}})

	budget := healthy(srv.URL, envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_BUDGET_PUSH_SA", budgetSA),
		envKV("JOBVM_BUDGET_SUBSCRIPTION", budgetSub), envKV("JOBVM_BUDGET_STOP_PERCENT", "100"))
	budget.set("GET", pubsubAPI+budgetSub, map[string]any{"topic": "projects/p1/topics/jobvm-budget", "state": "ACTIVE",
		"pushConfig": map[string]any{"pushEndpoint": srv.URL + "/budget",
			"oidcToken": map[string]any{"serviceAccountEmail": budgetSA, "audience": srv.URL}}})

	optimizer := healthy(srv.URL, insightsOn("bigquery")...)
	optimizer.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/bigquery.jobUser", "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": "roles/cloudtasks.enqueuer", "members": []string{"serviceAccount:" + ctlSA}}}})
	optimizer.set("GET", bigqueryAPI+"projects/p1/datasets/jobvm_insights", map[string]any{"access": []any{
		map[string]any{"role": "READER", "userByEmail": ctlSA}}})

	pools := healthy(srv.URL, envKV("JOBVM_WORKER_POOLS", poolsEnv), envKV("JOBVM_STATE_BUCKET", "ab"))
	for _, p := range []string{"p1", "p2"} {
		pools.set("GET", stateURL("workerpools/production/"+p+"/heartbeat"), heartbeatJSON(now.Add(-12*time.Second), true, 2))
	}

	scaleSet := healthy(srv.URL)
	withEnv(scaleSet, map[string]string{"JOBVM_CATALOG": scaleSetCatalog})

	iapF, iapC := consoleIAPFake(t, nil)
	tasksF, tasksC := tasksFake(t, nil)
	slF, slC := slFake(t, [2]int{50, 50}, [2]int{50, 50})
	again := func(f *fakeAPI, c *Checker) func() *Checker {
		return func() *Checker { return &Checker{API: f, F: c.F, HTTP: c.HTTP, Now: c.Now} }
	}
	cmek := cmekHealthy(srv.URL)
	bucket := map[string]any{"encryption": map[string]any{"defaultKmsKeyName": cmekKey}}
	for k, v := range healthy(srv.URL).resp["GET "+storageAPI+"b/cb"].(map[string]any) {
		bucket[k] = v
	}
	cmek.set("GET", storageAPI+"b/cb", bucket)
	return map[string]func() *Checker{
		"nat":           of(healthy(srv.URL)),
		"queue role":    of(queueRole),
		"overflow":      of(overflowFake(srv.URL, westJSON)),
		"self nat":      selfNAT,
		"managed proxy": managed,
		"image alias":   of(alias),
		"gitlab":        of(gitlab),
		"docker gate":   of(gate),
		"cmek":          of(cmek),
		"attest":        of(attestHealthy(srv.URL)),
		"repo sa":       of(repoSAFake(srv.URL)),
		"export":        of(export),
		"budget":        of(budget),
		"optimizer":     of(optimizer),
		"worker pools":  of(pools),
		"scale sets":    of(scaleSet),
		"console iap":   again(iapF, iapC),
		"tasks service": again(tasksF, tasksC),
		"serverless":    again(slF, slC),
	}
}

// unread are the words that tell the user that a read was refused.
var unread = []string{"403", "permission", "not checked", "cannot read", "unknown"}

// TestNoFailOnDeniedRead: the console runs the checks as the controller
// account, and a user can run them with a read-only account. A refused
// read proves nothing about the install: no check may report FAIL for it,
// and a check that gets worse must name the refused read. The test
// refuses each call of each check alone, all calls of one API, all IAM
// policies, and all calls.
func TestNoFailOnDeniedRead(t *testing.T) {
	ctx := context.Background()
	ran, told := map[string]bool{}, map[string]bool{}
	// One line for each check and answer: the installs repeat them.
	tell := func(id string, r provider.Result, format string, a ...any) {
		if k := id + string(r.Status) + r.Reason; !told[k] {
			told[k] = true
			t.Errorf(format, a...)
		}
	}
	for name, mk := range deniedInstalls(t) {
		c := mk()
		f := c.API.(*fakeAPI)
		for _, ch := range c.Checks() {
			run := func(deny func(string) bool) (provider.Result, []string) {
				api := &denyAPI{fakeAPI: f, deny: deny, seen: map[string]bool{}}
				cc := mk()
				cc.API = api
				for _, x := range cc.Checks() {
					if x.ID == ch.ID {
						r := x.Run(ctx)
						var calls []string
						for k := range api.seen {
							calls = append(calls, k)
						}
						slices.Sort(calls)
						return r, calls
					}
				}
				t.Fatalf("%s: no check %s", name, ch.ID)
				return provider.Result{}, nil
			}
			base, calls := run(nil)
			if base.Status == provider.Fail {
				if slices.Contains(InsideIDs, ch.ID) {
					t.Errorf("%s: %s is FAIL on a healthy install: %s %v", name, ch.ID, base.Reason, base.Details)
				}
				continue
			}
			ran[ch.ID] = true
			cases := map[string]func(string) bool{
				"every call":       func(string) bool { return true },
				"every IAM policy": func(s string) bool { return strings.HasSuffix(s, "etIamPolicy") || strings.HasSuffix(s, "/iam") },
			}
			// With every IAM policy refused, a check can make more calls.
			_, more := run(cases["every IAM policy"])
			for _, call := range slices.Concat(calls, more) {
				cases[call] = func(s string) bool { return s == call }
				u, err := url.Parse(call[strings.Index(call, " ")+1:])
				if err != nil {
					t.Fatal(err)
				}
				cases["API "+u.Host] = func(s string) bool { return strings.Contains(s, " https://"+u.Host+"/") }
			}
			for what, deny := range cases {
				r, _ := run(deny)
				guided(t, name+" "+ch.ID+" ("+what+")", r)
				text := r.Reason + " " + strings.Join(r.Details, " ")
				if r.Status == provider.Fail {
					tell(ch.ID, r, "%s: %s with a refused read (%s): FAIL %q, fix %q", name, ch.ID, what, r.Reason, r.Fix)
				} else if r.Status != base.Status && !slices.ContainsFunc(unread, func(w string) bool { return strings.Contains(text, w) }) {
					tell(ch.ID, r, "%s: %s with a refused read (%s): %s does not name the refused read: %q %v", name, ch.ID, what, r.Status, r.Reason, r.Details)
				}
			}
		}
	}
	for _, id := range InsideIDs {
		if !ran[id] {
			t.Errorf("no healthy install of this test has the console check %s", id)
		}
	}
}

// TestEnqueueRightInConsole: in the console the caller is the controller
// account, which cannot read the IAM policies. The check asks Cloud Tasks
// for the permissions of the caller.
func TestEnqueueRightInConsole(t *testing.T) {
	srv := statusServer(t, 200)
	policies := func(s string) bool { return strings.HasSuffix(s, ":getIamPolicy") }
	for _, x := range []struct{ id, q string }{{"gcp.tasks", queue}, {"gcp.tasks-completion", doneQueue}} {
		f := healthy(srv.URL)
		run := func(self bool) provider.Result {
			c := checker(t, f, srv, nil)
			c.API, c.Self = &denyAPI{fakeAPI: f, deny: policies, seen: map[string]bool{}}, self
			return runCheck(t, c, x.id)
		}
		// No proof: not a FAIL, and the reason names the refused read.
		r := run(true)
		want(t, r, provider.Skip, "the enqueue right of the controller is not checked: cannot read the project IAM policy (HTTP 403")
		if r.Fix != "" {
			t.Errorf("%s: fix %q for a right that was not read", x.id, r.Fix)
		}
		f.set("POST", tasksAPI+x.q+":testIamPermissions", map[string]any{"permissions": []string{"cloudtasks.tasks.create"}})
		want(t, run(true), provider.Pass, "controller can enqueue")
		// The CLI runs as another account: its permissions prove nothing.
		want(t, run(false), provider.Skip, "not checked")
		// Cloud Tasks answers that the controller has no permission.
		f.set("POST", tasksAPI+x.q+":testIamPermissions", map[string]any{})
		want(t, run(true), provider.Fail, "cannot enqueue")
	}
	if !InsideChecker(newFake(), &Facts{}).Self {
		t.Error("the console checks do not run as the controller")
	}
}

// TestNATHealthUnread: a refused read of one NAT VM does not hide a VM
// with a fault, and it is no FAIL.
func TestNATHealthUnread(t *testing.T) {
	const vm0 = "projects/p1/zones/us-central1-a/instances/jobvm-nat-us-central1-0-abcd/getGuestAttributes"
	const vm1 = "projects/p1/zones/us-central1-b/instances/jobvm-nat-us-central1-1-efgh/getGuestAttributes"
	f, c := selfNATFake(t)
	denied := &HTTPError{Code: 403, Msg: "denied"}
	f.set("GET", computeAPI+vm0, denied)
	want(t, runCheck(t, c(), "gcp.egress-nat"), provider.Skip, "1 of 2 NAT VMs healthy, 1 not checked")
	f.set("GET", computeAPI+vm1, &HTTPError{Code: 404})
	want(t, runCheck(t, c(), "gcp.egress-nat"), provider.Warn, "1 of 2 NAT VMs not healthy, 1 not checked")
	f.set("GET", computeAPI+vm0, &HTTPError{Code: 404})
	want(t, runCheck(t, c(), "gcp.egress-nat"), provider.Fail, "no healthy NAT VM of 2")
}

// TestImageDeniedToController: in the console the caller is the controller.
// It reads the image at each launch, so a refused read is a fault there. A
// rate limit has HTTP 403 too, and it proves nothing.
func TestImageDeniedToController(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	const alias = "projects/imgs/global/images/full-1"
	withEnv(f, map[string]string{"JOBVM_IMAGE_X64": "projects/imgs/global/images/family/x",
		"JOBVM_CATALOG": `{"images": {"full": "` + alias + `"}}`})
	const fix = "grant roles/compute.imageUser on project imgs to " + ctlSA
	for _, x := range []struct {
		msg         string
		self        bool
		image, full provider.Status
	}{
		{"Required 'compute.images.get' permission for 'projects/imgs/global/images/full-1'", true, provider.Fail, provider.Fail},
		{"Required 'compute.images.get' permission for 'projects/imgs/global/images/full-1'", false, provider.Skip, provider.Warn},
		{"Rate Limit Exceeded", true, provider.Skip, provider.Warn},
	} {
		denied := &HTTPError{Code: 403, Msg: x.msg}
		f.set("GET", computeAPI+"projects/imgs/global/images/family/x", denied)
		f.set("GET", computeAPI+alias, denied)
		for id, st := range map[string]provider.Status{"gcp.images": x.image, "gcp.image-aliases": x.full} {
			c := checker(t, f, srv, nil)
			c.Self = x.self
			r := runCheck(t, c, id)
			want(t, r, st, "")
			if (st == provider.Fail) != (r.Fix == fix) {
				t.Errorf("%s, self %v: fix %q", id, x.self, r.Fix)
			}
		}
	}
}

// TestNATNoLBRead: a refused read of the backend service is a detail. With
// next_hop = ecmp there is no load balancer.
func TestNATNoLBRead(t *testing.T) {
	f, c := selfNATFake(t)
	f.set("GET", computeAPI+"projects/p1/regions/us-central1/backendServices/jobvm-nat-us-central1", &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, c(), "gcp.egress-nat"), provider.Pass, "the load balancer is not checked: no permission")
}

// TestUnreadDoesNotHideFault: a refused read of the self test does not hide
// a VM that the load balancer reports as unhealthy, and it is no PASS.
func TestUnreadDoesNotHideFault(t *testing.T) {
	denied := &HTTPError{Code: 403, Msg: "denied"}
	f, c := selfNATFake(t)
	const a, b = "zones/us-central1-a/instances/jobvm-nat-us-central1-0-abcd", "zones/us-central1-b/instances/jobvm-nat-us-central1-1-efgh"
	for _, vm := range []string{a, b} {
		f.set("GET", computeAPI+"projects/p1/"+vm+"/getGuestAttributes", denied)
	}
	f.set("POST", natBS+"/getHealth", map[string]any{"healthStatus": []any{
		map[string]any{"instance": a, "healthState": "UNHEALTHY"}, map[string]any{"instance": b, "healthState": "UNHEALTHY"}}})
	want(t, runCheck(t, c(), "gcp.egress-nat"), provider.Fail, "no healthy NAT VM of 2")

	p, pc := managedProxyFake(t)
	p.set("GET", computeAPI+strings.TrimPrefix(vmA, "https://www.googleapis.com/compute/v1/")+"/getGuestAttributes", denied)
	want(t, runCheck(t, pc(), "gcp.egress-proxy"), provider.Skip, "2 proxy VMs healthy, but 1 self tests are not checked")
}
