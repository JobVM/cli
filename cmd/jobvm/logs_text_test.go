// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

// jobvm logs takes the address of the job page, shows the reason of a
// refusal, and tells what to do when it finds no line.
func TestLogsForOneJob(t *testing.T) {
	const jobURL = "https://github.com/acme/app/actions/runs/7/job/99?pr=3"
	f := newFakeAPI()
	f.get["https://compute.googleapis.com/compute/v1/projects/test-proj/aggregated/instances"] = map[string]any{"items": map[string]any{}}
	logs := func(arg string) (string, error) {
		var out bytes.Buffer
		err := printLogs(context.Background(), f, common{project: "test-proj", region: "us-central1", name: "jobvm"}, arg, false, time.Hour, &out, time.Now())
		return out.String(), err
	}
	s, err := logs(jobURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"jobvm-99 is gone", "JobVM did not get this job", "--stage github --repo OWNER/REPO", "https://jobvm.dev/docs/troubleshooting"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	f.logs[`jsonPayload.job=99`] = []map[string]any{{"timestamp": "2026-12-05T09:55:00Z", "severity": "WARNING",
		"jsonPayload": map[string]any{"message": "webhook: job refused", "reason": "public repository not allowed"}}}
	s, err = logs(jobURL)
	if err != nil || !strings.Contains(s, "webhook: job refused: public repository not allowed") || strings.Contains(s, "did not get this job") {
		t.Errorf("%v\n%s", err, s)
	}
	if _, err := logs("https://github.com/acme/app/actions/runs/7"); err == nil || !strings.Contains(err.Error(), "want a job URL") {
		t.Errorf("a run URL: %v", err)
	}
}

// jobvm upgrade and jobvm version in a wrong region name the flags.
func TestNoServiceNamesRegion(t *testing.T) {
	f := newFakeAPI()
	c := common{project: "test-proj", region: "europe-west4", name: "jobvm"}
	_, verr := printVersions(context.Background(), f, nil, c, false, io.Discard)
	_, uerr := runUpgrade(context.Background(), f, nil, upgradeOpts{c: c, To: "1.1.0"}, io.Discard)
	for _, err := range []error{verr, uerr} {
		if err == nil || !strings.Contains(err.Error(), "Check --region (now europe-west4) and --name (now jobvm)") {
			t.Errorf("%v", err)
		}
	}
}
