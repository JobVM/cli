// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeCreds replaces the credential seams of jobvm install and clears the
// credential variables of the host for the test.
func fakeCreds(t *testing.T, adc bool, token string, tokenErr error) *int {
	t.Helper()
	for _, v := range iacCredVars {
		t.Setenv(v, "")
	}
	oldADC, oldTok := adcFound, gcloudToken
	t.Cleanup(func() { adcFound, gcloudToken = oldADC, oldTok })
	calls := 0
	adcFound = func(context.Context) bool { return adc }
	gcloudToken = func(context.Context) (string, error) {
		calls++
		return token, tokenErr
	}
	return &calls
}

const testToken = "ya29.test-token-value"

// tokenEnv reports the GOOGLE_OAUTH_ACCESS_TOKEN entry of an env list.
func tokenEnv(env []string) string {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "GOOGLE_OAUTH_ACCESS_TOKEN="); ok {
			return v
		}
	}
	return ""
}

// No ADC, but gcloud is logged in: each call of the binary gets the gcloud
// token in its environment. The token is not in the output, not in a file
// of the folder, and not in the environment of jobvm.
func TestInstallGcloudTokenForIaC(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	calls := fakeCreds(t, false, testToken, nil)
	dir := shownPlan(t, t.TempDir())
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out)
	s := out.String()
	if code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, s)
	}
	if len(r.calls) == 0 {
		t.Fatal("no call of the binary")
	}
	for n, env := range r.envs {
		if tokenEnv(env) != testToken {
			t.Errorf("call %q: no token in the env %d", r.calls[n], len(env))
		}
	}
	// One call to choose the route, and one for each call of the binary.
	if *calls != len(r.calls)+1 {
		t.Errorf("gcloud token calls %d, want %d", *calls, len(r.calls)+1)
	}
	if strings.Contains(s, testToken) {
		t.Error("the output has the token")
	}
	if os.Getenv("GOOGLE_OAUTH_ACCESS_TOKEN") != "" {
		t.Error("jobvm set GOOGLE_OAUTH_ACCESS_TOKEN in its own environment")
	}
	for _, w := range []string{"gcloud access token in its environment only", adcFix} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	err = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err == nil && bytes.Contains(b, []byte(testToken)) {
			t.Errorf("%s has the token", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// ADC or a credential variable of the user: jobvm install adds nothing and
// does not call gcloud for a token.
func TestInstallOwnCredsForIaC(t *testing.T) {
	for _, tc := range []struct {
		name string
		adc  bool
		env  string
	}{
		{"adc", true, ""},
		{"GOOGLE_APPLICATION_CREDENTIALS", false, "GOOGLE_APPLICATION_CREDENTIALS"},
		{"GOOGLE_OAUTH_ACCESS_TOKEN", false, "GOOGLE_OAUTH_ACCESS_TOKEN"},
		{"GOOGLE_CREDENTIALS", false, "GOOGLE_CREDENTIALS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setVersion(t, "0.2.0")
			_, r, _ := installFakes(t, "")
			calls := fakeCreds(t, tc.adc, testToken, nil)
			if tc.env != "" {
				t.Setenv(tc.env, "users-own-value")
			}
			dir := shownPlan(t, t.TempDir())
			var out bytes.Buffer
			if code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out); code != 0 || err != nil {
				t.Fatalf("%d %v\n%s", code, err, out.String())
			}
			for n, env := range r.envs {
				if len(env) != 0 {
					t.Errorf("call %q has an extra env (%d entries)", r.calls[n], len(env))
				}
			}
			if *calls != 0 {
				t.Errorf("gcloud token calls %d, want 0", *calls)
			}
			if strings.Contains(out.String(), "users-own-value") {
				t.Error("the output has the value of the variable")
			}
		})
	}
}

// No ADC and no gcloud login: no env, and the init failure names the fix.
func TestInstallNoCredsForIaC(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	fakeCreds(t, false, "", errors.New("not logged in"))
	r.initExit = 1
	dir := shownPlan(t, t.TempDir())
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out)
	if code != 2 || err == nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	if !strings.Contains(err.Error(), "init failed") || !strings.Contains(err.Error(), adcFix) {
		t.Errorf("error %v: want the init failure and the fix %q", err, adcFix)
	}
	if !strings.Contains(out.String(), "none found") {
		t.Errorf("no route note in:\n%s", out.String())
	}
	for _, env := range r.envs {
		if len(env) != 0 {
			t.Errorf("extra env %d entries, want none", len(env))
		}
	}
}

// A failed init leaves a .terraform folder. The next run runs init again
// and does not skip it.
func TestInstallInitAgainAfterFailedInit(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	r.initExit = 1
	dir := shownPlan(t, t.TempDir())
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out)
	if code != 2 || err == nil || !strings.Contains(err.Error(), "init failed") {
		t.Fatalf("run 1: %d %v\n%s", code, err, out.String())
	}
	if !isDir(filepath.Join(dir, ".terraform")) {
		t.Fatal("the fake init left no .terraform folder")
	}
	if r.count("tofu plan") != 0 {
		t.Error("run 1 ran plan after a failed init")
	}

	// Run 2: the user fixed the cause. init runs again, then plan.
	r.initExit = 0
	r.calls = nil
	out.Reset()
	if code, err := run(context.Background(), installArgs(dir, "--yes", "--approve-apply"), &out); code != 0 || err != nil {
		t.Fatalf("run 2: %d %v\n%s", code, err, out.String())
	}
	want := []string{"tofu init", "tofu plan", "tofu show -json tfplan", "tofu apply"}
	var got []string
	for _, c := range r.calls {
		for _, w := range want {
			if strings.HasPrefix(c, w) {
				got = append(got, w)
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("run 2 calls %v, want the order %v", r.calls, want)
	}
}
