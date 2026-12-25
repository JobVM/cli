// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/license"
	"github.com/jobvm/cli/provider"
)

func cliLease(t *testing.T, n byte, prev string, issued time.Time, days int) (string, string) {
	t.Helper()
	s := sha256.Sum256([]byte("jobvm license dev-0: a test key; never a production key"))
	key := ed25519.NewKeyFromSeed(s[:])
	id := strings.Repeat(string(rune('a'+n)), 32)
	b, _ := json.Marshal(license.Lease{V: 1, LeaseID: id, Prev: prev, InstallID: "inst-1", LicenseID: "lic_1", Tier: "starter",
		Orgs: []int64{}, IssuedAt: issued, ExpiresAt: issued.Add(time.Duration(days) * 24 * time.Hour), Kid: "dev-0"})
	return license.Prefix + base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, b)), id
}

// devVerifier makes the CLI accept the test key dev-0 for the test. A
// normal build has no dev key.
func devVerifier(t *testing.T) {
	s := sha256.Sum256([]byte("jobvm license dev-0: a test key; never a production key"))
	pub := ed25519.NewKeyFromSeed(s[:]).Public().(ed25519.PublicKey)
	old := licenseVerifier
	licenseVerifier = func() license.Verifier {
		return license.Verifier{Keys: map[string]ed25519.PublicKey{"dev-0": pub}, AllowDevKeys: true}
	}
	t.Cleanup(func() { licenseVerifier = old })
}

func TestLicenseCommand(t *testing.T) {
	devVerifier(t)
	st := &provider.MemState{}
	fakeUsageTarget(t, st, 0)
	ctx := context.Background()
	var out bytes.Buffer
	if code, err := run(ctx, []string{"license", "status", "--project", "proj-p1"}, &out); err != nil || code != 0 {
		t.Fatal(code, err)
	}
	if !strings.Contains(out.String(), "jobvm license: none:") || !strings.Contains(out.String(), "Degraded mode") {
		t.Fatalf("status:\n%s", out.String())
	}
	// An air-gapped lease from a file.
	tok, id := cliLease(t, 0, "", time.Now().Add(-time.Hour), 365)
	f := filepath.Join(t.TempDir(), "lease.txt")
	if err := os.WriteFile(f, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code, err := run(ctx, []string{"license", "install", "--project", "proj-p1", f}, &out); err != nil || code != 0 {
		t.Fatal(code, err, out.String())
	}
	if !strings.Contains(out.String(), "stored lease "+id) || !strings.Contains(out.String(), "jobvm license: valid") {
		t.Fatalf("install:\n%s", out.String())
	}
	// An emergency code for another lease: refused.
	bad, _ := cliLease(t, 1, strings.Repeat("f", 32), time.Now(), 14)
	if code, err := run(ctx, []string{"license", "extend", "--project", "proj-p1", bad}, &out); err == nil || code != 1 {
		t.Fatal("a code with a wrong prev was stored")
	}
	// An emergency code with prev = the current lease.
	code14, id2 := cliLease(t, 2, id, time.Now(), 14)
	out.Reset()
	if code, err := run(ctx, []string{"license", "extend", "--project", "proj-p1", code14}, &out); err != nil || code != 0 {
		t.Fatal(code, err)
	}
	if !strings.Contains(out.String(), "lease: "+id2) {
		t.Fatalf("extend:\n%s", out.String())
	}
	// Never a token in the output.
	if strings.Contains(out.String(), license.Prefix) {
		t.Fatalf("a token in the output:\n%s", out.String())
	}
	out.Reset()
	if code, err := run(ctx, []string{"license", "status", "--project", "proj-p1", "--json"}, &out); err != nil || code != 0 || strings.Contains(out.String(), license.Prefix) {
		t.Fatal(code, err, out.String())
	}
}

// TestLicenseStatusEnforce: jobvm license status tells if the runner cap
// applies. With license_enforce = false the controller applies no cap.
func TestLicenseStatusEnforce(t *testing.T) {
	devVerifier(t)
	fakeUsageTarget(t, &provider.MemState{}, 0)
	for _, c := range []struct {
		env     string
		known   bool
		want    []string
		notWant string
	}{
		{"false", true, []string{"not enforced (license_enforce = false): no runner cap", "License: No license\nAll jobs run. Without a valid license, JobVM shows this warning.\n1. Get a license ID. https://jobvm.dev/pricing/\n", "Degraded mode is not enforced"}, "at most"},
		{"", true, []string{"not enforced (license_enforce = false)"}, "at most"},
		{"true", true, []string{"degraded mode: at most 2 runners", "Degraded mode: at most 2 runners"}, "not enforced"},
		{"", false, []string{"degraded mode only with license_enforce = true", "Degraded mode: at most 2 runners"}, "not enforced"},
	} {
		licenseEnvTarget = func(context.Context, common, string) (map[string]string, bool) {
			return map[string]string{"JOBVM_LICENSE_ENFORCE": c.env}, c.known
		}
		var out bytes.Buffer
		if code, err := run(context.Background(), []string{"license", "status", "--project", "proj-p1"}, &out); err != nil || code != 0 {
			t.Fatal(code, err)
		}
		for _, w := range c.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("%q known=%v: no %q in\n%s", c.env, c.known, w, out.String())
			}
		}
		if strings.Contains(out.String(), c.notWant) {
			t.Errorf("%q known=%v: %q in\n%s", c.env, c.known, c.notWant, out.String())
		}
	}
}
