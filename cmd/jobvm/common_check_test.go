// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestCommonCheckFormat: the read commands check the format of --project
// and --region, as jobvm init does (audit finding A-11). The values go
// into Google API paths and into next-step text.
func TestCommonCheckFormat(t *testing.T) {
	for _, tc := range []struct {
		project, region, want string
	}{
		{"acme-ci-123", "europe-west4", ""},
		{"acme-ci-123", "", ""}, // the default region
		{"example.com:acme-ci", "us-central1", ""},
		{"acme-ci/../x", "us-central1", "--project"},
		{"acme-ci?alt=1", "us-central1", "--project"},
		{"Acme_CI", "us-central1", "--project"},
		{"acme ci", "us-central1", "--project"},
		{"acme-ci-123", "us-central1/x", "--region"},
		{"acme-ci-123", "US-CENTRAL1", "--region"},
		{"acme-ci-123", "us-central1\n", "--region"},
	} {
		c := common{project: tc.project, region: tc.region}
		err := c.check()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%q %q: %v", tc.project, tc.region, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%q %q: err %v, want an error about %s", tc.project, tc.region, err, tc.want)
		}
	}
	if c := (common{project: "acme-ci-123"}); c.check() != nil || c.region != "us-central1" {
		t.Errorf("default region: %q", c.region)
	}
}

// TestReadCommandsRefuseBadProject: a command stops with an error and
// sends no API call when --project is not a project ID.
func TestReadCommandsRefuseBadProject(t *testing.T) {
	for _, cmd := range []string{"doctor", "status", "cost", "events", "version"} {
		var out bytes.Buffer
		_, err := run(context.Background(), []string{cmd, "--project", "acme/../x"}, &out)
		if err == nil || !strings.Contains(err.Error(), "want a Google Cloud project ID") {
			t.Errorf("%s: err %v", cmd, err)
		}
	}
}

// TestPricesRefusesBadProject: "jobvm prices" checks --project when it is
// set. The value goes into the path of the BigQuery query job.
func TestPricesRefusesBadProject(t *testing.T) {
	withFakePrices(t)
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"prices", "--project", "acme/../x", "--pricing-table", "p.d.t"}, &out)
	if code != 2 || err == nil || !strings.Contains(err.Error(), "want a Google Cloud project ID") {
		t.Errorf("code %d, err %v", code, err)
	}
}
