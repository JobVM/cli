// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorOnlyWhitespaceMatchesNothing(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "jobvm.env")
	if err := os.WriteFile(envFile, []byte("JOBVM_PROVIDER=homelab\nJOBVM_ALLOWED_OWNERS=acme\nGITHUB_TOKEN=stub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code, err := doctor(context.Background(), []string{"--provider", "homelab", "--env-file", envFile, "--stage", "preflight", "--only", " , "}, &out)
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if code != 0 {
		t.Fatalf("code = %d, want 0 (output: %s)", code, out.String())
	}
	if strings.Contains(out.String(), "pre.hl.") {
		t.Fatalf("whitespace --only matched check: %s", out.String())
	}
}

func TestPlanDocSummaryNeverNil(t *testing.T) {
	i := &installer{o: &initOpts{Dir: t.TempDir()}}
	p := i.planDoc()
	if p.Summary == nil {
		t.Fatal("planDoc().Summary = nil, want non-nil map")
	}
	if p.Cautions == nil {
		t.Fatal("planDoc().Cautions = nil, want non-nil slice")
	}
}

func TestToolFailedScrubsTextMode(t *testing.T) {
	var out bytes.Buffer
	i := &installer{out: &out, json: false}
	secret := "ghp_123456789012345678901234567890123456"
	i.toolFailed("Error: bad token " + secret)
	if strings.Contains(out.String(), secret) {
		t.Fatalf("secret leaked in text output: %s", out.String())
	}
	for _, d := range i.details {
		if strings.Contains(d, secret) {
			t.Fatalf("secret leaked in details: %s", d)
		}
	}
}
