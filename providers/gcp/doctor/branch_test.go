// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/internal/poolwire"
	"github.com/jobvm/cli/provider"
)

func TestInsideFactsAndChecks(t *testing.T) {
	environ := []string{
		"NO_EQUALS",
		"OTHER_VAR=ignored",
		"K_SERVICE=team-controller",
		"JOBVM_PROJECT=test-proj",
		"JOBVM_REGION=europe-west4",
		"JOBVM_SERVICE_URL=https://ctl.example",
		"JOBVM_TASKS_SA=ctl@test-proj.iam.gserviceaccount.com",
		"JOBVM_WEBHOOK_SECRET=drop-secret",
		"JOBVM_API_TOKEN=drop-token",
		"JOBVM_SEAL_KEY=drop-key",
		"JOBVM_DB_PASSWORD=drop-pw",
		"JOBVM_GITHUB_APP=drop-app",
	}
	f := InsideFacts(environ, nil)
	if f.Name != "team" || f.Project != "test-proj" || f.Region != "europe-west4" || f.Params == nil {
		t.Fatalf("InsideFacts() = %+v", f)
	}
	if f.Service == nil || f.Service.URI != "https://ctl.example" || f.Service.Template.ServiceAccount != "ctl@test-proj.iam.gserviceaccount.com" {
		t.Fatalf("InsideFacts Service = %+v", f.Service)
	}
	for _, k := range []string{"JOBVM_WEBHOOK_SECRET", "JOBVM_API_TOKEN", "JOBVM_SEAL_KEY", "JOBVM_DB_PASSWORD", "JOBVM_GITHUB_APP", "OTHER_VAR"} {
		if _, ok := f.Env[k]; ok {
			t.Errorf("InsideFacts kept %s", k)
		}
	}

	def := InsideFacts(nil, map[string]string{"max-vms": "5"})
	if def.Name != "jobvm" || def.Region != "us-central1" || def.Params["max-vms"] != "5" {
		t.Fatalf("InsideFacts defaults = %+v", def)
	}

	api := newFake()
	inChecks := InsideChecks(api, def)
	if len(inChecks) == 0 {
		t.Fatal("InsideChecks returned none")
	}
	telChecks := TelemetryChecks(api, def)
	if len(telChecks) != len(TelemetryIDs) {
		t.Fatalf("TelemetryChecks len = %d, want %d", len(telChecks), len(TelemetryIDs))
	}
}

func TestLicensePoolAdvisorUsageAndCostAccuracyBranches(t *testing.T) {
	ctx := context.Background()
	noSvc := &Checker{API: newFake(), F: &Facts{Name: "jobvm", Project: "test-proj", Region: "us-central1", Env: map[string]string{}}, Now: func() time.Time { return now }}
	for name, fn := range map[string]func(context.Context) provider.Result{
		"license":      noSvc.licenseCheck,
		"vendortel":    noSvc.vendorTelemetryCheck,
		"poolAdvisor":  noSvc.poolAdvisor,
		"jobUsage":     noSvc.jobUsage,
		"costAccuracy": noSvc.costAccuracy,
	} {
		if r := fn(ctx); r.Status != provider.Skip {
			t.Errorf("%s without Service = %+v, want SKIP", name, r)
		}
	}

	// With Service present: missing bucket, API error, and valid states.
	api := newFake()
	fx := &Facts{
		Name:    "jobvm",
		Project: "test-proj",
		Region:  "us-central1",
		Service: &Service{URI: "https://ctl.example"},
		Env:     map[string]string{},
	}
	c := &Checker{API: api, F: fx, Now: func() time.Time { return now }}

	if r := c.licenseCheck(ctx); r.Status != provider.Warn {
		t.Errorf("licenseCheck no bucket = %+v", r)
	}
	if r := c.poolAdvisor(ctx); r.Status != provider.Skip {
		t.Errorf("poolAdvisor no bucket = %+v", r)
	}
	if r := c.vendorTelemetryCheck(ctx); r.Status != provider.Pass {
		t.Errorf("vendorTelemetryCheck = %+v", r)
	}

	fx.Env["JOBVM_STATE_BUCKET"] = "ab"
	// Missing snapshot in poolAdvisor -> SKIP.
	if r := c.poolAdvisor(ctx); r.Status != provider.Skip {
		t.Errorf("poolAdvisor no object = %+v", r)
	}
	// Stored snapshot in poolAdvisor -> PASS; also test PoolAdvisorResult branches.
	snap := poolwire.Snapshot{
		At:        now.Add(-10 * time.Minute),
		MinuteUSD: 0.20,
		Advice: []poolwire.Advice{
			{Enable: false, Measured: false, JobsPerWeek: 3, Weeks: 2, NoPoolP90S: 30},
			{Enable: true, Measured: true, JobsPerWeek: 50, Weeks: 4, NoPoolP90S: 35},
		},
	}
	api.set("GET", storageAPI+"b/ab/o/"+url.PathEscape("state/pool/production/advice.json"), snap)
	if r := c.poolAdvisor(ctx); r.Status != provider.Pass {
		t.Errorf("poolAdvisor with snapshot = %+v", r)
	}
	if r := PoolAdvisorResult(poolwire.Snapshot{At: now}, now); r.Status != provider.Skip {
		t.Errorf("PoolAdvisorResult empty = %+v", r)
	}
	if r := PoolAdvisorResult(poolwire.Snapshot{At: now, Advice: []poolwire.Advice{{Enable: false}}}, now); r.Status != provider.Pass || !strings.Contains(r.Reason, "no warm pool pays off") {
		t.Errorf("PoolAdvisorResult none enabled = %+v", r)
	}

	// License check with enforce false vs true, then API 500 error.
	for _, enf := range []string{"false", "true"} {
		fx.Env["JOBVM_LICENSE_ENFORCE"] = enf
		r := c.licenseCheck(ctx)
		if r.Status != provider.Warn || !strings.Contains(strings.Join(r.Details, "\n"), "license_enforce: "+enf) {
			t.Errorf("licenseCheck(%s) = %+v", enf, r)
		}
	}
	api.set("GET", storageAPI+"b/ab/o/"+url.PathEscape("state/license/production/state.json"), &HTTPError{Code: 500, Msg: "boom"})
	if r := c.licenseCheck(ctx); r.Status != provider.Warn {
		t.Errorf("licenseCheck 500 = %+v", r)
	}
	api.set("GET", storageAPI+"b/ab/o/"+url.PathEscape("state/pool/production/advice.json"), &HTTPError{Code: 500, Msg: "boom"})
	if r := c.poolAdvisor(ctx); r.Status != provider.Warn {
		t.Errorf("poolAdvisor 500 = %+v", r)
	}

	// AccuracyResult with 0 settled jobs and costAccuracy BigQuery error -> WARN.
	rep := cost.RealReport{LastExport: now.Add(-time.Hour), Cutoff: now.Add(-25 * time.Hour), Total: cost.RealRow{Jobs: 0, Pending: 3}}
	if r := AccuracyResult(rep); r.Status != provider.Skip || !strings.Contains(r.Reason, "no settled jobs yet") {
		t.Errorf("AccuracyResult 0 jobs = %+v", r)
	}
	fx.Env["JOBVM_BILLING_VIEW"] = "test-proj.ds.v"
	api.set("POST", bigqueryAPI+"projects/test-proj/queries", &HTTPError{Code: 500, Msg: "bq boom"})
	if r := c.costAccuracy(ctx); r.Status != provider.Warn {
		t.Errorf("costAccuracy bq 500 = %+v", r)
	}
}

func TestHTTPAPIGCSStateAndTargets(t *testing.T) {
	ctx := context.Background()

	// HTTPError helpers.
	if err := (&HTTPError{Code: 403, Reason: "USER_PROJECT_DENIED"}); !IsProjectNotReady(err) || !IsDenied(err) || IsNotFound(err) {
		t.Fatalf("HTTPError predicates failed for %v", err)
	}
	if !IsProjectNotReady(&HTTPError{Code: 403, Msg: "Caller does not have required permission to use project x"}) {
		t.Fatal("IsProjectNotReady msg match failed")
	}
	if IsProjectNotReady(&HTTPError{Code: 500, Reason: "USER_PROJECT_DENIED"}) {
		t.Fatal("IsProjectNotReady accepted 500")
	}
	long := strings.Repeat("a word ", 50) + "\nsecond"
	if got := firstLine(long); len(got) > 300 || !strings.HasSuffix(got, "a word...") && !strings.HasSuffix(got, " a...") {
		t.Errorf("firstLine = %q", got)
	}

	// HTTP Server for HTTPAPI, GCSState, UsageTarget, ControllerEnv, SpendTarget.
	var svcMode = "ok"
	var genHdr = "42"
	var putStatus = http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("X-Goog-User-Project") != "test-proj" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"message":"missing auth","details":[{"reason":"AUTH_ERR"}]}}`)
			return
		}
		switch {
		case r.URL.Path == "/echo":
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			_ = json.NewEncoder(w).Encode(map[string]string{"method": r.Method, "k": in["k"]})
		case r.URL.Path == "/plain-err":
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, "gateway down\ndetail")
		case strings.HasPrefix(r.URL.Path, "/storage/v1/b/ab/o/"):
			if strings.Contains(r.URL.Path, "missing") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if strings.Contains(r.URL.Path, "err500") {
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, "boom")
				return
			}
			if genHdr != "" {
				w.Header().Set("X-Goog-Generation", genHdr)
			}
			io.WriteString(w, `{"ok":true}`)
		case strings.HasPrefix(r.URL.Path, "/upload/storage/v1/b/ab/o"):
			w.WriteHeader(putStatus)
			io.WriteString(w, `{"generation":"43"}`)
		case strings.HasSuffix(r.URL.Path, "/services/jobvm-controller"):
			switch svcMode {
			case "404":
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"error":{"message":"not found"}}`)
			case "nobucket":
				io.WriteString(w, `{"name":"jobvm-controller","template":{"containers":[{"env":[{"name":"JOBVM_ENV","value":"staging"}]}]}}`)
			case "badlimit":
				io.WriteString(w, `{"name":"jobvm-controller","template":{"containers":[{"env":[{"name":"JOBVM_STATE_BUCKET","value":"ab"},{"name":"JOBVM_JOB_LIMIT_MONTHLY","value":"-5"}]}]}}`)
			default:
				io.WriteString(w, `{"name":"jobvm-controller","template":{"containers":[{"env":[{"name":"JOBVM_STATE_BUCKET","value":"ab"},{"name":"JOBVM_ENV","value":"staging"},{"name":"JOBVM_JOB_LIMIT_MONTHLY","value":"100"},{"name":"JOBVM_MAX_VMS","value":"10"}]}]}}`)
			}
		}
	}))
	defer srv.Close()

	hapi := &HTTPAPI{
		Client:       &http.Client{Transport: rewriteTransport{base: srv.URL, rt: http.DefaultTransport}},
		Token:        "tok",
		QuotaProject: "test-proj",
	}

	// Get (*string and nil out), Post, Patch, unmarshalable input, structured and plain HTTP errors.
	var rawStr string
	if err := hapi.Get(ctx, srv.URL+"/echo", &rawStr); err != nil || !strings.Contains(rawStr, "GET") {
		t.Fatalf("HTTPAPI.Get(*string) = %q, %v", rawStr, err)
	}
	if err := hapi.Post(ctx, srv.URL+"/echo", map[string]string{"k": "v"}, nil); err != nil {
		t.Fatalf("HTTPAPI.Post(nil out) = %v", err)
	}
	var patchOut map[string]string
	if err := hapi.Patch(ctx, srv.URL+"/echo", map[string]string{"k": "p"}, &patchOut); err != nil || patchOut["method"] != http.MethodPatch {
		t.Fatalf("HTTPAPI.Patch = %v, %v", patchOut, err)
	}
	if err := hapi.Post(ctx, srv.URL+"/echo", make(chan int), nil); err == nil {
		t.Fatal("HTTPAPI.Post channel succeeded")
	}
	if err := hapi.Get(ctx, srv.URL+"/plain-err", nil); err == nil || !strings.Contains(err.Error(), "gateway down") {
		t.Fatalf("HTTPAPI plain error = %v", err)
	}
	noAuth := &HTTPAPI{Client: srv.Client()}
	var he *HTTPError
	if err := noAuth.Get(ctx, srv.URL+"/echo", nil); !errors.As(err, &he) || he.Reason != "AUTH_ERR" {
		t.Fatalf("HTTPAPI structured error = %v", err)
	}

	// GCSState Get and Put table tests.
	st := &GCSState{API: hapi, Bucket: "ab", Prefix: "state/", Base: srv.URL + "/"}
	if (&GCSState{}).base() != "https://storage.googleapis.com" {
		t.Error("default GCSState.base()")
	}
	if b, ver, err := st.Get(ctx, "k1"); err != nil || ver != "42" || !strings.Contains(string(b), "true") {
		t.Fatalf("GCSState.Get(k1) = %q, %q, %v", b, ver, err)
	}
	if b, ver, err := st.Get(ctx, "missing"); err != nil || b != nil || ver != "" {
		t.Fatalf("GCSState.Get(missing) = %q, %q, %v", b, ver, err)
	}
	if _, _, err := st.Get(ctx, "err500"); err == nil {
		t.Fatal("GCSState.Get(err500) succeeded")
	}
	genHdr = ""
	if _, _, err := st.Get(ctx, "k1"); err == nil || !strings.Contains(err.Error(), "no generation") {
		t.Fatalf("GCSState.Get no generation = %v", err)
	}
	if err := st.Put(ctx, "k1", []byte(`{}`), ""); err != nil {
		t.Fatalf("GCSState.Put create = %v", err)
	}
	putStatus = http.StatusPreconditionFailed
	if err := st.Put(ctx, "k1", []byte(`{}`), "42"); !errors.Is(err, provider.ErrStateConflict) {
		t.Fatalf("GCSState.Put conflict = %v", err)
	}
	putStatus = http.StatusInternalServerError
	if err := st.Put(ctx, "k1", []byte(`{}`), "42"); err == nil {
		t.Fatal("GCSState.Put 500 succeeded")
	}

	// UsageTarget, ControllerEnv and SpendTarget against rewritten run.googleapis.com calls.
	opts := provider.DoctorOptions{Name: "jobvm", Project: "test-proj", Region: "us-central1"}
	svcMode = "ok"
	if _, env, lim, err := UsageTarget(ctx, hapi, opts); err != nil || env != "staging" || lim != 100 {
		t.Fatalf("UsageTarget(ok) = %q, %d, %v", env, lim, err)
	}
	if v, ok := ControllerEnv(ctx, hapi, opts); !ok || v["JOBVM_ENV"] != "staging" {
		t.Fatalf("ControllerEnv(ok) = %q, %v", v, ok)
	}
	if _, env, sp, err := SpendTarget(ctx, hapi, opts); err != nil || env != "staging" || sp.MaxVMs != 10 {
		t.Fatalf("SpendTarget(ok) = %q, %+v, %v", env, sp, err)
	}

	svcMode = "badlimit"
	if _, _, _, err := UsageTarget(ctx, hapi, opts); err == nil {
		t.Fatal("UsageTarget(badlimit) succeeded")
	}
	svcMode = "nobucket"
	if _, _, _, err := UsageTarget(ctx, hapi, opts); err == nil {
		t.Fatal("UsageTarget(nobucket) succeeded")
	}
	if _, _, _, err := SpendTarget(ctx, hapi, opts); err == nil {
		t.Fatal("SpendTarget(nobucket) succeeded")
	}
	svcMode = "404"
	if _, _, _, err := UsageTarget(ctx, hapi, opts); err == nil {
		t.Fatal("UsageTarget(404) succeeded")
	}
	if _, _, _, err := SpendTarget(ctx, hapi, opts); err == nil {
		t.Fatal("SpendTarget(404) succeeded")
	}
	if _, ok := ControllerEnv(ctx, hapi, opts); ok {
		t.Fatal("ControllerEnv(404) = true")
	}

	// NewHTTPAPI with ADC JSON and with gcloud fallback.
	adcPath := filepath.Join(t.TempDir(), "adc.json")
	_ = os.WriteFile(adcPath, []byte(`{"type":"authorized_user","client_id":"i","client_secret":"s","refresh_token":"r"}`), 0o600)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)
	if cli, err := NewHTTPAPI(ctx, "test-proj"); err != nil || cli.QuotaProject != "test-proj" {
		t.Fatalf("NewHTTPAPI(ADC) = %+v, %v", cli, err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing.json"))
	binDir := t.TempDir()
	gcloud := filepath.Join(binDir, "gcloud")
	_ = os.WriteFile(gcloud, []byte("#!/bin/sh\necho fake-access-tok\n"), 0o700)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	if cli, err := NewHTTPAPI(ctx, "test-proj"); err != nil || cli.Token != "fake-access-tok" {
		t.Fatalf("NewHTTPAPI(gcloud) = %+v, %v", cli, err)
	}
	_ = os.WriteFile(gcloud, []byte("#!/bin/sh\nexit 1\n"), 0o700)
	t.Setenv("CLOUDSDK_CONFIG", t.TempDir()) // another configuration: the kept token is not good
	if _, err := NewHTTPAPI(ctx, "test-proj"); err == nil {
		t.Fatal("NewHTTPAPI(both failing) succeeded")
	}
}

type rewriteTransport struct {
	base string
	rt   http.RoundTripper
}

func (t rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, _ := url.Parse(t.base)
	cp := req.Clone(req.Context())
	cp.URL.Scheme = u.Scheme
	cp.URL.Host = u.Host
	return t.rt.RoundTrip(cp)
}

func TestSpendCheckExtraBranches(t *testing.T) {
	ctx := context.Background()
	srv := statusServer(t, 200)

	cases := []struct {
		name   string
		extra  []map[string]any
		subObj any
		status provider.Status
		substr string
	}{
		{
			name:   "non-numeric spend and bad owner limits",
			extra:  []map[string]any{envKV("JOBVM_SPEND_LIMIT_DAILY_USD", "abc"), envKV("JOBVM_SPEND_LIMIT_OWNERS", "bad")},
			status: provider.Fail,
			substr: "is not a number",
		},
		{
			name:   "negative max vms",
			extra:  []map[string]any{envKV("JOBVM_MAX_VMS", "-1")},
			status: provider.Fail,
			substr: "0 or more",
		},
		{
			name:   "max vcpus 1 warns",
			extra:  []map[string]any{envKV("JOBVM_MAX_VCPUS", "1")},
			status: provider.Warn,
			substr: "less than one 2-vCPU job",
		},
		{
			name:   "push sa without subscription",
			extra:  []map[string]any{envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_BUDGET_PUSH_SA", budgetSA)},
			status: provider.Fail,
			substr: "JOBVM_BUDGET_SUBSCRIPTION is empty",
		},
		{
			name:   "subscription without push endpoint",
			extra:  []map[string]any{envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_BUDGET_PUSH_SA", budgetSA), envKV("JOBVM_BUDGET_SUBSCRIPTION", budgetSub)},
			subObj: map[string]any{"state": "ACTIVE"},
			status: provider.Fail,
			substr: "not a push subscription",
		},
		{
			name:   "subscription wrong endpoint",
			extra:  []map[string]any{envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_BUDGET_PUSH_SA", budgetSA), envKV("JOBVM_BUDGET_SUBSCRIPTION", budgetSub)},
			subObj: map[string]any{"pushConfig": map[string]any{"pushEndpoint": "https://wrong.example/budget", "oidcToken": map[string]any{"serviceAccountEmail": budgetSA}}},
			status: provider.Fail,
			substr: "pushes to",
		},
		{
			name:   "subscription resource error",
			extra:  []map[string]any{envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_BUDGET_PUSH_SA", budgetSA), envKV("JOBVM_BUDGET_SUBSCRIPTION", budgetSub)},
			subObj: map[string]any{"state": "RESOURCE_ERROR", "pushConfig": map[string]any{"pushEndpoint": srv.URL + "/budget", "oidcToken": map[string]any{"serviceAccountEmail": budgetSA}}},
			status: provider.Fail,
			substr: "RESOURCE_ERROR",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := healthy(srv.URL, tc.extra...)
			if tc.subObj != nil {
				f.set("GET", pubsubAPI+budgetSub, tc.subObj)
			}
			c := checker(t, f, srv, nil)
			want(t, c.spendCheck(ctx), tc.status, tc.substr)
		})
	}
}

func TestInstallsListAllServicesAndUsers(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.set("GET", runLocationsAPI+"projects/test-proj/locations", map[string]any{
		"locations":     []any{map[string]any{"locationId": "us-central1"}},
		"nextPageToken": "p2",
	})
	f.set("GET", runLocationsAPI+"projects/test-proj/locations?pageToken=p2", map[string]any{
		"locations": []any{
			map[string]any{"locationId": "europe-west4"},
			map[string]any{"locationId": "me-central2"},
		},
	})

	// us-central1: own controller (token secret), another install controller (JOBVM_INSTALL plain env), and a serverless job.
	f.set("GET", runAPI+"projects/test-proj/locations/us-central1/services", map[string]any{
		"services": []any{
			map[string]any{
				"name":   "projects/test-proj/locations/us-central1/services/jobvm-controller",
				"labels": map[string]any{"jobvm": "controller", "jobvm-install": "jobvm"},
				"template": map[string]any{"containers": []any{map[string]any{
					"image": "us-central1-docker.pkg.dev/test-proj/jobvm/controller:latest",
					"env": []any{
						map[string]any{"name": "JOBVM_PROJECT", "value": "test-proj"},
						map[string]any{"name": "GITHUB_TOKEN", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "projects/test-proj/secrets/shared-gh-tok"}}},
					},
				}}},
			},
		},
		"nextPageToken": "sp2",
	})
	f.set("GET", runAPI+"projects/test-proj/locations/us-central1/services?pageToken=sp2", map[string]any{
		"services": []any{
			map[string]any{
				"name":   "projects/test-proj/locations/us-central1/services/alt-controller",
				"labels": map[string]any{"jobvm": "controller"},
				"template": map[string]any{"containers": []any{map[string]any{
					"image": "us-central1-docker.pkg.dev/test-proj/jobvm/controller:latest",
					"env": []any{
						map[string]any{"name": "JOBVM_PROJECT", "value": "test-proj"},
						map[string]any{"name": "JOBVM_INSTALL", "value": "alt"},
						map[string]any{"name": "GITHUB_TOKEN", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "shared-gh-tok"}}},
					},
				}}},
			},
		},
	})
	f.set("GET", runAPI+"projects/test-proj/locations/us-central1/jobs", map[string]any{
		"jobs": []any{
			map[string]any{
				"name":   "projects/test-proj/locations/us-central1/jobs/alt-sl",
				"labels": map[string]any{"jobvm": "serverless", "jobvm-install": "alt"},
				"template": map[string]any{"template": map[string]any{"containers": []any{
					map[string]any{"image": "us-central1-docker.pkg.dev/test-proj/jobvm/serverless:latest"},
				}}},
			},
		},
		"nextPageToken": "jp2",
	})
	f.set("GET", runAPI+"projects/test-proj/locations/us-central1/jobs?pageToken=jp2", map[string]any{
		"jobs": []any{
			map[string]any{
				"name": "projects/test-proj/locations/us-central1/jobs/custom-job",
				"template": map[string]any{"template": map[string]any{"containers": []any{
					map[string]any{"image": "us-central1-docker.pkg.dev/test-proj/jobvm/tool:1"},
				}}},
			},
		},
	})

	// europe-west4: empty; me-central2: closed region.
	f.set("GET", runAPI+"projects/test-proj/locations/europe-west4/services", map[string]any{})
	f.set("GET", runAPI+"projects/test-proj/locations/europe-west4/jobs", map[string]any{})
	f.set("GET", runAPI+"projects/test-proj/locations/me-central2/services", &HTTPError{Code: 403, Msg: "Permission denied on 'locations/me-central2' (or it may not exist)."})

	svcs, closed, err := ListAllServices(ctx, f, "test-proj")
	if err != nil {
		t.Fatalf("ListAllServices() = %v", err)
	}
	if !reflect.DeepEqual(closed, []string{"me-central2"}) {
		t.Errorf("closed = %v", closed)
	}
	if got := Installs(svcs); !reflect.DeepEqual(got, []string{"alt", "jobvm"}) {
		t.Errorf("Installs() = %v", got)
	}
	imgUsers := ImageRepoUsers(svcs, "test-proj", "us-central1", "jobvm", "jobvm")
	wantUsers := []string{
		"the Cloud Run job custom-job (us-central1)",
		"the controller of install alt",
		"the serverless runners of install alt",
	}
	if !reflect.DeepEqual(imgUsers, wantUsers) {
		t.Errorf("ImageRepoUsers() = %v, want %v", imgUsers, wantUsers)
	}
	secName, found := TokenSecret(svcs, "us-central1", "jobvm")
	if !found || secName != "shared-gh-tok" {
		t.Errorf("TokenSecret(jobvm) = %q, %v", secName, found)
	}
	if name, found := TokenSecret(svcs, "us-central1", "alt"); !found || name != "shared-gh-tok" {
		t.Errorf("TokenSecret(alt) = %q, %v", name, found)
	}
	if _, found := TokenSecret(svcs, "us-central1", "missing"); found {
		t.Error("TokenSecret(missing) found")
	}
	if got := SecretUsers(svcs, "us-central1", "shared-gh-tok", "jobvm"); !reflect.DeepEqual(got, []string{"the controller of install alt"}) {
		t.Errorf("SecretUsers() = %v", got)
	}

	// TokenSecret when controller has no GITHUB_TOKEN or no containers.
	appSvcs := []ProjectService{{Region: "us-central1", Kind: "service", Service: Service{
		Name:   "jobvm-controller",
		Labels: map[string]string{"jobvm": "controller", "jobvm-install": "jobvm"},
	}}}
	if name, found := TokenSecret(appSvcs, "us-central1", "jobvm"); !found || name != "" {
		t.Errorf("TokenSecret(no containers) = %q, %v", name, found)
	}

	// Non-closed region error in ListAllServices, locations error, and installs/installsPre 500 branches.
	f.set("GET", runAPI+"projects/test-proj/locations/europe-west4/jobs", &HTTPError{Code: 500, Msg: "boom"})
	if _, _, err := ListAllServices(ctx, f, "test-proj"); err == nil {
		t.Fatal("ListAllServices 500 succeeded")
	}
	errFake := newFake()
	errFake.set("GET", runLocationsAPI+"projects/test-proj/locations", &HTTPError{Code: 500, Msg: "loc boom"})
	if _, _, err := ListAllServices(ctx, errFake, "test-proj"); err == nil {
		t.Fatal("ListAllServices loc 500 succeeded")
	}

	c500 := &Checker{API: errFake, F: &Facts{Name: "jobvm", Project: "test-proj", Region: "us-central1", Env: map[string]string{}}}
	errFake.set("GET", runAPI+"projects/test-proj/locations/us-central1/services", &HTTPError{Code: 500, Msg: "svc boom"})
	if r := c500.installs(ctx); r.Status != provider.Fail {
		t.Errorf("installs 500 = %+v", r)
	}
	pre := &Preflight{API: errFake, Name: "jobvm", Project: "test-proj", Region: "us-central1", Params: map[string]string{"env": "BAD_ENV"}}
	if r := pre.installsPre(ctx); r.Status != provider.Fail {
		t.Errorf("installsPre bad env = %+v", r)
	}
	pre.Params["env"] = "staging"
	if r := pre.installsPre(ctx); r.Status != provider.Warn {
		t.Errorf("installsPre 500 = %+v", r)
	}
}

func TestDiscoverTFStateCredentialsAndGitLab(t *testing.T) {
	ctx := context.Background()

	// readTFState: lock file, missing state, invalid JSON, and typed/sensitive outputs.
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, ".terraform.tfstate.lock.info"), []byte("{}"), 0o600)
	if _, locked, err := readTFState(filepath.Join(dir, "terraform.tfstate")); err == nil || !locked {
		t.Fatalf("readTFState missing = %v, %v", locked, err)
	}
	_ = os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte("{"), 0o600)
	if _, locked, err := readTFState(filepath.Join(dir, "terraform.tfstate")); err == nil || !locked {
		t.Fatalf("readTFState bad json = %v, %v", locked, err)
	}
	_ = os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte(`{
		"outputs": {
			"url": {"value": "https://ctl.example", "sensitive": false},
			"empty": {"value": null, "sensitive": false},
			"list": {"value": ["a", "b"], "sensitive": false},
			"setup_url": {"value": "secret-link", "sensitive": true}
		}
	}`), 0o600)
	outs, locked, err := readTFState(filepath.Join(dir, "terraform.tfstate"))
	if err != nil || !locked || outs["url"] != "https://ctl.example" || outs["empty"] != "" || outs["list"] != `["a","b"]` {
		t.Fatalf("readTFState() = %#v, %v, %v", outs, locked, err)
	}
	if _, leaked := outs["setup_url"]; leaked {
		t.Fatal("readTFState returned sensitive output")
	}

	// Facts fallbacks when Service is nil.
	fNil := &Facts{Name: "ci", Project: "test-proj", Region: "us-central1", Env: map[string]string{}}
	if fNil.ControllerSA() != "ci-controller@test-proj.iam.gserviceaccount.com" {
		t.Errorf("ControllerSA fallback = %q", fNil.ControllerSA())
	}
	if qs := fNil.Queues(); len(qs) != 1 || qs[0] != "projects/test-proj/locations/us-central1/queues/ci-tasks" {
		t.Errorf("Queues fallback = %v", qs)
	}
	if fNil.ControllerURL() != "" || len(fNil.URLs()) != 0 {
		t.Error("ControllerURL/URLs without Service")
	}
	if _, err := fNil.Credential(ctx, newFake()); err == nil {
		t.Fatal("Credential without Service succeeded")
	}

	// Credential table tests.
	b64 := func(s string) map[string]any {
		return map[string]any{"payload": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte(s))}}
	}
	credCases := []struct {
		name     string
		secrets  map[string]SecretRef
		env      map[string]string
		secResp  any
		wantKind string
		wantErr  bool
	}{
		{
			name:     "github app secret invalid json",
			secrets:  map[string]SecretRef{"JOBVM_GITHUB_APP": {Secret: "app"}},
			secResp:  b64("{"),
			wantKind: "none",
		},
		{
			name:     "github app secret empty",
			secrets:  map[string]SecretRef{"JOBVM_GITHUB_APP": {Secret: "app"}},
			secResp:  b64(""),
			wantKind: "none",
		},
		{
			name:    "github app secret bad base64",
			secrets: map[string]SecretRef{"JOBVM_GITHUB_APP": {Secret: "app"}},
			secResp: map[string]any{"payload": map[string]any{"data": "!!!"}},
			wantErr: true,
		},
		{
			name:     "separate private key secret",
			secrets:  map[string]SecretRef{"GITHUB_APP_PRIVATE_KEY": {Secret: "pk", Version: "1"}},
			env:      map[string]string{"GITHUB_APP_ID": "99"},
			secResp:  b64("pem-placeholder"),
			wantKind: "app",
		},
		{
			name:     "empty token secret",
			secrets:  map[string]SecretRef{"GITHUB_TOKEN": {Secret: "tok"}},
			secResp:  b64("  "),
			wantKind: "none",
		},
		{
			name:     "plain env token",
			env:      map[string]string{"GITHUB_TOKEN": "plain-placeholder"},
			wantKind: "token",
		},
		{
			name:     "no github env",
			wantKind: "none",
		},
	}
	for _, tc := range credCases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFake()
			for _, ref := range tc.secrets {
				v := ref.Version
				if v == "" {
					v = "latest"
				}
				api.set("GET", secretsAPI+"projects/test-proj/secrets/"+ref.Secret+"/versions/"+v+":access", tc.secResp)
			}
			fx := &Facts{Project: "test-proj", Service: &Service{}, Secrets: tc.secrets, Env: tc.env}
			got, err := fx.Credential(ctx, api)
			if tc.wantErr {
				if err == nil {
					t.Fatal("want error")
				}
				return
			}
			if err != nil || got.Kind != tc.wantKind {
				t.Fatalf("Credential() = %+v, %v; want %s", got, err, tc.wantKind)
			}
		})
	}

	// StatusOK bad URL and closed server; GitLab parsing, token, secretHasValue and enqueue.
	if _, _, err := StatusOK(ctx, http.DefaultClient, "://bad"); err == nil {
		t.Fatal("StatusOK bad URL succeeded")
	}
	fxBadGL := &Facts{Env: map[string]string{"JOBVM_GITLAB": "{"}}
	if g := fxBadGL.GitLab(newFake()); g == nil || g.URL != "" {
		t.Fatalf("GitLab bad json = %+v", g)
	}

	glAPI := newFake()
	glAPI.set("GET", secretsAPI+"projects/test-proj/secrets/gl-tok/versions/latest:access", b64("gl-placeholder"))
	glAPI.set("GET", secretsAPI+"projects/test-proj/secrets/has-ver/versions", map[string]any{"versions": []any{map[string]any{"name": "1"}}})
	glAPI.set("GET", secretsAPI+"projects/test-proj/secrets/err-ver/versions", &HTTPError{Code: 500, Msg: "boom"})
	glAPI.set("POST", tasksAPI+"projects/test-proj/locations/us-central1/queues/q0/tasks", map[string]any{"name": "t1"})

	fxGL := &Facts{
		Project: "test-proj",
		Secrets: map[string]SecretRef{"JOBVM_GITLAB_TOKEN": {Secret: "gl-tok"}},
		Env: map[string]string{
			"JOBVM_GITLAB":      `{"url":"https://gitlab.example","projects":["g/p"],"launch":true}`,
			"JOBVM_TASKS_QUEUE": "projects/test-proj/locations/us-central1/queues/q0,projects/test-proj/locations/us-central1/queues/q1",
			"JOBVM_SERVICE_URL": "https://ctl.example",
			"JOBVM_TASKS_SA":    "ctl@test-proj.iam.gserviceaccount.com",
		},
	}
	gl := fxGL.GitLab(glAPI)
	if gl == nil || gl.Token == nil || gl.Setup == nil {
		t.Fatalf("GitLab() = %+v", gl)
	}
	if tok, err := gl.Token(ctx); err != nil || tok != "gl-placeholder" {
		t.Fatalf("gl.Token() = %q, %v", tok, err)
	}
	if ok, err := gl.TokenSecretHasValue(ctx, "has-ver"); err != nil || !ok {
		t.Fatalf("TokenSecretHasValue(has-ver) = %v, %v", ok, err)
	}
	if ok, err := gl.TokenSecretHasValue(ctx, "missing-ver"); err != nil || ok {
		t.Fatalf("TokenSecretHasValue(404) = %v, %v", ok, err)
	}
	if _, err := gl.TokenSecretHasValue(ctx, "err-ver"); err == nil {
		t.Fatal("TokenSecretHasValue(500) succeeded")
	}
	if err := gl.Setup(ctx, []byte(`{"apply":true}`)); err != nil {
		t.Fatalf("gl.Setup() = %v", err)
	}
	delete(fxGL.Env, "JOBVM_SERVICE_URL")
	if err := gl.Setup(ctx, []byte(`{}`)); err == nil {
		t.Fatal("gl.Setup without JOBVM_SERVICE_URL succeeded")
	}
}
