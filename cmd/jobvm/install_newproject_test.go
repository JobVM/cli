// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// newProjectErr is the answer to a call in the first minute after
// "gcloud projects create" (fault 1 of the M1 record, 2026-12-12).
func newProjectErr() error {
	return &gcpdoctor.HTTPError{Code: 403, Reason: "USER_PROJECT_DENIED",
		Msg: "Caller does not have required permission to use project acme-ci-123. Grant the caller the roles/serviceusage.serviceUsageConsumer role, or a custom role with the serviceusage.services.use permission"}
}

// recordSleep replaces initSleep and records the waits.
func recordSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var waits []time.Duration
	old := initSleep
	t.Cleanup(func() { initSleep = old })
	initSleep = func(d time.Duration) { waits = append(waits, d) }
	return &waits
}

// Step 1 in a new project: the service list gives the 403 2 times, then
// it passes. jobvm install waits, prints one line for each wait and goes on.
func TestInstallNewProjectRetry(t *testing.T) {
	setVersion(t, "0.2.0")
	f, _, _ := installFakes(t, "")
	waits := recordSleep(t)
	f.listErrs = []error{newProjectErr(), newProjectErr()}
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(shownPlan(t, t.TempDir()), "--yes", "--approve-apply"), &out)
	s := out.String()
	if code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, s)
	}
	if n := strings.Count(s, "Google Cloud can need some minutes before it accepts calls; trying again in"); n != 2 {
		t.Errorf("%d wait lines, want 2:\n%s", n, s)
	}
	for _, w := range []string{"trying again in 10s", "trying again in 20s"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	if len(*waits) < 2 || (*waits)[0] != gcpdoctor.NewProjectWaits[0] || (*waits)[1] != gcpdoctor.NewProjectWaits[1] {
		t.Errorf("waits %v", *waits)
	}
	if len(f.enabled) == 0 {
		t.Error("no API turned on")
	}
}

// The 403 stays for all tries: jobvm install stops at step 1 (exit 1)
// and tells the user to wait and run it again, and to check the roles.
func TestInstallNewProjectLimit(t *testing.T) {
	setVersion(t, "0.2.0")
	f, r, _ := installFakes(t, "")
	waits := recordSleep(t)
	for range len(gcpdoctor.NewProjectWaits) + 1 {
		f.listErrs = append(f.listErrs, newProjectErr())
	}
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(t.TempDir(), "--yes"), &out)
	s := out.String()
	if code != 1 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, s)
	}
	if len(*waits) != len(gcpdoctor.NewProjectWaits) {
		t.Errorf("%d waits, want %d", len(*waits), len(gcpdoctor.NewProjectWaits))
	}
	for _, w := range []string{
		"Stopped at step 1/8",
		"cannot use project acme-ci-123 yet",
		"The project can be new: wait some minutes, then run jobvm install again",
		"If the error stays, check the roles: ask for roles/serviceusage.serviceUsageConsumer on acme-ci-123",
		"gcloud services enable",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	if len(f.enabled) != 0 || len(r.calls) != 0 {
		t.Errorf("enabled %v, calls %v", f.enabled, r.calls)
	}
}

// Another 403 (a missing role) fails at once with the current message.
func TestInstallOther403NoRetry(t *testing.T) {
	setVersion(t, "0.2.0")
	f, _, _ := installFakes(t, "")
	waits := recordSleep(t)
	f.listErrs = []error{&gcpdoctor.HTTPError{Code: 403, Msg: "Permission denied to list services for consumer container [projects/1]"}}
	var out bytes.Buffer
	code, _ := run(context.Background(), installArgs(t.TempDir(), "--yes"), &out)
	s := out.String()
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, s)
	}
	if len(*waits) != 0 || strings.Contains(s, "trying again") || strings.Contains(s, "can be new") {
		t.Errorf("waits %v:\n%s", *waits, s)
	}
	if !strings.Contains(s, "cannot list the APIs of acme-ci-123 (HTTP 403: Permission denied") {
		t.Errorf("no current message in:\n%s", s)
	}
}
