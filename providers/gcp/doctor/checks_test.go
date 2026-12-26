// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

func TestHealthyInstallPasses(t *testing.T) {
	srv := statusServer(t, 200)
	c := checker(t, healthy(srv.URL), srv, nil)
	for _, ch := range c.Checks() {
		r := ch.Run(context.Background())
		if ch.ID == "gcp.event-origin" && r.Status == provider.Skip {
			continue // the healthy install has no event origin (eventorigin_test.go)
		}
		if ch.ID == "gcp.capacity-advice" && r.Status == provider.Skip {
			continue // the healthy install has no capacity advice setting (advice_test.go)
		}
		if ch.ID == "gcp.project-records" && r.Status == provider.Skip {
			continue // the healthy install has no project_records setting (projectrecords_test.go)
		}
		if ch.ID == "gcp.worker-pools" && r.Status == provider.Skip {
			continue // the healthy install has no worker pool
		}
		if ch.ID == "gcp.provisioning" && r.Status == provider.Skip {
			continue // the healthy install has no state bucket (provisioning_test.go has the state)
		}
		if ch.ID == "gcp.pool-advisor" && r.Status == provider.Skip {
			continue // the healthy install has no state bucket (pooladvisor_test.go has the advice)
		}
		if ch.ID == "gcp.cost-accuracy" && r.Status == provider.Skip {
			continue // the healthy install has no billing view (costaccuracy_test.go)
		}
		if ch.ID == "gcp.state-lifecycle" && r.Status == provider.Skip {
			continue // the healthy install has no state bucket (statelifecycle_test.go)
		}
		if ch.ID == "gcp.console-database" && r.Status == provider.Skip {
			continue // the healthy install has no console database (consoledb_test.go)
		}
		if ch.ID == "gcp.insights-coverage" && r.Status == provider.Skip {
			continue // the healthy install has no insights dataset (insights_test.go)
		}
		if (ch.ID == "gcp.job-usage" || ch.ID == "gcp.license" || ch.ID == "gcp.quota-headroom") && r.Status == provider.Warn && strings.Contains(r.Reason, "no JOBVM_STATE_BUCKET") {
			continue // the healthy install has no state bucket (usage_test.go has the state)
		}
		if r.Status != provider.Pass {
			t.Errorf("%s: %s %s %v", ch.ID, r.Status, r.Reason, r.Details)
		}
	}
}

func TestAPIs(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": []any{map[string]any{"config": map[string]any{"name": "compute.googleapis.com"}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.apis"), provider.Fail, "cloudtasks.googleapis.com")
	f.set("GET", usageAPI+"projects/p1/services", &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.apis"), provider.Skip, "no permission")
}

func TestRun(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", runAPI+"projects/p1/locations/us-central1/services/jobvm-controller", &HTTPError{Code: 404})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.run")
	want(t, r, provider.Fail, "not found")
	// The fix names the region and the name first: the doctor does not
	// read them from main.tf.
	if !strings.HasPrefix(r.Fix, "check --region (now us-central1; the doctor default is us-central1; with --tf DIR the doctor reads it from DIR/main.tf) and --name (now jobvm).") {
		t.Errorf("fix: %q", r.Fix)
	}

	f = healthy(srv.URL)
	f.set("GET", runAPI+"projects/p1/locations/us-central1/services/jobvm-controller", map[string]any{
		"uri": "https://other", "urls": []string{"https://other"},
		"terminalCondition": map[string]any{"state": "CONDITION_FAILED", "message": "image not found"},
		"template":          map[string]any{"containers": []any{map[string]any{"env": []any{map[string]any{"name": "JOBVM_SERVICE_URL", "value": "https://wrong"}}}}},
	})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.run")
	want(t, r, provider.Fail, "image not found")
	want(t, r, provider.Fail, "missing env")
	want(t, r, provider.Fail, "not a URL of the service")
	want(t, r, provider.Fail, "any GitHub owner")
}

func TestRunPublicRepos(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_ALLOWED_PUBLIC_REPOS", "value": ""})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.run"), provider.Pass, "")
	f = healthy(srv.URL, map[string]any{"name": "JOBVM_ALLOWED_PUBLIC_REPOS", "value": "acme/oss"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.run"), provider.Warn, "acme/oss")
}

// TestRunForkPRs: fork_prs on gives a WARN that names the repositories.
func TestRunForkPRs(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL,
		map[string]any{"name": "JOBVM_ALLOWED_PUBLIC_REPOS", "value": "acme/oss"},
		map[string]any{"name": "JOBVM_FORK_PRS", "value": "true"},
		map[string]any{"name": "JOBVM_FORK_PRS_REPOS", "value": "acme/oss"})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.run")
	want(t, r, provider.Warn, "fork rules")
	want(t, r, provider.Warn, "fork_prs")
}

func TestRunStatus(t *testing.T) {
	srv := statusServer(t, 503)
	r := runCheck(t, checker(t, healthy(srv.URL), srv, nil), "gcp.run-status")
	want(t, r, provider.Fail, "HTTP 503")
	// The fix has the real service, project and region, no placeholders.
	if r.Fix != "run gcloud run services logs read jobvm-controller --project p1 --region us-central1" {
		t.Errorf("fix: %q", r.Fix)
	}
	srv2 := statusServer(t, 200)
	want(t, runCheck(t, checker(t, healthy(srv2.URL), srv2, nil), "gcp.run-status"), provider.Pass, "HTTP 200")
}

// TestServiceAccountsNarrowCompute: with narrow_compute_iam, the two
// custom roles replace roles/compute.instanceAdmin.v1. The named role
// counts only with a condition.
func TestServiceAccountsNarrowCompute(t *testing.T) {
	srv := statusServer(t, 200)
	policy := func(named map[string]any) map[string]any {
		return map[string]any{"bindings": []any{
			map[string]any{"role": "projects/p1/roles/jobvm_controller_compute", "members": []string{"serviceAccount:" + ctlSA}},
			named,
			map[string]any{"role": "roles/cloudtasks.enqueuer", "members": []string{"serviceAccount:" + ctlSA}},
			map[string]any{"role": "roles/logging.logWriter", "members": []string{"serviceAccount:" + ctlSA, "serviceAccount:" + runSA}},
		}}
	}
	f := healthy(srv.URL)
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", policy(map[string]any{
		"role": "projects/p1/roles/jobvm_controller_compute_named", "members": []string{"serviceAccount:" + ctlSA},
		"condition": map[string]any{"title": "jobvm resources"}}))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.sa-controller"), provider.Pass, "narrow Compute IAM")

	f = healthy(srv.URL)
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", policy(map[string]any{
		"role": "projects/p1/roles/jobvm_controller_compute_named", "members": []string{"serviceAccount:" + ctlSA}}))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.sa-controller")
	want(t, r, provider.Fail, "roles/compute.instanceAdmin.v1")
	want(t, r, provider.Fail, "only one of the custom roles")
}

func TestServiceAccounts(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/logging.logWriter", "members": []string{"serviceAccount:" + ctlSA, "serviceAccount:" + runSA}},
		map[string]any{"role": "roles/editor", "members": []string{"serviceAccount:" + runSA}},
	}})
	f.set("POST", iamAPI+"projects/p1/serviceAccounts/"+runSA+":getIamPolicy", map[string]any{})
	c := checker(t, f, srv, nil)
	r := runCheck(t, c, "gcp.sa-controller")
	want(t, r, provider.Fail, "roles/compute.instanceAdmin.v1")
	want(t, r, provider.Fail, "no serviceAccountUser on "+runSA)
	want(t, runCheck(t, c, "gcp.sa-runner"), provider.Fail, "roles/editor")

	f = healthy(srv.URL)
	f.set("GET", iamAPI+"projects/p1/serviceAccounts/"+runSA, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.sa-runner"), provider.Fail, "not found")
	f.set("GET", iamAPI+"projects/p1/serviceAccounts/"+ctlSA, map[string]any{"email": ctlSA, "disabled": true})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.sa-controller"), provider.Fail, "disabled")
}

func TestTasks(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", tasksAPI+queue, map[string]any{"state": "PAUSED"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks"), provider.Fail, "PAUSED")

	f = healthy(srv.URL)
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{})
	f.set("POST", tasksAPI+queue+":getIamPolicy", map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks"), provider.Fail, "cannot enqueue")
	// A queue-level grant is enough.
	f.set("POST", tasksAPI+queue+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/cloudtasks.enqueuer", "members": []string{"serviceAccount:" + ctlSA}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks"), provider.Pass, "can enqueue")

	f = healthy(srv.URL)
	f.set("GET", tasksAPI+queue+"/tasks", map[string]any{"tasks": []any{map[string]any{
		"name": queue + "/tasks/launch-7-a1", "createTime": ts(time.Hour), "dispatchCount": 5,
		"lastAttempt": map[string]any{"responseStatus": map[string]any{"code": 13, "message": "HTTP 500"}}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks"), provider.Warn, "launch-7-a1: 5 tries")
}

// TestTasksQueueShards: the check reads each launch queue, not only the
// first one.
func TestTasksQueueShards(t *testing.T) {
	srv := statusServer(t, 200)
	q2, q3 := queue+"-1", queue+"-2"
	run := func(set func(*fakeAPI)) provider.Result {
		f := healthy(srv.URL)
		for _, q := range []string{q2, q3} {
			f.set("GET", tasksAPI+q, map[string]any{"state": "RUNNING"})
			f.set("GET", tasksAPI+q+"/tasks", map[string]any{})
		}
		set(f)
		c := checker(t, f, srv, nil)
		c.F.Env["JOBVM_TASKS_QUEUE"] = queue + ", " + q2 + "," + q3
		return runCheck(t, c, "gcp.tasks")
	}
	r := run(func(*fakeAPI) {})
	want(t, r, provider.Pass, "3 launch queues RUNNING")
	if len(r.Details) != 3 || !strings.HasPrefix(r.Details[2], "jobvm-tasks-2: 0 tasks in queue") {
		t.Errorf("details %q", r.Details)
	}
	old := map[string]any{"tasks": []any{map[string]any{"name": q3 + "/tasks/launch-9-a1", "createTime": ts(time.Hour), "dispatchCount": 1}}}
	want(t, run(func(f *fakeAPI) { f.set("GET", tasksAPI+q3+"/tasks", old) }), provider.Warn, "jobvm-tasks-2: launch-9-a1: 1 tries")
	r = run(func(f *fakeAPI) {
		f.set("GET", tasksAPI+queue+"/tasks", old)
		f.set("GET", tasksAPI+q2, map[string]any{"state": "PAUSED"})
	})
	want(t, r, provider.Fail, "queue jobvm-tasks-1 is PAUSED")
	if r.Fix != "gcloud tasks queues resume jobvm-tasks-1" {
		t.Errorf("fix %q", r.Fix)
	}
	// A PASS does not hide a refused read of the second queue: the text
	// output shows it without -v.
	r = run(func(f *fakeAPI) { f.set("GET", tasksAPI+q2+"/tasks", &HTTPError{Code: 403, Msg: "denied"}) })
	want(t, r, provider.Pass, "3 launch queues RUNNING")
	var out strings.Builder
	core.WriteText(&out, "", []core.Report{{ID: "gcp.tasks", Result: r}}, false)
	if !strings.Contains(out.String(), "jobvm-tasks-1: list tasks: HTTP 403") || strings.Contains(out.String(), "tasks in queue") {
		t.Errorf("text output:\n%s", out.String())
	}
}

// TestTasksCompletion: the completion queues (Cause C,
// a study).
func TestTasksCompletion(t *testing.T) {
	srv := statusServer(t, 200)
	want(t, runCheck(t, checker(t, healthy(srv.URL), srv, nil), "gcp.tasks-completion"), provider.Pass, "1 completion queues RUNNING")

	// An older Terraform module: no env var, the fallback to the launch queues.
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_TASKS_COMPLETION_QUEUE", "value": ""})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks-completion"), provider.Warn, "use the launch queues")

	f = healthy(srv.URL)
	f.set("GET", tasksAPI+doneQueue, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks-completion"), provider.Fail, "jobvm-tasks-done not found")

	f = healthy(srv.URL)
	f.set("GET", tasksAPI+doneQueue, map[string]any{"state": "PAUSED"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks-completion"), provider.Fail, "PAUSED")

	f = healthy(srv.URL)
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{})
	f.set("POST", tasksAPI+doneQueue+":getIamPolicy", map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks-completion"), provider.Fail, "cannot enqueue")
	f.set("POST", tasksAPI+doneQueue+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/cloudtasks.enqueuer", "members": []string{"serviceAccount:" + ctlSA}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks-completion"), provider.Pass, "can enqueue")

	f = healthy(srv.URL)
	f.set("GET", tasksAPI+doneQueue+"/tasks", map[string]any{"tasks": []any{map[string]any{
		"name": doneQueue + "/tasks/cleanup-7", "createTime": ts(time.Hour), "dispatchCount": 4}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.tasks-completion"), provider.Warn, "1 retried 3+ times")
}

func TestSecrets(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-github-token/versions", map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.secrets"), provider.Fail, "jobvm-github-token has no enabled version")
	f = healthy(srv.URL)
	f.set("POST", secretsAPI+"projects/p1/secrets/jobvm-webhook-secret:getIamPolicy", map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.secrets"), provider.Fail, "controller cannot read it")
	f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-webhook-secret/versions", &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.secrets"), provider.Fail, "not found")
}

func TestCredential(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	enc := func(s string) map[string]any {
		return map[string]any{"payload": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte(s))}}
	}
	f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-github-token/versions/latest:access", enc("ghp_x\n"))
	c := checker(t, f, srv, nil)
	cred, err := c.F.Credential(context.Background(), f)
	if err != nil || cred.Kind != "token" || cred.Token != "ghp_x" {
		t.Fatalf("token: %+v %v", cred.Kind, err)
	}
	// Manifest mode with the empty "{}" config: no credential yet.
	delete(c.F.Secrets, "GITHUB_TOKEN")
	c.F.Secrets["JOBVM_GITHUB_APP"] = SecretRef{Secret: "jobvm-github-app", Version: "latest"}
	f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-github-app/versions/latest:access", enc("{}"))
	cred, err = c.F.Credential(context.Background(), f)
	if err != nil || cred.Kind != "none" || !strings.Contains(cred.Source, "setup not done") {
		t.Fatalf("empty app: %+v %v", cred.Source, err)
	}
	f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-github-app/versions/latest:access", enc(`{"app_id":5,"private_key":"PEM"}`))
	cred, _ = c.F.Credential(context.Background(), f)
	if cred.Kind != "app" || cred.AppID != 5 {
		t.Fatalf("app: %+v", cred.Kind)
	}
}

func TestSubnet(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", computeAPI+sub, map[string]any{"name": "jobvm-runners", "network": net, "privateIpGoogleAccess": false})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.subnet"), provider.Warn, "no Private Google Access")
	f.set("GET", computeAPI+sub, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.subnet"), provider.Fail, "not found")
}

// TestEgressNATTimeWait: the answers have the fields of a routers.list
// read (tcpTimeWaitTimeoutSec, effectiveTcpTimeWaitTimeoutSec). A gateway
// that Terraform made without the value has 120 s (provider default).
func TestEgressNATTimeWait(t *testing.T) {
	srv := statusServer(t, 200)
	routers := computeAPI + "projects/p1/regions/us-central1/routers"
	gw := func(extra map[string]any) map[string]any {
		n := map[string]any{"name": "jobvm", "sourceSubnetworkIpRangesToNat": "ALL_SUBNETWORKS_ALL_IP_RANGES",
			"minPortsPerVm": 1024, "enableDynamicPortAllocation": false, "natIpAllocateOption": "AUTO_ONLY"}
		for k, v := range extra {
			n[k] = v
		}
		return map[string]any{"items": []any{map[string]any{"name": "jobvm", "network": net, "nats": []any{n}}}}
	}

	// The module value: PASS.
	f := healthy(srv.URL)
	r := runCheck(t, checker(t, f, srv, nil), "gcp.egress")
	want(t, r, provider.Pass, "1024 per VM, TIME_WAIT 30 s")
	want(t, r, provider.Pass, "TCP TIME_WAIT 30 s")

	// 120 s (an install that did not apply the new module): WARN, terraform apply.
	f.set("GET", routers, gw(map[string]any{"tcpTimeWaitTimeoutSec": 120, "effectiveTcpTimeWaitTimeoutSec": 120}))
	r = runCheck(t, checker(t, f, srv, nil), "gcp.egress")
	want(t, r, provider.Warn, "TCP TIME_WAIT timeout is 120 s")
	want(t, r, provider.Warn, "more than 1024 new connections")
	if !strings.Contains(r.Fix, "terraform apply") || !strings.Contains(r.Fix, "tcp_time_wait_timeout_sec = 30") {
		t.Errorf("fix %q", r.Fix)
	}

	// No value in the read: WARN with the API default.
	f.set("GET", routers, gw(nil))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.egress"), provider.Warn, "not set (API default 120 s)")

	// Only the effective value (a gateway that gcloud made): it counts.
	f.set("GET", routers, gw(map[string]any{"effectiveTcpTimeWaitTimeoutSec": 30}))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.egress"), provider.Pass, "TIME_WAIT 30 s")

	// A shorter value than the module: PASS.
	f.set("GET", routers, gw(map[string]any{"tcpTimeWaitTimeoutSec": 20}))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.egress"), provider.Pass, "TIME_WAIT 20 s")

	// Dynamic ports and 120 s: both problems in one WARN.
	f.set("GET", routers, gw(map[string]any{"enableDynamicPortAllocation": true, "tcpTimeWaitTimeoutSec": 120}))
	r = runCheck(t, checker(t, f, srv, nil), "gcp.egress")
	want(t, r, provider.Warn, "dynamic ports")
	want(t, r, provider.Warn, "TIME_WAIT timeout is 120 s")

	// egress = existing (the NAT of the user): the fix is a gcloud command, not terraform apply.
	f.set("GET", routers, gw(map[string]any{"tcpTimeWaitTimeoutSec": 120}))
	c := checker(t, f, srv, nil)
	c.F.Env["JOBVM_EGRESS"] = "existing"
	r = runCheck(t, c, "gcp.egress")
	want(t, r, provider.Warn, "TIME_WAIT timeout is 120 s")
	if !strings.Contains(r.Fix, "--tcp-time-wait-timeout=30s") || strings.Contains(r.Fix, "terraform") {
		t.Errorf("fix %q", r.Fix)
	}
}

func TestEgressNAT(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", computeAPI+"projects/p1/regions/us-central1/routers", map[string]any{"items": []any{map[string]any{
		"name": "r", "network": net, "nats": []any{map[string]any{"name": "n",
			"sourceSubnetworkIpRangesToNat": "LIST_OF_SUBNETWORKS", "subnetworks": []any{map[string]any{"name": "https://www.googleapis.com/compute/v1/" + sub}},
			"enableDynamicPortAllocation": true}}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.egress"), provider.Warn, "dynamic ports")
	f.set("GET", computeAPI+"projects/p1/regions/us-central1/routers", map[string]any{"items": []any{map[string]any{
		"name": "r", "network": net, "nats": []any{map[string]any{"name": "n", "sourceSubnetworkIpRangesToNat": "ALL_SUBNETWORKS_ALL_IP_RANGES"}}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.egress"), provider.Warn, "64 ports")
	f.set("GET", computeAPI+"projects/p1/regions/us-central1/routers", map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.egress"), provider.Fail, "no Cloud NAT")
	c := checker(t, f, srv, nil)
	c.F.Env["JOBVM_EXTERNAL_IP"] = "true"
	want(t, runCheck(t, c, "gcp.egress"), provider.Pass, "external IP")
}

func TestEgressProxy(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{map[string]any{
			"name": "proxy", "zone": "zones/us-central1-a", "status": "RUNNING", "tags": map[string]any{"items": []string{"proxy"}},
			"networkInterfaces": []any{map[string]any{"networkIP": "10.64.0.2", "network": net}}}}}}})
	proxyEnv := func() *Checker {
		c := checker(t, f, srv, nil)
		c.F.Env["JOBVM_HTTP_PROXY"] = "http://10.64.0.2:3128"
		return c
	}
	want(t, runCheck(t, proxyEnv(), "gcp.egress"), provider.Fail, "no firewall rule")
	f.set("GET", computeAPI+"projects/p1/global/firewalls", map[string]any{"items": []any{map[string]any{
		"name": "proxy-in", "network": net, "direction": "INGRESS", "sourceRanges": []string{"10.64.0.0/16"},
		"targetTags": []string{"proxy"}, "allowed": []any{map[string]any{"IPProtocol": "tcp", "ports": []string{"3000-4000"}}}}}})
	want(t, runCheck(t, proxyEnv(), "gcp.egress"), provider.Pass, "rule proxy-in")
	c := proxyEnv()
	c.F.Env["JOBVM_HTTP_PROXY"] = "http://10.64.0.9:3128"
	want(t, runCheck(t, c, "gcp.egress"), provider.Warn, "not a VM")
	c.F.Env["JOBVM_HTTP_PROXY"] = "::bad"
	want(t, runCheck(t, c, "gcp.egress"), provider.Fail, "not valid")
	// Proxy egress without Private Google Access is a failure.
	f.set("GET", computeAPI+sub, map[string]any{"name": "jobvm-runners", "network": net, "privateIpGoogleAccess": false})
	want(t, runCheck(t, proxyEnv(), "gcp.subnet"), provider.Fail, "proxy egress")
}

func TestFirewall(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", computeAPI+"projects/p1/global/firewalls", map[string]any{"items": []any{
		map[string]any{"name": "allow-ssh", "network": net, "direction": "INGRESS", "sourceRanges": []string{"0.0.0.0/0"},
			"allowed": []any{map[string]any{"IPProtocol": "tcp", "ports": []string{"22"}}}},
		map[string]any{"name": "other-tag", "network": net, "direction": "INGRESS", "sourceRanges": []string{"0.0.0.0/0"},
			"targetTags": []string{"web"}, "allowed": []any{map[string]any{"IPProtocol": "tcp"}}},
		map[string]any{"name": "other-net", "network": "x/global/networks/y", "direction": "INGRESS", "sourceRanges": []string{"0.0.0.0/0"},
			"allowed": []any{map[string]any{"IPProtocol": "all"}}},
	}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.firewall")
	want(t, r, provider.Fail, "allow-ssh: allows tcp:22")
	if strings.Contains(strings.Join(r.Details, " "), "other-") {
		t.Errorf("rules for other tags or networks reported: %v", r.Details)
	}
	f.set("GET", computeAPI+"projects/p1/global/firewalls", map[string]any{"items": []any{
		map[string]any{"name": "deny-out", "network": net, "direction": "EGRESS", "destinationRanges": []string{"0.0.0.0/0"},
			"denied": []any{map[string]any{"IPProtocol": "all"}}, "priority": 1000}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.firewall"), provider.Warn, "deny-out")
}

func TestImages(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", computeAPI+"projects/p1/global/images/family/a", map[string]any{"name": "a-1", "status": "READY", "architecture": "X86_64", "creationTimestamp": ts(time.Hour)})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.images"), provider.Fail, "wrong arch")
	f = healthy(srv.URL)
	f.set("GET", computeAPI+"projects/p1/global/images/family/x", map[string]any{"name": "x-1", "status": "READY", "architecture": "X86_64", "creationTimestamp": ts(60 * 24 * time.Hour)})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.images"), provider.Warn, "older than")
	f.set("GET", computeAPI+"projects/p1/global/images/family/x", &HTTPError{Code: 404, Msg: "family not found"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.images"), provider.Fail, "family not found")
}

func TestCache(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", storageAPI+"b/cb", map[string]any{"iamConfiguration": map[string]any{"publicAccessPrevention": "inherited"}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.cache")
	want(t, r, provider.Fail, "public access prevention")
	f.set("GET", storageAPI+"b/cb", map[string]any{"iamConfiguration": map[string]any{"publicAccessPrevention": "enforced"}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cache"), provider.Warn, "no age rule")
	// Expiry by last access: a daysSinceCustomTime rule and the age cap.
	f.set("GET", storageAPI+"b/cb", map[string]any{"iamConfiguration": map[string]any{"publicAccessPrevention": "enforced"},
		"lifecycle": map[string]any{"rule": []any{
			map[string]any{"action": map[string]any{"type": "Delete"}, "condition": map[string]any{"age": 1, "matchesPrefix": []string{"actions-cache/_uploads/"}}},
			map[string]any{"action": map[string]any{"type": "Delete"}, "condition": map[string]any{"daysSinceCustomTime": 7}},
			map[string]any{"action": map[string]any{"type": "Delete"}, "condition": map[string]any{"age": 30}},
		}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cache"), provider.Pass, "7d after the last access, all after 30d")
	f = healthy(srv.URL)
	f.set("GET", storageAPI+"b/ab/o/jobvm-cache%2F0.1.0%2Fjobvm-cache-arm64.tar.gz", &HTTPError{Code: 404})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.cache")
	want(t, r, provider.Warn, "bundle arm64: missing")
	// No release_base_url: no copy, so the fix is the manual upload only.
	if !strings.HasPrefix(r.Fix, "cache/build-bundle.sh out gs://ab/jobvm-cache/0.1.0") || strings.Contains(r.Fix, "copies") {
		t.Errorf("fix without release_base_url: %q", r.Fix)
	}
	// With release_base_url: the copy comes first, the upload is the fallback.
	f = healthy(srv.URL, map[string]any{"name": "JOBVM_RELEASE_BASE_URL", "value": "https://rel.example/r"})
	f.set("GET", storageAPI+"b/ab/o/jobvm-cache%2F0.1.0%2Fjobvm-cache-arm64.tar.gz", &HTTPError{Code: 404})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.cache")
	want(t, r, provider.Warn, "bundle arm64: missing")
	copyAt := strings.Index(r.Fix, "copies the bundles of its version from https://rel.example/r")
	upAt := strings.Index(r.Fix, "cache/build-bundle.sh out gs://ab/jobvm-cache/0.1.0")
	if copyAt < 0 || upAt < copyAt || !strings.Contains(r.Fix, "first job") {
		t.Errorf("fix with release_base_url: %q", r.Fix)
	}
	c := checker(t, f, srv, nil)
	delete(c.F.Env, "JOBVM_CACHE_BUCKET")
	want(t, runCheck(t, c, "gcp.cache"), provider.Skip, "cache is off")
}

func vm(name, status string, age time.Duration, subnet string) map[string]any {
	return map[string]any{"name": name, "zone": "https://x/zones/us-central1-a", "status": status,
		"creationTimestamp": ts(age), "machineType": "zones/us-central1-a/machineTypes/n2d-standard-2",
		"labels":            map[string]string{"jobvm": "runner", "jobvm-owner": "acme", "jobvm-repo": "app", "jobvm-workflow": "ci"},
		"scheduling":        map[string]any{"provisioningModel": "SPOT"},
		"networkInterfaces": []any{map[string]any{"subnetwork": "https://www.googleapis.com/compute/v1/" + subnet}}}
}

func TestVMs(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	other := "projects/p1/regions/us-central1/subnetworks/other"
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{
			vm("jobvm-1", "RUNNING", 10*time.Minute, sub),
			vm("jobvm-2", "TERMINATED", time.Hour, sub),
			vm("jobvm-3", "TERMINATED", time.Hour, other),
		}}}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.vms")
	want(t, r, provider.Warn, "jobvm-2: powered off")
	want(t, r, provider.Warn, "1 runners in other subnets")
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{vm("jobvm-4", "RUNNING", 9*time.Hour, sub)}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.vms"), provider.Fail, "older than max-hours")

	// A zone that does not answer: no PASS, and a FAIL keeps its reason.
	silent := map[string]any{"warning": map[string]any{"code": "UNREACHABLE"}}
	for _, tc := range []struct {
		age  time.Duration
		st   provider.Status
		text string
	}{{time.Hour, provider.Warn, "1 runner VMs in the other zones, none orphaned; the list of the VMs is not complete: no answer from us-central1-b"}, {9 * time.Hour, provider.Fail, "no answer from us-central1-b"}} {
		f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{"zones/us-central1-b": silent, "zones/us-east1-b": silent,
			"zones/us-central1-a": map[string]any{"instances": []any{vm("jobvm-4", "RUNNING", tc.age, sub)}}}})
		r := runCheck(t, checker(t, f, srv, nil), "gcp.vms")
		want(t, r, tc.st, tc.text)
		if tc.st == provider.Fail && len(r.ReadErrors) != 1 {
			t.Errorf("read errors %q: the text output hides the zone behind many old VMs", r.ReadErrors)
		}
	}
	if zone, err := FindVM(context.Background(), f, proj, reg, "jobvm-9"); zone != "" || len(provider.SilentZones(err)) != 1 {
		t.Errorf("FindVM: %q %v; want a SilentZonesError", zone, err)
	}
	if zone, err := FindVM(context.Background(), f, proj, reg, "jobvm-4"); zone != "us-central1-a" || err != nil {
		t.Errorf("FindVM: %q %v; want the VM of the zone that answers", zone, err)
	}

	rs, _, err := ListRunners(context.Background(), f, proj, reg)
	if err != nil || len(rs) != 1 || rs[0].Repo != "app" || !rs[0].Spot || rs[0].MachineType != "n2d-standard-2" {
		t.Fatalf("ListRunners: %+v %v", rs, err)
	}
}

// TestListRunnersLabels: the page Fleet of the console reads these labels.
func TestListRunnersLabels(t *testing.T) {
	f := healthy("https://c.example")
	v := vm("jobvm-5", "RUNNING", time.Minute, sub)
	for k, x := range map[string]string{"jobvm-fleet": "release", "jobvm-preset": "ci", "jobvm-pool": "runner-ci", provider.LabelJob: "5", "jobvm-taken": "1700000000"} {
		v["labels"].(map[string]string)[k] = x
	}
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{v}}}})
	rs, _, err := ListRunners(context.Background(), f, proj, reg)
	if err != nil || len(rs) != 1 || rs[0].Fleet != "release" || rs[0].Preset != "ci" || rs[0].Pool != "runner-ci" || rs[0].Job != "5" || rs[0].Taken.Unix() != 1700000000 {
		t.Errorf("%+v %v", rs, err)
	}
}

func TestJanitor(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	u := schedulerAPI + "projects/p1/locations/us-central1/jobs/jobvm-janitor"
	f.set("GET", u, map[string]any{"state": "ENABLED", "lastAttemptTime": ts(time.Minute), "status": map[string]any{"code": 5},
		"httpTarget": map[string]any{"uri": srv.URL + "/tasks/janitor"}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.janitor"), provider.Fail, "NOT_FOUND")
	f.set("GET", u, map[string]any{"state": "ENABLED", "lastAttemptTime": ts(2 * time.Hour), "httpTarget": map[string]any{"uri": srv.URL + "/tasks/janitor"}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.janitor"), provider.Warn, "last ran")
	f.set("GET", u, map[string]any{"state": "PAUSED"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.janitor"), provider.Fail, "PAUSED")
	f.set("GET", u, map[string]any{"state": "ENABLED", "lastAttemptTime": ts(time.Minute), "httpTarget": map[string]any{"uri": "https://old/tasks/janitor"}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.janitor"), provider.Fail, "janitor calls https://old")
	f.set("GET", u, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.janitor"), provider.Fail, "not found")
}

func TestErrors(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	var es []any
	for i := range 6 {
		es = append(es, map[string]any{"timestamp": ts(time.Duration(i) * time.Minute), "severity": "ERROR",
			"jsonPayload": map[string]any{"message": "task: failure", "err": "launch job 1234567" + string(rune('0'+i)) + ": boom"}})
	}
	es = append(es,
		map[string]any{"timestamp": ts(3 * time.Hour), "severity": "WARNING", "jsonPayload": map[string]any{"message": "no capacity, try next",
			"err": `launcher: no capacity: googleapi: Error 403: FORBIDDEN: errors:{code:"QUOTA_EXCEEDED" message:"Quota 'N2D_CPUS' exceeded.  Limit: 16.0 in region us-central1."}`}},
		map[string]any{"timestamp": ts(2 * time.Hour), "severity": "ERROR", "httpRequest": map[string]any{"status": 500, "requestUrl": "https://x/tasks/launch"}})
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": es})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.errors")
	want(t, r, provider.Fail, "6 errors in 1h, 7 in 24h, 1 warnings")
	want(t, r, provider.Fail, "6x (1h: 6) E task: failure: launch job N: boom")
	want(t, r, provider.Fail, "Quota 'N2D_CPUS' exceeded")
	want(t, r, provider.Fail, "HTTP 500 /tasks/launch")
}

// TestErrorsManyWarnings: with more warnings than one read has, an older error
// still counts.
func TestErrorsManyWarnings(t *testing.T) {
	line := func(at time.Time, sev string) LogEntry {
		return LogEntry{Timestamp: at, Severity: sev, JSONPayload: map[string]any{"message": sev + " line"}}
	}
	api := &sevAPI{API: healthy(statusServer(t, 200).URL)}
	for i := range 3500 {
		api.es = append(api.es, line(now.Add(-time.Duration(i)*time.Second), "WARNING"))
	}
	api.es = append(api.es, line(now.Add(-20*time.Hour), "ERROR"))
	c := &Checker{API: api, F: &Facts{Project: proj, Name: "jobvm"}, Now: func() time.Time { return now }}
	want(t, c.errors(t.Context()), provider.Warn, "1 errors in 24h (0 in 1h), at least 3000 warnings")
}

// sevAPI is a Cloud Logging with the severity filter and pages.
type sevAPI struct {
	API
	es []LogEntry
}

func (a *sevAPI) Post(_ context.Context, _ string, body, out any) error {
	b := body.(map[string]any)
	filter := b["filter"].(string)
	es := slices.DeleteFunc(slices.Clone(a.es), func(e LogEntry) bool {
		return strings.Contains(filter, "severity>=ERROR") && e.Severity != "ERROR" ||
			strings.Contains(filter, `jsonPayload.message="cache sign: error"`) && e.JSONPayload["message"] != "cache sign: error"
	})
	from := 0
	if s, ok := b["pageToken"].(string); ok {
		from, _ = strconv.Atoi(s)
	}
	to := min(len(es), from+b["pageSize"].(int))
	page := map[string]any{"entries": es[from:to]}
	if to < len(es) {
		page["nextPageToken"] = strconv.Itoa(to)
	}
	j, err := json.Marshal(page)
	if err != nil {
		return err
	}
	return json.Unmarshal(j, out)
}

func TestTerraform(t *testing.T) {
	srv := statusServer(t, 200)
	dir := t.TempDir()
	state := `{"outputs":{
	  "webhook_url":{"value":"` + srv.URL + `/webhook","type":"string"},
	  "cache_bucket":{"value":"other-bucket","type":"string"},
	  "setup_url":{"value":"https://x/setup?token=SECRET","type":"string","sensitive":true}}}`
	if err := os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	f := healthy(srv.URL)
	fx := Discover(context.Background(), f, provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg, TerraformDir: dir})
	if _, ok := fx.TFOutputs["setup_url"]; ok {
		t.Fatal("a sensitive output was read")
	}
	c := &Checker{API: f, F: fx, HTTP: srv.Client(), Now: func() time.Time { return now }}
	want(t, runCheck(t, c, "gcp.terraform"), provider.Fail, "cache_bucket: state other-bucket, live cb")
	os.WriteFile(filepath.Join(dir, ".terraform.tfstate.lock.info"), []byte("{}"), 0o600)
	os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte(`{"outputs":{}}`), 0o600)
	fx = Discover(context.Background(), f, provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg, TerraformDir: dir})
	c.F = fx
	want(t, runCheck(t, c, "gcp.terraform"), provider.Warn, "locked")
}

func TestDoctorDiscover(t *testing.T) {
	srv := statusServer(t, 200)
	d := &Doctor{API: healthy(srv.URL), HTTP: srv.Client(), Now: func() time.Time { return now }}
	inst, checks, err := d.Discover(context.Background(), provider.DoctorOptions{Project: proj})
	if err != nil {
		t.Fatal(err)
	}
	if inst.ControllerURL != srv.URL || inst.RunnerScope != "repo" || len(inst.Owners) != 1 || len(checks) < 16 {
		t.Fatalf("install %+v, %d checks", inst, len(checks))
	}
	if _, _, err := d.Discover(context.Background(), provider.DoctorOptions{}); err == nil {
		t.Fatal("no project: want an error")
	}
	if _, err := provider.NewDoctor("gcp"); err != nil {
		t.Fatal("gcp doctor is not registered")
	}
}

func TestSerialAndFind(t *testing.T) {
	f := newFake()
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-b": map[string]any{"instances": []any{vm("jobvm-9", "RUNNING", time.Minute, sub)}}}})
	f.set("GET", computeAPI+"projects/p1/zones/us-central1-a/instances/jobvm-9/serialPort", map[string]any{"contents": "a\nb\n"})
	zone, err := FindVM(context.Background(), f, proj, reg, "jobvm-9")
	if err != nil || zone != "us-central1-a" {
		t.Fatalf("FindVM: %q %v", zone, err)
	}
	out, err := SerialOutput(context.Background(), f, proj, zone, "jobvm-9")
	if err != nil || out != "a\nb\n" {
		t.Fatalf("SerialOutput: %q %v", out, err)
	}
}

// gcp.errors reads only the log lines of the controller service. The
// Cloud Audit Logs entries of GCE are not in its filter: a delete that
// cancels a hedge insert gives an expected ERROR entry there
// (OPERATION_CANCELED_BY_USER), and the check must not count it.
func TestErrorsFilterControllerOnly(t *testing.T) {
	got := errorsFilter("jobvm-controller", now)
	for _, w := range []string{`resource.type="cloud_run_revision"`, `resource.labels.service_name="jobvm-controller"`, "severity>=WARNING"} {
		if !strings.Contains(got, w) {
			t.Errorf("filter %q; want %q", got, w)
		}
	}
	for _, no := range []string{"cloudaudit", "gce_instance", "activity"} {
		if strings.Contains(got, no) {
			t.Errorf("filter %q reads the audit log (%q)", got, no)
		}
	}
}

// TestTerraformRemoteState: with a gcs backend in main.tf, the doctor
// does not read a local state. The check is a SKIP with a fix that the
// user can do, not a WARN about a missing terraform.tfstate.
func TestTerraformRemoteState(t *testing.T) {
	srv := statusServer(t, 200)
	dir := t.TempDir()
	mainTF := "terraform {\n  backend \"gcs\" {\n    bucket = \"b\"\n    prefix = \"jobvm/p/jobvm\"\n  }\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(mainTF), 0o600); err != nil {
		t.Fatal(err)
	}
	f := healthy(srv.URL)
	fx := Discover(context.Background(), f, provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg, TerraformDir: dir})
	c := &Checker{API: f, F: fx, HTTP: srv.Client(), Now: func() time.Time { return now }}
	r := runCheck(t, c, "gcp.terraform")
	want(t, r, provider.Skip, "remote state (backend gcs): the doctor reads only local state")
	if !strings.Contains(r.Fix, "terraform -chdir="+dir+" output") {
		t.Errorf("fix %q does not name terraform -chdir=DIR output", r.Fix)
	}
	// A commented backend block is not a remote state.
	os.WriteFile(filepath.Join(dir, "main.tf"), []byte("# backend \"gcs\" {\n"), 0o600)
	c.F = Discover(context.Background(), f, provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg, TerraformDir: dir})
	want(t, runCheck(t, c, "gcp.terraform"), provider.Warn, "state:")
}

// TestErrorsCacheFault: a temporary fault of the object store writes WARN lines.
// A fault of some minutes is a FAIL; a short one is one error, also with many
// lines. An older fault shows also behind many other warnings.
func TestErrorsCacheFault(t *testing.T) {
	line := func(ago time.Duration, msg string) LogEntry {
		return LogEntry{Timestamp: now.Add(-ago), Severity: "WARNING", JSONPayload: map[string]any{"message": msg, "err": "GET gs://b: HTTP 503"}}
	}
	var long, short, behind []LogEntry
	for i := range 180 { // 3 hours, one line each minute
		long = append(long, line(time.Duration(i)*time.Minute, "cache sign: error"))
	}
	for range 30 {
		short = append(short, line(5*time.Minute, "cache sign: error"))
	}
	for i := range 3500 {
		behind = append(behind, line(time.Duration(i)*time.Second, "other"))
	}
	behind = append(behind, line(20*time.Hour, "cache sign: error"))
	var single, gaps, both []LogEntry
	for i := range 5 {
		single = append(single, line(time.Duration(i)*11*time.Minute, "cache sign: error"))
		gaps = append(gaps, line(time.Duration(2*i)*time.Minute, "cache sign: error"))
	}
	for i := range 3 {
		e := line(time.Duration(i)*11*time.Minute, "cache sign: error")
		both = append(both, e)
		e.Severity = "ERROR"
		both = append(both, e)
	}
	for name, c := range map[string]struct {
		es   []LogEntry
		st   provider.Status
		text string
	}{
		"3 hours":         {long, provider.Fail, "0 errors in 1h, 0 in 24h, temporary cache faults in 180 min of 24h, 180 warnings"},
		"short":           {short, provider.Warn, "0 errors in 24h (0 in 1h), temporary cache faults in 1 min of 24h, 30 warnings"},
		"5 single faults": {single, provider.Warn, "0 errors in 24h (0 in 1h), temporary cache faults in 5 min of 24h, 5 warnings"},
		"5 of 10 minutes": {gaps, provider.Fail, "0 errors in 1h, 0 in 24h, temporary cache faults in 5 min of 24h, 5 warnings"},
		"WARN and ERROR":  {both, provider.Warn, "3 errors in 24h (3 in 1h), 3 warnings"},
		"many others":     {behind, provider.Warn, "0 errors in 24h (0 in 1h), temporary cache faults in 1 min of 24h, at least 3001 warnings"},
	} {
		t.Run(name, func(t *testing.T) {
			api := &sevAPI{API: healthy(statusServer(t, 200).URL), es: c.es}
			want(t, (&Checker{API: api, F: &Facts{Project: proj, Name: "jobvm"}, Now: func() time.Time { return now }}).errors(t.Context()), c.st, c.text)
		})
	}
}

// The state of a backend "local" can be in another folder. The check reads
// that file, and not terraform.tfstate of the install folder.
func TestTerraformStatePath(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	const block = "terraform {\n  backend \"local\" {\n    path = \"%s\"\n  }\n}\n"
	write := func(dir, name, text string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(dir string) provider.Result {
		fx := Discover(context.Background(), f, provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg, TerraformDir: dir})
		return runCheck(t, &Checker{API: f, F: fx, HTTP: srv.Client(), Now: func() time.Time { return now }}, "gcp.terraform")
	}
	away := t.TempDir()
	abs := filepath.Join(away, "acme.tfstate")
	state := `{"outputs":{"webhook_url":{"value":"` + srv.URL + `/webhook"}}}`
	write(away, "acme.tfstate", state)

	// main.tf names an absolute path, before the first init.
	dir := t.TempDir()
	write(dir, "main.tf", fmt.Sprintf(block, abs))
	want(t, check(dir), provider.Pass, "1 outputs match")
	write(away, ".acme.tfstate.lock.info", "{}")
	want(t, check(dir), provider.Warn, "locked")

	// Another .tf file names a relative path: it is relative to the folder.
	dir = t.TempDir()
	write(dir, "main.tf", "# backend \"local\" is in backend.tf\n")
	write(dir, "backend.tf", fmt.Sprintf(block, "state/x.tfstate"))
	want(t, check(dir), provider.Warn, filepath.Join(dir, "state", "x.tfstate"))
	write(dir, "state/x.tfstate", state)
	want(t, check(dir), provider.Pass, "1 outputs match")

	// After init, Terraform writes the backend: it has the values of
	// -backend-config too.
	dir = t.TempDir()
	write(dir, "main.tf", "terraform {\n  backend \"local\" {}\n}\n")
	write(dir, ".terraform/terraform.tfstate", `{"version":3,"backend":{"type":"local","config":{"path":"`+abs+`","workspace_dir":null}}}`)
	want(t, check(dir), provider.Warn, "locked")

	// Another backend: the doctor has no state to read.
	dir = t.TempDir()
	write(dir, "main.tf", "terraform {\n  cloud {}\n}\n")
	write(dir, ".terraform/terraform.tfstate", `{"version":3,"backend":{"type":"cloud","config":{"token":"SECRET"}}}`)
	r := check(dir)
	want(t, r, provider.Skip, "remote state (backend cloud)")
	if strings.Contains(fmt.Sprint(r), "SECRET") {
		t.Error("the check shows a value of the backend")
	}
}
