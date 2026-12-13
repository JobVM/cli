// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// denyFake fails the first fails reads of the service list with err.
type denyFake struct {
	*fakeAPI
	fails int
	err   error
	reads int
}

func (f *denyFake) Get(ctx context.Context, url string, out any) error {
	if strings.HasPrefix(url, usageAPI+"projects/p1/services") {
		f.reads++
		if f.reads <= f.fails {
			return f.err
		}
	}
	return f.fakeAPI.Get(ctx, url, out)
}

// newProjectErr is the answer to a call in the first minute of a project.
var newProjectErr = &HTTPError{Code: 403, Reason: "USER_PROJECT_DENIED",
	Msg: "Caller does not have required permission to use project p1. Grant the caller the roles/serviceusage.serviceUsageConsumer role, or a custom role with the serviceusage.services.use permission"}

func newDenyFake(fails int, err error) *denyFake {
	f := &denyFake{fakeAPI: newFake(), fails: fails, err: err}
	f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": []any{
		map[string]any{"config": map[string]any{"name": "serviceusage.googleapis.com"}}}})
	return f
}

// A new project: the list fails 2 times with USER_PROJECT_DENIED, then
// it passes. OffWait waits 2 times and tells each wait.
func TestOffWaitNewProject(t *testing.T) {
	f := newDenyFake(2, newProjectErr)
	var slept, told []time.Duration
	e := &APIEnabler{API: f, Project: "p1", Sleep: func(d time.Duration) { slept = append(slept, d) }}
	off, err := e.OffWait(context.Background(), []string{"serviceusage.googleapis.com", "compute.googleapis.com"},
		func(d time.Duration) { told = append(told, d) })
	if err != nil || !slices.Equal(off, []string{"compute.googleapis.com"}) {
		t.Fatalf("off %v, err %v", off, err)
	}
	if f.reads != 3 || !slices.Equal(slept, NewProjectWaits[:2]) || !slices.Equal(told, slept) {
		t.Errorf("reads %d, slept %v, told %v", f.reads, slept, told)
	}
}

// The error stays: OffWait stops after the last wait (about 3 minutes in
// total) with the last error.
func TestOffWaitLimit(t *testing.T) {
	f := newDenyFake(1000, newProjectErr)
	var total time.Duration
	e := &APIEnabler{API: f, Project: "p1", Sleep: func(d time.Duration) { total += d }}
	_, err := e.OffWait(context.Background(), InitAPIs, nil)
	if !IsProjectNotReady(err) {
		t.Fatalf("err %v", err)
	}
	if f.reads != len(NewProjectWaits)+1 {
		t.Errorf("reads %d, want %d", f.reads, len(NewProjectWaits)+1)
	}
	if total < 150*time.Second || total > 210*time.Second {
		t.Errorf("waited %s, want about 3 minutes", total)
	}
}

// Another 403 (for example a missing role) and other errors stop at once.
func TestOffWaitOtherError(t *testing.T) {
	for _, want := range []error{
		&HTTPError{Code: 403, Msg: "Permission denied to list services for consumer container [projects/1]"},
		&HTTPError{Code: 500, Msg: "backend error"},
	} {
		f := newDenyFake(1000, want)
		waits := 0
		e := &APIEnabler{API: f, Project: "p1", Sleep: func(time.Duration) { waits++ }}
		if _, err := e.OffWait(context.Background(), InitAPIs, nil); err != want {
			t.Errorf("err %v, want %v", err, want)
		}
		if f.reads != 1 || waits != 0 {
			t.Errorf("%v: reads %d, waits %d", want, f.reads, waits)
		}
	}
}

func TestIsProjectNotReady(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{newProjectErr, true},
		{&HTTPError{Code: 403, Reason: "USER_PROJECT_DENIED", Msg: "x"}, true},
		{&HTTPError{Code: 403, Msg: "Caller does not have required permission to use project p1."}, true},
		{&HTTPError{Code: 403, Msg: "Permission denied to list services"}, false},
		{&HTTPError{Code: 404, Reason: "USER_PROJECT_DENIED"}, false},
		{errors.New("required permission to use project"), false},
		{nil, false},
	} {
		if got := IsProjectNotReady(c.err); got != c.want {
			t.Errorf("%v: %v, want %v", c.err, got, c.want)
		}
	}
}

// HTTPAPI reads the reason of the ErrorInfo detail.
func TestHTTPErrorReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":{"code":403,"message":"Caller does not have required permission to use project p1.","status":"PERMISSION_DENIED",
"details":[{"@type":"type.googleapis.com/google.rpc.Help"},{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"USER_PROJECT_DENIED"}]}}`)
	}))
	defer srv.Close()
	a := &HTTPAPI{Client: srv.Client()}
	err := a.Get(context.Background(), srv.URL, &map[string]any{})
	var he *HTTPError
	if !errors.As(err, &he) || he.Reason != "USER_PROJECT_DENIED" || !IsProjectNotReady(err) {
		t.Errorf("err %#v", err)
	}
}

// The preflight list of the APIs in a new project: SKIP with the hint.
func TestPreflightAPIsNewProject(t *testing.T) {
	f := preflightFake()
	f.set("GET", usageAPI+"projects/p1/services", newProjectErr)
	r := preflightRun(t, f, nil, "pre.gcp.apis")
	want(t, r, provider.Skip, "cannot use project p1 yet")
	if !strings.Contains(r.Fix, "wait some minutes") || !strings.Contains(r.Fix, "serviceUsageConsumer") {
		t.Errorf("fix %q", r.Fix)
	}
}
