// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// initFake answers the calls of jobvm init in a new project: the
// service list, batchEnable, the install check and the quotas of a new
// project (measured in a new test project on 2026-11-26).
type initFake struct {
	*fakeAPI
	on      map[string]bool
	enabled []string
	// listErrs are the answers of the first reads of the service list.
	listErrs []error
}

const usageURL = "https://serviceusage.googleapis.com/v1/projects/acme-ci-123/services"

func (f *initFake) Get(ctx context.Context, url string, out any) error {
	if strings.HasPrefix(url, usageURL+"?") {
		if len(f.listErrs) > 0 {
			err := f.listErrs[0]
			f.listErrs = f.listErrs[1:]
			return err
		}
		var s []any
		for a := range f.on {
			s = append(s, map[string]any{"config": map[string]any{"name": a}})
		}
		return decodeInto(map[string]any{"services": s}, out)
	}
	return f.fakeAPI.Get(ctx, url, out)
}

func (f *initFake) Post(ctx context.Context, url string, in any, out any) error {
	if url == usageURL+":batchEnable" {
		ids := in.(map[string]any)["serviceIds"].([]string)
		f.enabled = append(f.enabled, ids...)
		for _, a := range ids {
			f.on[a] = true
		}
		return nil
	}
	return f.fakeAPI.Post(ctx, url, in, out)
}

func newInitFake(t *testing.T) *initFake {
	t.Helper()
	f := &initFake{fakeAPI: newFakeAPI(), on: map[string]bool{"serviceusage.googleapis.com": true}}
	c := "https://compute.googleapis.com/compute/v1/projects/acme-ci-123"
	f.get[c+"/aggregated/instances"] = map[string]any{"items": map[string]any{}}
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services"] = map[string]any{"services": []any{}}
	f.get[c+"/regions/us-central1"] = map[string]any{"status": "UP", "quotas": []any{
		map[string]any{"metric": "CPUS", "limit": 200},
		map[string]any{"metric": "N2D_CPUS", "limit": 16},
		map[string]any{"metric": "N2_CPUS", "limit": 200},
		map[string]any{"metric": "C3_CPUS", "limit": 24},
		map[string]any{"metric": "T2D_CPUS", "limit": 24},
		map[string]any{"metric": "T2A_CPUS", "limit": 96},
		map[string]any{"metric": "PREEMPTIBLE_CPUS", "limit": 0},
		map[string]any{"metric": "INSTANCES", "limit": 24},
		map[string]any{"metric": "IN_USE_ADDRESSES", "limit": 8},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 500},
		map[string]any{"metric": "DISKS_TOTAL_GB", "limit": 4096},
	}}
	f.get[c] = map[string]any{"quotas": []any{
		map[string]any{"metric": "CPUS_ALL_REGIONS", "limit": 32},
		map[string]any{"metric": "GPUS_ALL_REGIONS", "limit": 0},
	}}
	q := "https://cloudquotas.googleapis.com/v1/projects/acme-ci-123/locations/global/"
	f.get[q+"services/compute.googleapis.com/quotaInfos/CPUS-PER-VM-FAMILY-per-project-region"] = map[string]any{"dimensionsInfos": []any{
		map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C3D"}, "details": map[string]any{"value": "24"}},
		map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C4A"}, "details": map[string]any{"value": "24"}},
	}}
	f.get[q+"services/compute.googleapis.com/quotaInfos/HDB-TOTAL-GB-per-project-region"] = map[string]any{"dimensionsInfos": []any{
		map[string]any{"dimensions": map[string]any{"region": "us-central1"}, "details": map[string]any{"value": "500"}}}}
	f.get[q+"quotaPreferences"] = map[string]any{}

	oldAPI, oldDoctor, oldSleep, oldGit := initAPI, initDoctor, initSleep, gitLsRemote
	t.Cleanup(func() { initAPI, initDoctor, initSleep, gitLsRemote = oldAPI, oldDoctor, oldSleep, oldGit })
	initAPI = func(context.Context, string) (gcpdoctor.API, error) { return f, nil }
	initDoctor = func(context.Context, []string, io.Writer) (int, error) { return 0, nil }
	initSleep = func(time.Duration) {}
	gitLsRemote = func(context.Context, string, string) error { return nil }
	return f
}

func initArgs(dir string, extra ...string) []string {
	return append([]string{"init", "--yes", "--dir", dir, "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme"}, extra...)
}

// jobvm init turns on the APIs of the install, with a clear message.
func TestInitEnablesAPIs(t *testing.T) {
	f := newInitFake(t)
	var out bytes.Buffer
	if code, err := run(context.Background(), initArgs(t.TempDir()), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	for _, a := range gcpdoctor.InitAPIs {
		if !f.on[a] {
			t.Errorf("%s not turned on", a)
		}
	}
	if slices.Contains(f.enabled, "serviceusage.googleapis.com") {
		t.Error("an API that is on was sent again")
	}
	if !strings.Contains(out.String(), "APIs: turned on 18 APIs") || !strings.Contains(out.String(), "--no-enable-apis") {
		t.Errorf("no clear message:\n%s", out.String())
	}

	// --no-enable-apis: no write; the output and the steps give the command.
	f = newInitFake(t)
	out.Reset()
	if code, err := run(context.Background(), initArgs(t.TempDir(), "--no-enable-apis"), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	if len(f.enabled) != 0 {
		t.Errorf("--no-enable-apis turned on %v", f.enabled)
	}
	if !strings.Contains(out.String(), "gcloud services enable cloudresourcemanager.googleapis.com compute.googleapis.com") {
		t.Errorf("no enable command:\n%s", out.String())
	}
}

// A failed enable is not fatal: jobvm init prints the command and goes on.
func TestInitEnableAPIsFails(t *testing.T) {
	f := newInitFake(t)
	initAPI = func(context.Context, string) (gcpdoctor.API, error) { return f.fakeAPI, nil }
	var out bytes.Buffer
	if code, err := run(context.Background(), initArgs(t.TempDir()), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	if !strings.Contains(out.String(), "APIs: not turned on") || !strings.Contains(out.String(), "gcloud services enable") {
		t.Errorf("no fix:\n%s", out.String())
	}
}

// The quota pre-check before the apply: what fits, the first limit, and
// the ready-to-run requests.
func TestInitQuotaPrecheck(t *testing.T) {
	newInitFake(t)
	dir := t.TempDir()
	var out bytes.Buffer
	if code, err := run(context.Background(), initArgs(dir), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	s := out.String()
	for _, want := range []string{
		"Quota pre-check (us-central1, peak 10 parallel jobs, cpu=2, 75 GB disk, egress external_ip):",
		"this project can run 6 parallel default jobs now (first limit: Hyperdisk space, us-central1)", // c4d: Hyperdisk boot disk
		"IN-USE-ADDRESSES us-central1",
		"jobvm quota request --project acme-ci-123 --region us-central1 --max-vms 10 --dry-run",
		"--send --email YOU@example.com",
		"run jobvm init again with --fit-quotas --force. It sets:",
		"GPUS-ALL-REGIONS",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if !strings.Contains(string(b), "\n  max_vms          = 10\n") || strings.Contains(string(b), "--fit-quotas: these values") {
		t.Errorf("main.tf without --fit-quotas: want the default max_vms = 10 and no fit comment:\n%s", b)
	}
}

// Decision B4 (OD11): jobvm init writes the fleet cap max_vms = 10 when no
// --max-vms is given. --max-vms N writes N, and --max-vms 0 writes no cap
// (no max_vms line; the quota plan keeps the peak 10).
func TestInitDefaultFleetCap(t *testing.T) {
	newInitFake(t)
	for _, c := range []struct {
		name  string
		extra []string
		want  string // the max_vms line; "" is no line
	}{
		{"default", nil, "\n  max_vms          = 10\n"},
		{"set", []string{"--max-vms", "25"}, "\n  max_vms          = 25\n"},
		{"no cap", []string{"--max-vms", "0"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			var out bytes.Buffer
			if code, err := run(context.Background(), initArgs(dir, c.extra...), &out); code != 0 || err != nil {
				t.Fatalf("%d %v\n%s", code, err, out.String())
			}
			b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
			s := string(b)
			if c.want == "" {
				if strings.Contains(s, "\n  max_vms ") {
					t.Errorf("--max-vms 0 wrote a max_vms line:\n%s", s)
				}
				if !strings.Contains(out.String(), "peak 10 parallel jobs") {
					t.Errorf("--max-vms 0: the quota plan has no peak 10:\n%s", out.String())
				}
				return
			}
			if !strings.Contains(s, c.want) {
				t.Errorf("main.tf has no %q:\n%s", c.want, s)
			}
			comment := strings.Contains(s, "the fleet cap of jobvm init (default 10)")
			if comment != (c.name == "default") {
				t.Errorf("default cap comment %v, want %v:\n%s", comment, c.name == "default", s)
			}
			if strings.Contains(s, "# max_vms = ") {
				t.Errorf("main.tf still has the knob max_vms:\n%s", s)
			}
		})
	}
}

// --fit-quotas writes the settings that fit the limits of the project.
// It keeps the external IPs (the module default egress): max_vms is the
// address limit, and init prints the IP quota request. Cloud NAT comes
// only with --fit-quotas=nat or --egress nat.
func TestInitFitQuotas(t *testing.T) {
	newInitFake(t)
	var doctorArgs []string
	initDoctor = func(_ context.Context, args []string, _ io.Writer) (int, error) { doctorArgs = args; return 0, nil }
	dir := t.TempDir()
	var out bytes.Buffer
	if code, err := run(context.Background(), initArgs(dir, "--fit-quotas"), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	for _, want := range []string{"  max_vms          = 8\n", "  disk_default_gb  = 60\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("main.tf has no %q", want)
		}
	}
	if strings.Contains(string(b), "\n  egress ") {
		t.Errorf("--fit-quotas changed the egress:\n%s", b)
	}
	for _, knob := range []string{"# max_vms = ", "# disk_default_gb = "} {
		if strings.Contains(string(b), knob) {
			t.Errorf("main.tf still has the knob %q", knob)
		}
	}
	s := out.String()
	for _, want := range []string{
		"this project can run 8 parallel default jobs now",
		"max_vms = 8: IN-USE-ADDRESSES us-central1 8 holds 8 VMs with an external IP",
		"Ask for more IP addresses",
		"jobvm quota request --project acme-ci-123 --region us-central1 --max-vms 10 --vm-disk-gb 60 --dry-run",
		"--fit-quotas=nat",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in the output:\n%s", want, s)
		}
	}
	if strings.Contains(s, `egress = "nat"`) {
		t.Errorf("--fit-quotas proposes Cloud NAT:\n%s", s)
	}
	if a := strings.Join(doctorArgs, " "); !strings.Contains(a, "--max-vms 8") || strings.Contains(a, "--egress") || !strings.Contains(a, "--vm-disk-gb 60") {
		t.Errorf("preflight args: %s", a)
	}

	// --fit-quotas=nat: Cloud NAT, so the addresses are no limit.
	dir = t.TempDir()
	out.Reset()
	if code, err := run(context.Background(), initArgs(dir, "--fit-quotas=nat"), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	b, _ = os.ReadFile(filepath.Join(dir, "main.tf"))
	for _, want := range []string{"  max_vms          = 10\n", "  egress           = \"nat\"\n", "  disk_default_gb  = 50\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("--fit-quotas=nat: main.tf has no %q", want)
		}
	}
	if !strings.Contains(out.String(), "this project can run 10 parallel default jobs now") {
		t.Errorf("--fit-quotas=nat output:\n%s", out.String())
	}

	// An egress of the user stays: max_vms is then the address limit.
	dir = t.TempDir()
	if code, err := run(context.Background(), initArgs(dir, "--fit-quotas", "--egress", "external_ip"), &bytes.Buffer{}); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	b, _ = os.ReadFile(filepath.Join(dir, "main.tf"))
	for _, want := range []string{"  max_vms          = 8\n", "  egress           = \"external_ip\"\n", "  disk_default_gb  = 60\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("--egress external_ip: main.tf has no %q", want)
		}
	}

	// --fit-quotas needs the quota read, and takes only nat as a value.
	if code, err := run(context.Background(), initArgs(t.TempDir(), "--fit-quotas", "--no-doctor"), &bytes.Buffer{}); code == 0 || err == nil {
		t.Error("--fit-quotas with --no-doctor accepted")
	}
	if code, err := run(context.Background(), initArgs(t.TempDir(), "--fit-quotas=wifi"), &bytes.Buffer{}); code == 0 || err == nil {
		t.Error("--fit-quotas=wifi accepted")
	}
}

// Without --fit-quotas, the pre-check proposes the external IP profile.
func TestInitFitProposal(t *testing.T) {
	newInitFake(t)
	var out bytes.Buffer
	if code, err := run(context.Background(), initArgs(t.TempDir()), &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	s := out.String()
	if !strings.Contains(s, "max_vms = 8") || strings.Contains(s, `egress = "nat"`) || !strings.Contains(s, "--fit-quotas=nat") {
		t.Errorf("proposal:\n%s", s)
	}
}

// --max-vms, --egress and --disk-gb go to main.tf and to the plan.
func TestInitInstallSettings(t *testing.T) {
	dir := t.TempDir()
	args := []string{"init", "--yes", "--no-doctor", "--no-enable-apis", "--dir", dir, "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme",
		"--max-vms", "4", "--egress", "self_nat", "--disk-gb", "40"}
	var out bytes.Buffer
	if code, err := run(context.Background(), args, &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	for _, want := range []string{"  max_vms          = 4\n", "  egress           = \"self_nat\"\n", "  disk_default_gb  = 40\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("main.tf has no %q", want)
		}
	}
	if !strings.Contains(out.String(), "--max-vms 4 --egress self_nat --vm-disk-gb 40") {
		t.Errorf("the preflight step has no plan settings:\n%s", out.String())
	}
	for _, bad := range [][]string{{"--egress", "wifi"}, {"--disk-gb", "5"}, {"--max-vms", "-1"}} {
		a := append([]string{"init", "--yes", "--no-doctor", "--no-enable-apis", "--dir", t.TempDir(), "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme"}, bad...)
		if code, err := run(context.Background(), a, &bytes.Buffer{}); code == 0 || err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// The module source: a local path must have the module, a git source
// must be reachable. The error gives the fix.
func TestInitModuleSource(t *testing.T) {
	newInitFake(t)
	dir := t.TempDir()
	_, err := run(context.Background(), initArgs(dir, "--module-source", "../no-such-dir"), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "no main.tf") || !strings.Contains(err.Error(), "--module-source") {
		t.Errorf("missing local module: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "main.tf")); err == nil {
		t.Error("main.tf written after the error")
	}

	// A local path relative to --dir.
	src := filepath.Join(filepath.Dir(dir), "jobvm-src", "terraform")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "main.tf"), []byte("# module\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, err := run(context.Background(), initArgs(dir, "--module-source", "../jobvm-src/terraform"), &bytes.Buffer{}); code != 0 || err != nil {
		t.Errorf("local module: %d %v", code, err)
	}

	// The default git source of a dev CLI without devsource.go (the
	// jobvm/cli mirror), not reachable.
	setVersion(t, "dev")
	setDevSource(t, "")
	var gotURL, gotRef string
	gitLsRemote = func(_ context.Context, url, ref string) error {
		gotURL, gotRef = url, ref
		return errors.New("fatal: could not read Username for 'https://github.com': terminal prompts disabled")
	}
	_, err = run(context.Background(), initArgs(t.TempDir()), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "not reachable") || !strings.Contains(err.Error(), "--module-source") || !strings.Contains(err.Error(), "could not read Username") {
		t.Errorf("private module: %v", err)
	}
	if gotURL != "https://github.com/jobvm/terraform-google-jobvm.git" || gotRef != "main" {
		t.Errorf("ls-remote %s %s", gotURL, gotRef)
	}
}

func TestParseGitSource(t *testing.T) {
	for in, want := range map[string][2]string{
		"git::https://example.com/acme/src.git//terraform?ref=v0.1.0": {"https://example.com/acme/src.git", "v0.1.0"},
		"git::https://example.com/acme/src.git//terraform":            {"https://example.com/acme/src.git", ""},
		"git::ssh://git@example.com/acme/src.git//terraform?ref=main": {"ssh://git@example.com/acme/src.git", "main"},
		"github.com/jobvm/terraform-google-jobvm?ref=v1.0.0":          {"https://github.com/jobvm/terraform-google-jobvm.git", "v1.0.0"},
	} {
		u, ref, ok := parseGitSource(in)
		if !ok || u != want[0] || ref != want[1] {
			t.Errorf("%s: %s %s %v, want %v", in, u, ref, ok, want)
		}
	}
	for _, in := range []string{"jobvm/jobvm/google", "gcs::https://www.googleapis.com/storage/v1/b/m.zip", "../terraform"} {
		if _, _, ok := parseGitSource(in); ok {
			t.Errorf("%s: parsed as git", in)
		}
	}
}
