// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// TestInitAPIsMatchModule derives the API list from the module: each
// service name in terraform/ is in InitAPIs (the module turns it on with
// the defaults) or in OptionalAPIs (a setting turns it on).
func TestInitAPIsMatchModule(t *testing.T) {
	needSourceRepo(t)
	var files []string
	for _, g := range []string{"*.tf", "modules/*/*.tf"} {
		m, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "terraform", g))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) < 10 {
		t.Fatalf("module files not found: %v", files)
	}
	re := regexp.MustCompile(`"([a-z0-9]+\.googleapis\.com)"`)
	seen := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			seen[m[1]] = true
			if !slices.Contains(InitAPIs, m[1]) && OptionalAPIs[m[1]] == "" {
				t.Errorf("%s (in %s) is not in InitAPIs or OptionalAPIs", m[1], filepath.Base(f))
			}
		}
	}
	for _, a := range RequiredAPIs {
		if !slices.Contains(InitAPIs, a) {
			t.Errorf("RequiredAPIs has %s, InitAPIs does not", a)
		}
	}
	for _, a := range bootstrapAPIs {
		if !slices.Contains(InitAPIs, a) {
			t.Errorf("bootstrap API %s is not in InitAPIs", a)
		}
	}
	for a := range OptionalAPIs {
		if slices.Contains(InitAPIs, a) {
			t.Errorf("%s is in InitAPIs and OptionalAPIs", a)
		}
		if !seen[a] {
			t.Errorf("OptionalAPIs has %s, the module does not", a)
		}
	}
}

// enableFake turns the APIs of a batchEnable call on in the service list.
type enableFake struct {
	*fakeAPI
	on      map[string]bool
	batches [][]string
	lag     int // list calls after a batchEnable that still show the old state
}

func (f *enableFake) Get(ctx context.Context, url string, out any) error {
	if strings.HasPrefix(url, usageAPI+"projects/p1/services?") {
		if f.lag > 0 {
			f.lag--
		} else {
			var s []any
			for a := range f.on {
				s = append(s, map[string]any{"config": map[string]any{"name": a}})
			}
			f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": s})
		}
	}
	return f.fakeAPI.Get(ctx, url, out)
}

func (f *enableFake) Post(ctx context.Context, url string, in any, out any) error {
	if url == usageAPI+"projects/p1/services:batchEnable" {
		ids := in.(map[string]any)["serviceIds"].([]string)
		f.batches = append(f.batches, ids)
		for _, a := range ids {
			f.on[a] = true
		}
		return nil
	}
	return f.fakeAPI.Post(ctx, url, in, out)
}

func TestEnableAPIs(t *testing.T) {
	f := &enableFake{fakeAPI: newFake(), on: map[string]bool{"serviceusage.googleapis.com": true}, lag: 2}
	f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": []any{
		map[string]any{"config": map[string]any{"name": "serviceusage.googleapis.com"}}}})
	var slept time.Duration
	e := &APIEnabler{API: f, Project: "p1", Sleep: func(d time.Duration) { slept += d }}
	off, err := e.Off(context.Background(), InitAPIs)
	if err != nil || len(off) != len(InitAPIs)-1 || slices.Contains(off, "serviceusage.googleapis.com") {
		t.Fatalf("off: %v %v", off, err)
	}
	done, err := e.Enable(context.Background(), InitAPIs)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(done, off) {
		t.Errorf("enabled %v, want %v", done, off)
	}
	// batchEnable takes at most 20 services in one call.
	n := 0
	for _, b := range f.batches {
		if len(b) > 20 {
			t.Errorf("batch of %d", len(b))
		}
		n += len(b)
	}
	if n != len(off) {
		t.Errorf("%d APIs sent, want %d", n, len(off))
	}
	if slept == 0 {
		t.Error("no wait for the propagation")
	}
	// All on: no call.
	f.batches = nil
	if done, err := e.Enable(context.Background(), InitAPIs); err != nil || len(done) != 0 || len(f.batches) != 0 {
		t.Errorf("second run: %v %v %v", done, err, f.batches)
	}
}

func TestEnableAPIsTimeout(t *testing.T) {
	f := &enableFake{fakeAPI: newFake(), on: map[string]bool{}, lag: 1000}
	f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": []any{}})
	e := &APIEnabler{API: f, Project: "p1", Sleep: func(time.Duration) {}}
	_, err := e.Enable(context.Background(), []string{"compute.googleapis.com"})
	if err == nil || !strings.Contains(err.Error(), "compute.googleapis.com") {
		t.Errorf("err %v", err)
	}
}

// The preflight checks the APIs that jobvm init turns on: the bootstrap
// APIs FAIL, the others WARN with the command.
func TestPreflightAPIsInit(t *testing.T) {
	f := preflightFake()
	r := preflightRun(t, f, nil, "pre.gcp.apis")
	want(t, r, provider.Warn, "APIs off;")
	if !strings.Contains(r.Fix, "jobvm init") || !strings.Contains(r.Fix, "gcloud services enable") || !strings.Contains(r.Fix, "artifactregistry.googleapis.com") {
		t.Errorf("fix %q", r.Fix)
	}
	var all []any
	for _, a := range InitAPIs {
		all = append(all, map[string]any{"config": map[string]any{"name": a}})
	}
	f.set("GET", usageAPI+"projects/p1/services", map[string]any{"services": all})
	want(t, preflightRun(t, f, nil, "pre.gcp.apis"), provider.Pass, "APIs on")
}

// sourceRepo reports a test run in the JobVM source repository. The
// public CLI mirror jobvm/cli (scripts/cli-release.sh) has the Go
// packages only, without the Terraform module, the docs and the VERSION
// file of the source repository.
func sourceRepo() bool {
	_, err := os.Stat("../../../../controller/go.mod")
	return err == nil
}

// needSourceRepo skips a test that reads files of the source repository
// when it runs in the CLI mirror. In the source repository a missing
// file still fails the test.
func needSourceRepo(t *testing.T) {
	t.Helper()
	if !sourceRepo() {
		t.Skip("not in the JobVM source repository (the CLI mirror has no Terraform module and docs)")
	}
}
