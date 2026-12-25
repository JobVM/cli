// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// fakeAPI answers from canned JSON. A key is "GET url" or "POST url"; a key
// without a query matches any query. A value of type error is returned as is.
type fakeAPI struct {
	mu    sync.Mutex
	resp  map[string]any
	calls []string
}

func newFake() *fakeAPI { return &fakeAPI{resp: map[string]any{}} }

func (f *fakeAPI) set(method, url string, v any) { f.resp[method+" "+url] = v }

func (f *fakeAPI) answer(method, url string, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, method+" "+url)
	f.mu.Unlock()
	v, ok := f.resp[method+" "+url]
	if !ok {
		base, _, _ := strings.Cut(url, "?")
		v, ok = f.resp[method+" "+base]
	}
	if !ok {
		return &HTTPError{Code: 404, Msg: "fake: no answer for " + method + " " + url}
	}
	if err, isErr := v.(error); isErr {
		return err
	}
	b, err := json.Marshal(v)
	if s, isStr := v.(string); isStr {
		b = []byte(s)
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (f *fakeAPI) Get(_ context.Context, url string, out any) error { return f.answer("GET", url, out) }
func (f *fakeAPI) Post(_ context.Context, url string, _ any, out any) error {
	return f.answer("POST", url, out)
}

var now = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

const (
	proj  = "p1"
	reg   = "us-central1"
	ctlSA = "jobvm-controller@p1.iam.gserviceaccount.com"
	runSA = "jobvm-runner@p1.iam.gserviceaccount.com"
	queue = "projects/p1/locations/us-central1/queues/jobvm-tasks"
	// doneQueue is the completion queue (JOBVM_TASKS_COMPLETION_QUEUE).
	doneQueue = "projects/p1/locations/us-central1/queues/jobvm-tasks-done"
	sub       = "projects/p1/regions/us-central1/subnetworks/jobvm-runners"
	net       = "https://www.googleapis.com/compute/v1/projects/p1/global/networks/jobvm"
)

func ts(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }

// healthy returns a fake with a complete, healthy NAT install. The extra
// items go to the env of the controller.
func healthy(statusURL string, extra ...map[string]any) *fakeAPI {
	f := newFake()
	env := []map[string]any{
		{"name": "JOBVM_PROJECT", "value": proj},
		{"name": "JOBVM_REGION", "value": reg},
		{"name": "JOBVM_SUBNETWORK", "value": sub},
		{"name": "JOBVM_RUNNER_SA", "value": runSA},
		{"name": "JOBVM_EXTERNAL_IP", "value": "false"},
		// One default x64 family (n2d): the quota checks of these tests were
		// written for n2d. quotafit_test.go tests the default list.
		{"name": "JOBVM_DEFAULT_FAMILIES_X64", "value": "n2d"},
		{"name": "JOBVM_NETWORK_TAGS", "value": "jobvm-runner"},
		{"name": "JOBVM_IMAGE_X64", "value": "projects/p1/global/images/family/x"},
		{"name": "JOBVM_IMAGE_ARM64", "value": "projects/p1/global/images/family/a"},
		{"name": "JOBVM_ALLOWED_OWNERS", "value": "acme"},
		{"name": "JOBVM_RUNNER_SCOPE", "value": "repo"},
		{"name": "JOBVM_CACHE_BUCKET", "value": "cb"},
		{"name": "JOBVM_VERSION", "value": "0.1.0"},
		{"name": "JOBVM_CACHE_BUNDLE", "value": "gs://ab/jobvm-cache/0.1.0/jobvm-cache-{arch}.tar.gz"},
		{"name": "JOBVM_REGISTRY_MIRRORS", "value": "docker.io=https://us-central1-docker.pkg.dev/p1/jobvm-dockerhub"},
		{"name": "JOBVM_DOCKER_CACHE", "value": "us-central1-docker.pkg.dev/p1/jobvm-buildcache"},
		{"name": "JOBVM_TASKS_QUEUE", "value": queue},
		{"name": "JOBVM_TASKS_COMPLETION_QUEUE", "value": doneQueue},
		{"name": "JOBVM_TASKS_SA", "value": ctlSA},
		{"name": "JOBVM_BILLING_DATASET", "value": "jobvm_billing"},
		{"name": "JOBVM_SERVICE_URL", "value": statusURL},
		{"name": "JOBVM_WEBHOOK_SECRET", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "jobvm-webhook-secret", "version": "latest"}}},
		{"name": "GITHUB_TOKEN", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "jobvm-github-token", "version": "latest"}}},
	}
	env = append(env, extra...)
	f.set("GET", runAPI+"projects/p1/locations/us-central1/services/jobvm-controller", map[string]any{
		"name": "jobvm-controller", "uri": statusURL, "urls": []string{statusURL},
		"latestReadyRevision": "projects/p1/locations/us-central1/services/jobvm-controller/revisions/r1",
		"terminalCondition":   map[string]any{"state": "CONDITION_SUCCEEDED"},
		"template": map[string]any{"serviceAccount": ctlSA,
			"containers": []any{map[string]any{"image": "reg/controller:dev", "env": env}}},
	})
	f.set("GET", runAPI+"projects/p1/locations/us-central1/services", map[string]any{"services": []any{
		map[string]any{"name": "projects/p1/locations/us-central1/services/jobvm-controller",
			"labels": map[string]any{"jobvm": "controller", "jobvm-install": "jobvm"}}}})
	f.set("GET", bigqueryAPI+"projects/p1/datasets/jobvm_billing", map[string]any{"location": "US"})
	f.set("GET", bigqueryAPI+"projects/p1/datasets/jobvm_billing/tables", map[string]any{"tables": []any{
		map[string]any{"tableReference": map[string]any{"tableId": "gcp_billing_export_resource_v1_000000_AAAAAA_000000"}}}})
	var svcs []any
	for _, a := range RequiredAPIs {
		svcs = append(svcs, map[string]any{"config": map[string]any{"name": a}})
	}
	f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": svcs})
	f.set("GET", iamAPI+"projects/p1/serviceAccounts/"+ctlSA, map[string]any{"email": ctlSA})
	f.set("GET", iamAPI+"projects/p1/serviceAccounts/"+runSA, map[string]any{"email": runSA})
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/compute.instanceAdmin.v1", "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": "roles/cloudtasks.enqueuer", "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": "roles/logging.logWriter", "members": []string{"serviceAccount:" + ctlSA, "serviceAccount:" + runSA}},
		map[string]any{"role": "roles/monitoring.metricWriter", "members": []string{"serviceAccount:" + runSA}},
		map[string]any{"role": "roles/cloudquotas.viewer", "members": []string{"serviceAccount:" + ctlSA}},
	}})
	actAs := map[string]any{"bindings": []any{map[string]any{"role": "roles/iam.serviceAccountUser", "members": []string{"serviceAccount:" + ctlSA}}}}
	f.set("POST", iamAPI+"projects/p1/serviceAccounts/"+runSA+":getIamPolicy", actAs)
	f.set("POST", iamAPI+"projects/p1/serviceAccounts/"+ctlSA+":getIamPolicy", actAs)
	f.set("GET", tasksAPI+queue, map[string]any{"state": "RUNNING"})
	f.set("GET", tasksAPI+queue+"/tasks", map[string]any{})
	f.set("GET", tasksAPI+doneQueue, map[string]any{"state": "RUNNING"})
	f.set("GET", tasksAPI+doneQueue+"/tasks", map[string]any{})
	for _, s := range []string{"jobvm-webhook-secret", "jobvm-github-token"} {
		f.set("GET", secretsAPI+"projects/p1/secrets/"+s+"/versions", map[string]any{"versions": []any{map[string]any{"name": "v/1", "createTime": ts(time.Hour)}}})
		f.set("POST", secretsAPI+"projects/p1/secrets/"+s+":getIamPolicy", map[string]any{"bindings": []any{
			map[string]any{"role": "roles/secretmanager.secretAccessor", "members": []string{"serviceAccount:" + ctlSA}}}})
	}
	f.set("GET", computeAPI+sub, map[string]any{"selfLink": "https://www.googleapis.com/compute/v1/" + sub, "name": "jobvm-runners",
		"network": net, "ipCidrRange": "10.64.0.0/16", "privateIpGoogleAccess": true})
	f.set("GET", computeAPI+"projects/p1/regions/us-central1/routers", map[string]any{"items": []any{map[string]any{
		"name": "jobvm", "network": net, "nats": []any{map[string]any{"name": "jobvm",
			"sourceSubnetworkIpRangesToNat": "ALL_SUBNETWORKS_ALL_IP_RANGES", "minPortsPerVm": 1024,
			"enableDynamicPortAllocation": false, "natIpAllocateOption": "AUTO_ONLY",
			"tcpTimeWaitTimeoutSec": 30, "effectiveTcpTimeWaitTimeoutSec": 30}}}}})
	f.set("GET", computeAPI+"projects/p1/global/firewalls", map[string]any{"items": []any{map[string]any{
		"name": "jobvm-iap-ssh", "network": net, "direction": "INGRESS", "sourceRanges": []string{"35.235.240.0/20"},
		"targetTags": []string{"jobvm-runner"}, "allowed": []any{map[string]any{"IPProtocol": "tcp", "ports": []string{"22"}}}}}})
	f.set("GET", computeAPI+"projects/p1/global/images/family/x", map[string]any{"name": "x-1", "status": "READY", "architecture": "X86_64", "creationTimestamp": ts(48 * time.Hour)})
	f.set("GET", computeAPI+"projects/p1/global/images/family/a", map[string]any{"name": "a-1", "status": "READY", "architecture": "ARM64", "creationTimestamp": ts(48 * time.Hour)})
	f.set("GET", computeAPI+"projects/p1/regions/us-central1", map[string]any{"quotas": []any{
		map[string]any{"metric": "CPUS", "limit": 200, "usage": 0},
		map[string]any{"metric": "N2D_CPUS", "limit": 100, "usage": 0},
		map[string]any{"metric": "C4A_CPUS", "limit": 100, "usage": 0},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 4096, "usage": 0},
	}})
	f.set("GET", computeAPI+"projects/p1", map[string]any{"quotas": []any{map[string]any{"metric": "CPUS_ALL_REGIONS", "limit": 100, "usage": 0}}})
	age := 7
	one := 1
	f.set("GET", storageAPI+"b/cb", map[string]any{"location": "US-CENTRAL1",
		"iamConfiguration": map[string]any{"publicAccessPrevention": "enforced"},
		"lifecycle": map[string]any{"rule": []any{
			map[string]any{"action": map[string]any{"type": "Delete"}, "condition": map[string]any{"age": one, "matchesPrefix": []string{"actions-cache/_uploads/"}}},
			map[string]any{"action": map[string]any{"type": "Delete"}, "condition": map[string]any{"age": age}},
		}}})
	for _, a := range []string{"x64", "arm64"} {
		f.set("GET", storageAPI+"b/ab/o/jobvm-cache%2F0.1.0%2Fjobvm-cache-"+a+".tar.gz", map[string]any{"size": "100", "updated": ts(time.Hour)})
	}
	f.set("GET", artifactAPI+mirrorRepoName, map[string]any{"format": "DOCKER", "mode": "REMOTE_REPOSITORY",
		"cleanupPolicies": map[string]any{"delete-old": map[string]any{"action": "DELETE"}}})
	f.set("GET", artifactAPI+mirrorRepoName+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/artifactregistry.reader", "members": []string{"serviceAccount:" + runSA}}}})
	f.set("GET", artifactAPI+buildcacheRepoName, map[string]any{"format": "DOCKER", "mode": "STANDARD_REPOSITORY",
		"cleanupPolicies": map[string]any{"delete-old": map[string]any{"action": "DELETE"}, "delete-untagged": map[string]any{"action": "DELETE"}}})
	f.set("GET", artifactAPI+buildcacheRepoName+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/artifactregistry.writer", "members": []string{"serviceAccount:" + runSA}}}})
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{}})
	f.set("GET", computeAPI+"projects/p1/global/images", map[string]any{"items": []any{}})
	f.set("GET", computeAPI+"projects/p1", map[string]any{"quotas": []any{map[string]any{"metric": "IMAGES", "limit": 100, "usage": 10}}})
	f.set("GET", schedulerAPI+"projects/p1/locations/us-central1/jobs/jobvm-janitor", map[string]any{
		"state": "ENABLED", "schedule": "*/10 * * * *", "lastAttemptTime": ts(4 * time.Minute),
		"httpTarget": map[string]any{"uri": statusURL + "/tasks/janitor"}})
	f.set("POST", loggingAPI+"entries:list", map[string]any{})
	hdbInfos(f, "-1", "6000000", "-1", "2000000")
	return f
}

func statusServer(t *testing.T, code int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			fmt.Fprintln(w, `{"version":"0.1.0","bundle_hash_check":{"mode":"enforce","state":"loaded","hashed":{"jobvm-cache-bundle":true}}}`)
			return
		}
		if r.URL.Path == "/healthz/startup" {
			fmt.Fprintln(w, "ok") // the warm-up is done (startup_test.go has the other answers)
			return
		}
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(code)
		fmt.Fprintln(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// checker discovers the install from the fake.
func checker(t *testing.T, f *fakeAPI, srv *httptest.Server, params map[string]string) *Checker {
	t.Helper()
	fx := Discover(context.Background(), f, provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg, Params: params})
	return &Checker{API: f, F: fx, HTTP: srv.Client(), Now: func() time.Time { return now }}
}

func runCheck(t *testing.T, c *Checker, id string) provider.Result {
	t.Helper()
	for _, ch := range c.Checks() {
		if ch.ID == id {
			r := ch.Run(context.Background())
			guided(t, id, r)
			return r
		}
	}
	t.Fatalf("no check %s", id)
	return provider.Result{}
}

// guided tells an error for a WARN or a FAIL that does not tell what to do.
func guided(t *testing.T, id string, r provider.Result) {
	t.Helper()
	if (r.Status == provider.Warn || r.Status == provider.Fail) && strings.TrimSpace(r.Fix) == "" {
		t.Errorf("%s: %s %q has no guidance: fix %q", id, r.Status, r.Reason, r.Fix)
	}
	if strings.Contains(r.Fix, thisCheck) {
		t.Errorf("%s: the fix has no check ID: %q", id, r.Fix)
	}
}

func want(t *testing.T, r provider.Result, s provider.Status, sub string) {
	t.Helper()
	all := r.Reason + " | " + strings.Join(r.Details, " | ")
	if r.Status != s || (sub != "" && !strings.Contains(all, sub)) {
		t.Errorf("got %s %q (details %v, fix %q); want %s containing %q", r.Status, r.Reason, r.Details, r.Fix, s, sub)
	}
}
