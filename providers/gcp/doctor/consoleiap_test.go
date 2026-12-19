// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jobvm/cli/provider"
)

const (
	consoleIAPURL = "https://jobvm-console-1.us-central1.run.app"
	iapAgent      = "serviceAccount:service-1@gcp-sa-iap.iam.gserviceaccount.com"
)

// consoleIAPFake is a healthy install with the IAP console service. mod
// changes the console service before the fake stores it.
func consoleIAPFake(t *testing.T, mod func(svc map[string]any)) (*fakeAPI, *Checker) {
	t.Helper()
	srv := statusServer(t, 200)
	f := healthy(srv.URL,
		map[string]any{"name": "JOBVM_CONSOLE", "value": "true"},
		map[string]any{"name": "JOBVM_CONSOLE_IAP_URL", "value": consoleIAPURL},
	)
	var svcs []any
	for _, a := range append(slices.Clone(RequiredAPIs), "iap.googleapis.com") {
		svcs = append(svcs, map[string]any{"config": map[string]any{"name": a}})
	}
	f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": svcs})
	svc := map[string]any{
		"name": "jobvm-console", "uri": consoleIAPURL, "urls": []string{consoleIAPURL},
		"latestReadyRevision": "projects/p1/locations/us-central1/services/jobvm-console/revisions/c1",
		"terminalCondition":   map[string]any{"state": "CONDITION_SUCCEEDED"},
		"ingress":             "INGRESS_TRAFFIC_ALL",
		"invokerIamDisabled":  false,
		"iapEnabled":          true,
		"template": map[string]any{"serviceAccount": ctlSA,
			"containers": []any{map[string]any{"image": "reg/controller:dev", "env": []any{
				map[string]any{"name": "JOBVM_ROLE", "value": "console"},
				map[string]any{"name": "JOBVM_CONSOLE", "value": "true"},
				map[string]any{"name": "JOBVM_CONSOLE_IAP_URL", "value": consoleIAPURL},
				map[string]any{"name": "JOBVM_SERVICE_URL", "value": srv.URL}}}}},
	}
	if mod != nil {
		mod(svc)
	}
	f.set("GET", runAPI+"projects/p1/locations/us-central1/services/jobvm-console", svc)
	f.set("POST", runAPI+"projects/p1/locations/us-central1/services/jobvm-console:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/run.invoker", "members": []string{iapAgent}}}})
	f.set("POST", iapAPI+"projects/p1/iap_web/cloud_run-us-central1/services/jobvm-console:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/iap.httpsResourceAccessor", "members": []string{"user:alice@example.com"}}}})
	return f, checker(t, f, srv, nil)
}

func TestConsoleIAPHealthy(t *testing.T) {
	_, c := consoleIAPFake(t, nil)
	want(t, runCheck(t, c, "gcp.console-iap"), provider.Pass, "IAP on")
	want(t, runCheck(t, c, "gcp.apis"), provider.Pass, "")
}

func TestConsoleIAPOnlyWithURL(t *testing.T) {
	srv := statusServer(t, 200)
	c := checker(t, healthy(srv.URL), srv, nil)
	for _, ch := range c.Checks() {
		if ch.ID == "gcp.console-iap" {
			t.Fatal("an install without JOBVM_CONSOLE_IAP_URL has no gcp.console-iap check")
		}
	}
}

func TestConsoleIAPProblems(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mod       func(svc map[string]any)
		invokers  []string
		accessors []string
		st        provider.Status
		sub       string
	}{
		{"other image", func(s map[string]any) {
			s["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "reg/controller:old"
		}, nil, nil, provider.Fail, "image controller:old"},
		{"no role", func(s map[string]any) {
			s["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)["env"] = []any{}
		}, nil, nil, provider.Fail, "JOBVM_ROLE"},
		{"wrong URL", func(s map[string]any) { s["uri"], s["urls"] = "https://other", []string{"https://other"} }, nil, nil, provider.Fail, "not a URL of jobvm-console"},
		{"IAP off", func(s map[string]any) { s["iapEnabled"] = false }, nil, nil, provider.Fail, "iapEnabled is false"},
		{"IAM check off", func(s map[string]any) { s["invokerIamDisabled"] = true }, nil, nil, provider.Fail, "invoker IAM check is off"},
		{"no IAP agent invoker", nil, []string{"serviceAccount:" + ctlSA}, nil, provider.Fail, "IAP service agent has no roles/run.invoker"},
		{"extra invoker", nil, []string{iapAgent, "user:bob@example.com"}, nil, provider.Warn, "other members can call jobvm-console without IAP"},
		{"public invoker", nil, []string{iapAgent, "allUsers"}, nil, provider.Fail, "allUsers"},
		{"no IAP accessor", nil, nil, []string{}, provider.Warn, "no roles/iap.httpsResourceAccessor"},
		{"public IAP accessor", nil, nil, []string{"allAuthenticatedUsers"}, provider.Fail, "allAuthenticatedUsers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := consoleIAPFake(t, tc.mod)
			if tc.invokers != nil {
				f.set("POST", runAPI+"projects/p1/locations/us-central1/services/jobvm-console:getIamPolicy", map[string]any{"bindings": []any{
					map[string]any{"role": "roles/run.invoker", "members": tc.invokers}}})
			}
			if tc.accessors != nil {
				f.set("POST", iapAPI+"projects/p1/iap_web/cloud_run-us-central1/services/jobvm-console:getIamPolicy", map[string]any{"bindings": []any{
					map[string]any{"role": "roles/iap.httpsResourceAccessor", "members": tc.accessors}}})
			}
			want(t, runCheck(t, c, "gcp.console-iap"), tc.st, tc.sub)
		})
	}
}

func TestConsoleIAPMissingAndDenied(t *testing.T) {
	f, c := consoleIAPFake(t, nil)
	// Inside the console service, the controller identity cannot read the
	// IAP policy (403): the check still passes with a note.
	f.set("POST", iapAPI+"projects/p1/iap_web/cloud_run-us-central1/services/jobvm-console:getIamPolicy", &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, c, "gcp.console-iap"), provider.Pass, "no permission to read")

	delete(f.resp, "GET "+runAPI+"projects/p1/locations/us-central1/services/jobvm-console")
	want(t, runCheck(t, c, "gcp.console-iap"), provider.Fail, "not found")
}

func TestControllerRefusesConsoleRole(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_ROLE", "value": "console"})
	c := checker(t, f, srv, nil)
	want(t, runCheck(t, c, "gcp.run"), provider.Fail, "JOBVM_ROLE is \"console\" on the controller service")
}

func TestInsideFactsConsoleService(t *testing.T) {
	f := InsideFacts([]string{"K_SERVICE=acme-console", "JOBVM_PROJECT=p1", "JOBVM_REGION=us-central1"}, nil)
	if f.Name != "acme" {
		t.Errorf("K_SERVICE=acme-console: Name %q, want acme", f.Name)
	}
	f = InsideFacts([]string{"K_SERVICE=acme-console", "JOBVM_INSTALL=custom", "JOBVM_PROJECT=p1"}, nil)
	if f.Name != "custom" {
		t.Errorf("JOBVM_INSTALL=custom: Name %q, want custom", f.Name)
	}
}

func TestConsoleIAPInsideConsoleService(t *testing.T) {
	fa, _ := consoleIAPFake(t, nil)
	facts := InsideFacts([]string{
		"K_SERVICE=jobvm-console",
		"JOBVM_ROLE=console",
		"JOBVM_PROJECT=p1",
		"JOBVM_REGION=us-central1",
		"JOBVM_CONSOLE=true",
		"JOBVM_CONSOLE_IAP_URL=" + consoleIAPURL,
	}, nil)
	var found bool
	for _, ch := range InsideChecks(fa, facts) {
		if ch.ID == "gcp.console-iap" {
			found = true
			want(t, ch.Run(context.Background()), provider.Pass, "IAP on")
		}
	}
	if !found {
		t.Fatal("InsideChecks missing gcp.console-iap")
	}

	// On CLI discovery, JOBVM_ROLE=console on NAME-controller fails gcp.console-iap too.
	_, c := consoleIAPFake(t, nil)
	if err := json.Unmarshal([]byte(`{"template":{"containers":[{"image":"reg/controller:dev","env":[{"name":"JOBVM_ROLE","value":"console"}]}]}}`), c.F.Service); err != nil {
		t.Fatal(err)
	}
	want(t, runCheck(t, c, "gcp.console-iap"), provider.Fail, "jobvm-controller has JOBVM_ROLE=console")
}

func TestConsoleServiceUninstallUsers(t *testing.T) {
	img := "us-central1-docker.pkg.dev/p1/jobvm/controller:v1"
	mk := func(region, name, kind, install string) ProjectService {
		ps := ProjectService{Region: region, Kind: "service"}
		raw, _ := json.Marshal(map[string]any{
			"name":   name,
			"labels": map[string]string{"jobvm": kind, provider.LabelInstall: install},
			"template": map[string]any{"containers": []any{map[string]any{
				"image": img,
				"env":   []any{map[string]any{"name": "GITHUB_TOKEN", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "tok"}}}},
			}}},
		})
		if err := json.Unmarshal(raw, &ps.Service); err != nil {
			t.Fatal(err)
		}
		return ps
	}
	svcs := []ProjectService{
		mk("us-central1", "jobvm-controller", "controller", "jobvm"),
		mk("us-central1", "jobvm-console", "console", "jobvm"),
		mk("us-central1", "jobvm-tasks", "tasks", "jobvm"),
		mk("us-central1", "byo-console", "console", "byo"),
	}
	if got := ImageRepoUsers(svcs, "p1", "us-central1", "jobvm", "jobvm"); !slices.Equal(got, []string{"the console service of install byo"}) {
		t.Errorf("ImageRepoUsers: %v", got)
	}
	if got := SecretUsers(svcs, "us-central1", "tok", "jobvm"); !slices.Equal(got, []string{"the console service of install byo"}) {
		t.Errorf("SecretUsers: %v", got)
	}
}
