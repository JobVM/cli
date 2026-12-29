// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

const servicesURL = runAPI + "projects/p1/locations/us-central1/services"

// svc is a Cloud Run service of another install. env "" means no JOBVM_ENV.
func svc(name string, labels map[string]any, env string) map[string]any {
	e := []any{
		map[string]any{"name": "JOBVM_PROJECT", "value": proj},
		map[string]any{"name": "JOBVM_WEBHOOK_SECRET", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": name + "-webhook-secret", "version": "latest"}}},
		map[string]any{"name": "GITHUB_TOKEN", "value": "ghp_PLAINTOKENVALUE"},
	}
	if env != "" {
		e = append(e, map[string]any{"name": "JOBVM_ENV", "value": env})
	}
	s := map[string]any{"name": "projects/p1/locations/us-central1/services/" + name,
		"template": map[string]any{"containers": []any{map[string]any{"image": "img", "env": e}}}}
	if labels != nil {
		s["labels"] = labels
	}
	return s
}

func ownSvc() map[string]any {
	return svc("jobvm-controller", map[string]any{"jobvm": "controller", "jobvm-install": "jobvm"}, "")
}

// noSecret fails when a result shows a secret value or a secret name.
func noSecret(t *testing.T, r provider.Result) {
	t.Helper()
	all := r.Reason + r.Fix + strings.Join(r.Details, "\n")
	for _, s := range []string{"ghp_PLAINTOKENVALUE", "webhook-secret"} {
		if strings.Contains(all, s) {
			t.Errorf("result shows %q: %s", s, all)
		}
	}
}

func TestInstallsNone(t *testing.T) {
	srv := statusServer(t, 200)
	r := runCheck(t, checker(t, healthy(srv.URL), srv, nil), "gcp.installs")
	want(t, r, provider.Pass, "no other JobVM install")
}

// A zone that does not answer can have the VMs of another install: no PASS.
func TestInstallsSilentZone(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"unreachables": []any{"zones/us-central1-b"}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.installs")
	want(t, r, provider.Warn, "no other JobVM install found in project p1, but the list of the VMs is not complete: no answer from us-central1-b")
	p := &Preflight{Name: "jobvm", Project: "p1", Region: "us-central1", API: f, Params: map[string]string{}}
	want(t, p.installsPre(context.Background()), provider.Warn, "no answer from us-central1-b")

	// A FAIL keeps its reason, and the text output shows the zone.
	f.set("GET", servicesURL, map[string]any{"services": []any{ownSvc(), svc("team-controller", nil, "")}})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.installs")
	want(t, r, provider.Fail, "install team has the same env")
	if len(r.ReadErrors) != 1 || !slices.Contains(r.Details, r.ReadErrors[0]) {
		t.Errorf("read errors %q, details %q", r.ReadErrors, r.Details)
	}
}

// Two installs with the same (default) env take the same jobs: FAIL.
func TestInstallsSameEnvFails(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", servicesURL, map[string]any{"services": []any{ownSvc(),
		// An older install without labels on the service.
		svc("team-controller", nil, ""),
		// Not a JobVM controller.
		svc("web", nil, ""),
	}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.installs")
	want(t, r, provider.Fail, "install team has the same env \"production\"")
	noSecret(t, r)
}

// Another install with another env shares only the quota: WARN.
func TestInstallsOtherEnvWarns(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", servicesURL, map[string]any{"services": []any{ownSvc(),
		svc("jobvm-byo-controller", map[string]any{"jobvm": "controller", "jobvm-install": "jobvm-byo"}, "byo"),
		svc("jobvm-byo-listener", map[string]any{"jobvm": "listener", "jobvm-install": "jobvm-byo"}, "byo"),
	}})
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{
			map[string]any{"name": "jobvm-byo-1", "zone": "us-central1-a", "labels": map[string]any{"jobvm": "runner", "jobvm-install": "jobvm-byo", "jobvm-env": "byo"}},
			// Own VMs: one with the label, one older VM without it (the upgrade rule).
			map[string]any{"name": "jobvm-2", "zone": "us-central1-a", "labels": map[string]any{"jobvm": "runner", "jobvm-install": "jobvm"}},
			map[string]any{"name": "jobvm-3", "zone": "us-central1-a", "labels": map[string]any{"jobvm": "runner"}},
		}}}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.installs")
	want(t, r, provider.Warn, "share the quotas")
	if len(r.Details) != 1 || !strings.Contains(r.Details[0], "install jobvm-byo: Cloud Run service jobvm-byo-controller") ||
		!strings.Contains(r.Details[0], "1 VMs") || !strings.Contains(r.Details[0], "env: byo") {
		t.Errorf("details %v", r.Details)
	}
	noSecret(t, r)
}

// The doctor of the non-default install sees the default install. Its
// unlabeled VMs count for the default install.
func TestInstallsFromOtherSide(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_ENV", "value": "byo"})
	f.set("GET", runAPI+"projects/p1/locations/us-central1/services/jobvm-byo-controller",
		f.resp["GET "+runAPI+"projects/p1/locations/us-central1/services/jobvm-controller"])
	f.set("GET", servicesURL, map[string]any{"services": []any{ownSvc(),
		svc("jobvm-byo-controller", map[string]any{"jobvm": "controller", "jobvm-install": "jobvm-byo"}, "byo")}})
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{
			map[string]any{"name": "jobvm-3", "zone": "us-central1-a", "labels": map[string]any{"jobvm": "runner", "jobvm-env": "byo"}},
		}}}})
	fx := Discover(t.Context(), f, provider.DoctorOptions{Name: "jobvm-byo", Project: proj, Region: reg})
	c := &Checker{API: f, F: fx, HTTP: srv.Client(), Now: func() time.Time { return now }}
	r := runCheck(t, c, "gcp.installs")
	// The default install has env production; the old VM env is no evidence.
	want(t, r, provider.Warn, "share the quotas")
	if len(r.Details) != 1 || !strings.Contains(r.Details[0], "install jobvm:") || !strings.Contains(r.Details[0], "1 VMs") {
		t.Errorf("details %v", r.Details)
	}
}

// Only VMs of another install with the same env: WARN (the controller
// can be in another region).
func TestInstallsVMsOnlySameEnv(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{
		"zones/europe-west4-a": map[string]any{"instances": []any{
			map[string]any{"name": "eu-1", "zone": "europe-west4-a", "labels": map[string]any{"jobvm": "runner", "jobvm-install": "eu", "jobvm-env": "production"}},
		}}}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.installs")
	want(t, r, provider.Warn, "VMs of install eu have the env \"production\"")
}

func TestInstallsDenied(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", servicesURL, &HTTPError{Code: 403, Msg: "denied"})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.installs")
	want(t, r, provider.Pass, "no other JobVM install")
	if len(r.Details) != 1 || !strings.Contains(r.Details[0], "no permission") {
		t.Errorf("details %v", r.Details)
	}
}

// preflightInstalls runs pre.gcp.installs for a planned install.
func preflightInstalls(t *testing.T, name, env string, services ...any) provider.Result {
	t.Helper()
	f := preflightFake()
	f.set("GET", servicesURL, map[string]any{"services": services})
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{}})
	r := preflightCheck(t, f, name, env, "pre.gcp.installs")
	noSecret(t, r)
	return r
}

func preflightCheck(t *testing.T, f *fakeAPI, name, env, id string) provider.Result {
	t.Helper()
	d := &Doctor{API: f, Account: func(context.Context) string { return "me@example.com" }}
	cs, err := d.Preflight(t.Context(), provider.DoctorOptions{Project: "p1", Name: name, Params: map[string]string{"env": env}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.ID == id {
			return c.Run(t.Context())
		}
	}
	t.Fatalf("no check %s", id)
	return provider.Result{}
}

func TestPreflightInstallsNone(t *testing.T) {
	want(t, preflightInstalls(t, "jobvm", ""), provider.Pass, "no other JobVM install")
}

// A second install with the default env in a project with the default
// install: FAIL before terraform apply, and the fix names --env.
func TestPreflightInstallsSameEnvFails(t *testing.T) {
	r := preflightInstalls(t, "ci", "", ownSvc())
	want(t, r, provider.Fail, "install jobvm has the same env \"production\"")
	if !strings.Contains(r.Fix, "--env") {
		t.Errorf("fix %q does not name --env", r.Fix)
	}
	// The explicit default env is the same env.
	want(t, preflightInstalls(t, "ci", "production", ownSvc()), provider.Fail, "same env")
	// The env of the other install comes from its JOBVM_ENV.
	byo := svc("byo-controller", map[string]any{"jobvm": "controller", "jobvm-install": "byo"}, "staging")
	want(t, preflightInstalls(t, "ci", "staging", byo), provider.Fail, "install byo has the same env \"staging\"")
}

func TestPreflightInstallsOtherEnvWarns(t *testing.T) {
	want(t, preflightInstalls(t, "ci", "staging", ownSvc()), provider.Warn, "1 other JobVM install in project p1; it has its own env")
}

// A name that starts with the name of another install and "-": the IAM
// name rule of the shorter name matches the VMs of both.
func TestPreflightInstallsCommonStart(t *testing.T) {
	r := preflightInstalls(t, "jobvm-test", "test", ownSvc())
	want(t, r, provider.Warn, "the names jobvm and jobvm-test have a common start")
	if !strings.Contains(r.Fix, "--name") || !strings.Contains(strings.Join(r.Details, " "), "share the quotas") {
		t.Errorf("%+v", r)
	}
	byo := svc("ci-byo-controller", map[string]any{"jobvm": "controller", "jobvm-install": "ci-byo"}, "byo")
	want(t, preflightInstalls(t, "ci", "test", byo), provider.Warn, "the names ci-byo and ci have")
	want(t, preflightInstalls(t, "jobvmtest", "test", ownSvc()), provider.Warn, "share the quotas")
	// The name exists: too late to change it.
	self := svc("ci-controller", map[string]any{"jobvm": "controller", "jobvm-install": "ci"}, "test")
	want(t, preflightInstalls(t, "ci", "test", byo, self), provider.Warn, "share the quotas")
}

// The install itself (a second preflight run after the apply) is not
// another install.
func TestPreflightInstallsSelf(t *testing.T) {
	want(t, preflightInstalls(t, "jobvm", "", ownSvc()), provider.Pass, "no other JobVM install")
	// The same name with another env: the plan changes the env of the
	// install, or it is a second install with the same name.
	r := preflightInstalls(t, "jobvm", "staging", ownSvc())
	want(t, r, provider.Warn, "install jobvm exists with env \"production\"")
	if !strings.Contains(r.Fix, "--name") {
		t.Errorf("fix %q does not name --name", r.Fix)
	}
}

// No permission to list: SKIP, not PASS (the check proves nothing).
func TestPreflightInstallsDenied(t *testing.T) {
	f := preflightFake()
	f.set("GET", servicesURL, &HTTPError{Code: 403, Msg: "denied"})
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", &HTTPError{Code: 403, Msg: "denied"})
	want(t, preflightCheck(t, f, "jobvm", "", "pre.gcp.installs"), provider.Skip, "could not list")
}

// A new project: the Cloud Run and Compute Engine APIs are off, so no
// install can exist. PASS with that reason (fresh-install finding 11).
// The answers are the 403 texts of a new project (2026-11-26).
func TestPreflightInstallsAPIsOff(t *testing.T) {
	runOff := &HTTPError{Code: 403, Msg: "Cloud Run Admin API has not been used in project 1234 before or it is disabled. reason: SERVICE_DISABLED"}
	computeOff := &HTTPError{Code: 403, Msg: "Compute Engine API has not been used in project 1234 before or it is disabled."}
	f := preflightFake()
	f.set("GET", servicesURL, runOff)
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", computeOff)
	r := preflightCheck(t, f, "jobvm", "", "pre.gcp.installs")
	want(t, r, provider.Pass, "the Cloud Run and Compute Engine APIs are off")
	noSecret(t, r)

	// One API off and one list denied: the check proves nothing.
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", &HTTPError{Code: 403, Msg: "denied"})
	want(t, preflightCheck(t, f, "jobvm", "", "pre.gcp.installs"), provider.Skip, "could not list")

	// Cloud Run off, no VM: no other install.
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{}})
	want(t, preflightCheck(t, f, "jobvm", "", "pre.gcp.installs"), provider.Pass, "no other JobVM install")
}

func TestCheckEnvName(t *testing.T) {
	for _, ok := range []string{"", "production", "staging", "ci-2"} {
		if err := CheckEnvName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"Bad_Env", "-x", "x-", "a b", strings.Repeat("a", 33)} {
		if err := CheckEnvName(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A region that the project cannot use has no service; other denied
// reads keep failing.
func TestRegionClosed(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&HTTPError{Code: 403, Msg: "Permission denied on 'locations/me-central2' (or it may not exist)."}, true},
		{&HTTPError{Code: 404, Msg: "Permission denied on 'locations/me-central2' (or it may not exist)."}, true},
		{&HTTPError{Code: 403, Msg: "Location 'me-central2' violates constraint 'constraints/gcp.resourceLocations'"}, true},
		{&HTTPError{Code: 403, Msg: "Permission denied on 'locations/us-east1' (or it may not exist)."}, false},
		{&HTTPError{Code: 403, Msg: "Permission 'run.services.list' denied on resource"}, false},
		{&HTTPError{Code: 500, Msg: "Permission denied on 'locations/me-central2'"}, false},
		{fmt.Errorf("timeout"), false},
	}
	for _, c := range cases {
		if got := RegionClosed(c.err, "me-central2"); got != c.want {
			t.Errorf("%v: %v, want %v", c.err, got, c.want)
		}
	}
}

// otherRegion is a preflight with the install eu in europe-west4: the
// project has its service account, and the planned region has no service.
func otherRegion(services any) *fakeAPI {
	f := preflightFake()
	f.set("GET", servicesURL, map[string]any{"services": []any{}})
	f.set("GET", computeAPI+"projects/p1/aggregated/instances", map[string]any{"items": map[string]any{}})
	f.set("GET", iamAPI+"projects/p1/serviceAccounts?pageSize=100", map[string]any{"accounts": []any{
		map[string]any{"email": "eu-controller@p1.iam.gserviceaccount.com", "displayName": "JobVM controller"},
		map[string]any{"email": "web-controller@p1.iam.gserviceaccount.com", "displayName": "web"},
	}})
	f.set("GET", runLocationsAPI+"projects/p1/locations", map[string]any{"locations": []any{
		map[string]any{"locationId": "us-central1"}, map[string]any{"locationId": "europe-west4"}}})
	f.set("GET", runAPI+"projects/p1/locations/europe-west4/services", services)
	for _, r := range []string{"us-central1", "europe-west4"} {
		f.set("GET", runAPI+"projects/p1/locations/"+r+"/jobs", map[string]any{})
	}
	return f
}

// An install in another region with the same env takes the same jobs, so
// the env of each region counts.
func TestPreflightInstallsOtherRegion(t *testing.T) {
	eu := map[string]any{"services": []any{svc("eu-controller", map[string]any{"jobvm": "controller", "jobvm-install": "eu"}, "")}}
	r := preflightCheck(t, otherRegion(eu), "ci", "", "pre.gcp.installs")
	want(t, r, provider.Fail, "install eu has the same env \"production\"")
	if !strings.Contains(strings.Join(r.Details, " "), "eu-controller in europe-west4") {
		t.Errorf("details %v", r.Details)
	}
	noSecret(t, r)
	want(t, preflightCheck(t, otherRegion(eu), "ci", "test", "pre.gcp.installs"), provider.Warn, "share the quotas")
	want(t, preflightCheck(t, otherRegion(eu), "eu-2", "test", "pre.gcp.installs"), provider.Warn, "common start")
	// The install itself is not another install.
	want(t, preflightCheck(t, otherRegion(eu), "eu", "", "pre.gcp.installs"), provider.Pass, "no other JobVM install")

	// The controller is not readable: the env is not known.
	for _, services := range []any{map[string]any{"services": []any{}}, &HTTPError{Code: 403, Msg: "denied"}} {
		r = preflightCheck(t, otherRegion(services), "ci", "test", "pre.gcp.installs")
		want(t, r, provider.Warn, "the env of install eu is not known")
	}
}

// The service accounts come in pages: an install on page 2 counts.
func TestPreflightInstallsAccountPages(t *testing.T) {
	eu := map[string]any{"services": []any{svc("eu-controller", map[string]any{"jobvm": "controller", "jobvm-install": "eu"}, "")}}
	f := otherRegion(eu)
	list := iamAPI + "projects/p1/serviceAccounts?pageSize=100"
	page2 := f.resp["GET "+list]
	f.set("GET", list, map[string]any{"accounts": []any{}, "nextPageToken": "a+b"})
	f.set("GET", list+"&pageToken=a%2Bb", page2)
	want(t, preflightCheck(t, f, "ci", "", "pre.gcp.installs"), provider.Fail, "install eu has the same env")
}
