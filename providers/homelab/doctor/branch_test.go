// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/usage"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/filestate"
)

func TestReadEnvFileAndStateDir(t *testing.T) {
	if _, err := ReadEnvFile(filepath.Join(t.TempDir(), "missing.env")); err == nil {
		t.Fatal("ReadEnvFile missing succeeded")
	}
	p := filepath.Join(t.TempDir(), "jobvm.env")
	body := "# comment\n\nNO_EQUALS\n  A = 'one' \nB=\"two\"\nC=three\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadEnvFile(p)
	if err != nil || got["A"] != "one" || got["B"] != "two" || got["C"] != "three" || len(got) != 3 {
		t.Fatalf("ReadEnvFile() = %#v, %v", got, err)
	}

	dirTests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "explicit state dir", env: map[string]string{"JOBVM_STATE_DIR": "/srv/st"}, want: "/srv/st"},
		{name: "custom journal", env: map[string]string{"JOBVM_JOURNAL": "/srv/j/tasks.jsonl"}, want: "/srv/j/state"},
		{name: "default journal", env: map[string]string{}, want: "/var/lib/jobvm/state"},
	}
	for _, tc := range dirTests {
		t.Run(tc.name, func(t *testing.T) {
			if d := StateDir(tc.env); d != tc.want {
				t.Errorf("StateDir() = %q, want %q", d, tc.want)
			}
		})
	}
}

func TestUsageTargetAndJobUsage(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	now := time.Now().UTC()
	st := &filestate.FileState{Dir: stateDir}
	ctr := &usage.Counter{Store: st, Env: "staging"}
	for i := 0; i < 4; i++ {
		res, err := ctr.Count(ctx, now, fmt.Sprintf("j%d", i), usage.KindVM)
		if err != nil || res != usage.Counted {
			t.Fatalf("Count(%d) = %s, %v", i, res, err)
		}
	}

	envFile := filepath.Join(t.TempDir(), "jobvm.env")
	if err := os.WriteFile(envFile, []byte("JOBVM_STATE_DIR="+stateDir+"\nJOBVM_ENV=staging\nJOBVM_JOB_LIMIT_MONTHLY=5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, env, limit, err := UsageTarget(envFile)
	if err != nil || env != "staging" || limit != 5 {
		t.Fatalf("UsageTarget() = %q, %d, %v", env, limit, err)
	}
	if _, _, _, err := UsageTarget(filepath.Join(t.TempDir(), "missing.env")); err == nil {
		t.Fatal("UsageTarget missing succeeded")
	}

	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	usageTests := []struct {
		name       string
		env        map[string]string
		addFifth   bool
		wantStatus provider.Status
		wantSubstr string
	}{
		{
			name:       "bad monthly limit",
			env:        map[string]string{"JOBVM_STATE_DIR": stateDir, "JOBVM_JOB_LIMIT_MONTHLY": "-1"},
			wantStatus: provider.Warn,
			wantSubstr: "not 0 or a positive whole number",
		},
		{
			name:       "unreadable state directory",
			env:        map[string]string{"JOBVM_STATE_DIR": notDir},
			wantStatus: provider.Warn,
			wantSubstr: "cannot read the job counts",
		},
		{
			name:       "under 80 percent limit",
			env:        map[string]string{"JOBVM_STATE_DIR": stateDir, "JOBVM_ENV": "staging", "JOBVM_JOB_LIMIT_MONTHLY": "10"},
			wantStatus: provider.Pass,
			wantSubstr: "4",
		},
		{
			name:       "at 80 percent warning",
			env:        map[string]string{"JOBVM_STATE_DIR": stateDir, "JOBVM_ENV": "staging", "JOBVM_JOB_LIMIT_MONTHLY": "5"},
			wantStatus: provider.Warn,
			wantSubstr: "80% of the limit is reached",
		},
		{
			name:       "at 100 percent over limit",
			env:        map[string]string{"JOBVM_STATE_DIR": stateDir, "JOBVM_ENV": "staging", "JOBVM_JOB_LIMIT_MONTHLY": "5"},
			addFifth:   true,
			wantStatus: provider.Warn,
			wantSubstr: "the limit is reached",
		},
	}
	for _, tc := range usageTests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.addFifth {
				if _, err := ctr.Count(ctx, now, "j4", usage.KindVM); err != nil {
					t.Fatal(err)
				}
			}
			c := &checker{file: "jobvm.env", env: tc.env}
			r := c.jobUsage(ctx)
			if r.Status != tc.wantStatus || !strings.Contains(r.Reason, tc.wantSubstr) {
				t.Fatalf("jobUsage() = %+v, want %s containing %q", r, tc.wantStatus, tc.wantSubstr)
			}
		})
	}

	// licenseCheck error branches and vendorTelemetryCheck.
	badLimit := &checker{file: "jobvm.env", env: map[string]string{"JOBVM_JOB_LIMIT_MONTHLY": "bad"}}
	if r := badLimit.licenseCheck(ctx); r.Status != provider.Warn {
		t.Errorf("licenseCheck bad limit = %+v", r)
	}
	badState := &checker{file: "jobvm.env", env: map[string]string{"JOBVM_STATE_DIR": notDir}}
	if r := badState.licenseCheck(ctx); r.Status != provider.Warn || !strings.Contains(r.Reason, "cannot read the license state") {
		t.Errorf("licenseCheck bad state = %+v", r)
	}
	for _, v := range []string{"", "false", "true"} {
		c := &checker{file: "jobvm.env", env: map[string]string{"JOBVM_VENDOR_TELEMETRY": v}}
		if r := c.vendorTelemetryCheck(ctx); r.Status != provider.Pass {
			t.Errorf("vendorTelemetryCheck(%q) = %+v", v, r)
		}
	}
}

func TestEnvCredentialAndKVMBranches(t *testing.T) {
	ctx := context.Background()
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("token-placeholder\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Missing env file in newChecker / envFile.
	d := &Doctor{}
	cs, err := d.Preflight(ctx, provider.DoctorOptions{Params: map[string]string{"env-file": filepath.Join(t.TempDir(), "nope.env")}})
	if err != nil {
		t.Fatal(err)
	}
	if r := get(t, cs, "pre.hl.env"); r.Status != provider.Fail || !strings.Contains(r.Reason, "cannot read") {
		t.Fatalf("missing envFile = %+v", r)
	}

	credTests := []struct {
		name       string
		env        map[string]string
		wantStatus provider.Status
		wantDetail string
	}{
		{
			name:       "missing provider and bad app id",
			env:        map[string]string{"JOBVM_ALLOWED_OWNERS": "acme", "GITHUB_APP_ID": "abc"},
			wantStatus: provider.Fail,
			wantDetail: "GITHUB_APP_ID is not a number",
		},
		{
			name:       "app id without key",
			env:        map[string]string{"JOBVM_PROVIDER": "homelab", "JOBVM_ALLOWED_OWNERS": "acme", "GITHUB_APP_ID": "12"},
			wantStatus: provider.Fail,
			wantDetail: "GITHUB_APP_PRIVATE_KEY_FILE is not set",
		},
		{
			name:       "app id with unreadable key file",
			env:        map[string]string{"JOBVM_PROVIDER": "homelab", "JOBVM_ALLOWED_OWNERS": "acme", "GITHUB_APP_ID": "12", "GITHUB_APP_PRIVATE_KEY_FILE": "/nonexistent/key"},
			wantStatus: provider.Fail,
			wantDetail: "GITHUB_APP_PRIVATE_KEY_FILE",
		},
		{
			name:       "app id with inline key",
			env:        map[string]string{"JOBVM_PROVIDER": "homelab", "JOBVM_ALLOWED_OWNERS": "acme", "GITHUB_APP_ID": "12", "GITHUB_APP_PRIVATE_KEY": "inline-placeholder"},
			wantStatus: provider.Pass,
			wantDetail: "app (env GITHUB_APP_PRIVATE_KEY)",
		},
		{
			name:       "token from file",
			env:        map[string]string{"JOBVM_PROVIDER": "homelab", "JOBVM_ALLOWED_OWNERS": "acme", "GITHUB_TOKEN_FILE": tokFile},
			wantStatus: provider.Pass,
			wantDetail: "token (file " + tokFile + ")",
		},
		{
			name:       "unreadable token file",
			env:        map[string]string{"JOBVM_PROVIDER": "homelab", "JOBVM_ALLOWED_OWNERS": "acme", "GITHUB_TOKEN_FILE": "/nonexistent/tok"},
			wantStatus: provider.Fail,
			wantDetail: "GITHUB_TOKEN_FILE",
		},
	}
	for _, tc := range credTests {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "jobvm.env")
			if err := os.WriteFile(f, []byte("# test\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			c := &checker{d: &Doctor{}, file: f, env: tc.env}
			r := c.envFile(ctx)
			if r.Status != tc.wantStatus || !strings.Contains(strings.Join(r.Details, "; "), tc.wantDetail) {
				t.Fatalf("envFile() = %+v, want %s with %q", r, tc.wantStatus, tc.wantDetail)
			}
		})
	}

	kvmTests := []struct {
		name string
		typ  string
		stat func(string) (os.FileInfo, error)
		want provider.Status
	}{
		{
			name: "container skips kvm",
			typ:  "container",
			want: provider.Pass,
		},
		{
			name: "missing /dev/kvm",
			typ:  "virtual-machine",
			stat: func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
			want: provider.Fail,
		},
		{
			name: "not a device",
			typ:  "virtual-machine",
			stat: func(string) (os.FileInfo, error) { return fakeInfo{mode: 0o644}, nil },
			want: provider.Fail,
		},
	}
	for _, tc := range kvmTests {
		t.Run(tc.name, func(t *testing.T) {
			c := &checker{d: &Doctor{Stat: tc.stat}, file: "jobvm.env", env: map[string]string{"JOBVM_INCUS_TYPE": tc.typ}}
			if r := c.kvm(ctx); r.Status != tc.want {
				t.Fatalf("kvm() = %+v, want %s", r, tc.want)
			}
		})
	}
}

func TestIncusGetAndChecksBranches(t *testing.T) {
	ctx := context.Background()

	// Registered doctor factory works.
	if reg, err := provider.NewDoctor("homelab"); err != nil || reg == nil {
		t.Fatalf("NewDoctor(homelab) = %v, %v", reg, err)
	}

	// Real unix socket for incusGet branches: 200 OK, 404 JSON error, non-JSON error.
	sock := filepath.Join(t.TempDir(), "incus.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1.0":
			io.WriteString(w, `{"metadata":{"api_status":"stable","environment":{"server_version":"6.1"}}}`)
		case "/1.0/projects/default":
			io.WriteString(w, `{"metadata":{"name":"default"}}`)
		case "/1.0/instances":
			io.WriteString(w, `{"metadata":[{"name":"other","status":"Stopped"},{"name":"jobvm-1","status":"Running","created_at":"2026-12-17T00:00:00Z"}]}`)
		case "/bad-json":
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, `not-json`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":"not found","error_code":404}`)
		}
	}))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	c := &checker{d: &Doctor{}, file: "jobvm.env", env: map[string]string{"JOBVM_INCUS_SOCKET": sock}}
	if r := c.incus(ctx); r.Status != provider.Pass {
		t.Fatalf("incus over unix socket = %+v", r)
	}
	if r := c.instances(ctx); r.Status != provider.Pass || !strings.Contains(r.Reason, "1 runner instances, none orphaned") {
		t.Fatalf("instances over unix socket = %+v", r)
	}
	if r := c.image(ctx); r.Status != provider.Fail {
		t.Fatalf("missing image over unix socket = %+v", r)
	}
	var dummy map[string]any
	if err := c.incusGet(ctx, "/bad-json", &dummy); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("bad json err = %v", err)
	}

	// Remote Incus URL skips incus, image and instances.
	rem := &checker{d: &Doctor{}, file: "jobvm.env", env: map[string]string{"JOBVM_INCUS_URL": "https://incus.example:8443"}}
	for name, fn := range map[string]func(context.Context) provider.Result{
		"incus":     rem.incus,
		"image":     rem.image,
		"instances": rem.instances,
	} {
		if r := fn(ctx); r.Status != provider.Skip {
			t.Errorf("remote %s = %+v, want SKIP", name, r)
		}
	}

	// Remote image alias ("images:...") skips pre.hl.image.
	remImg := &checker{d: &Doctor{}, file: "jobvm.env", env: map[string]string{"JOBVM_IMAGE_X64": "images:ubuntu/24.04/cloud"}}
	if r := remImg.image(ctx); r.Status != provider.Skip {
		t.Errorf("remote image alias = %+v", r)
	}

	// Daemon down (non-incusError): incus fails, image skips, instances fails.
	down := &checker{d: &Doctor{Incus: func(context.Context, string, any) error { return errors.New("dial unix: refused") }}, file: "jobvm.env", env: map[string]string{}}
	if r := down.incus(ctx); r.Status != provider.Fail {
		t.Errorf("down incus = %+v", r)
	}
	if r := down.image(ctx); r.Status != provider.Skip {
		t.Errorf("down image = %+v", r)
	}
	if r := down.instances(ctx); r.Status != provider.Fail {
		t.Errorf("down instances = %+v", r)
	}

	// Controller check: 0.0.0.0 normalization, HTTP 503 failure, and connection failure; Discover controller-url.
	ctl503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer ctl503.Close()
	port := ctl503.URL[strings.LastIndex(ctl503.URL, ":")+1:]
	c503 := &checker{d: &Doctor{}, file: "jobvm.env", env: map[string]string{"JOBVM_LISTEN": "0.0.0.0:" + port}}
	if r := c503.controller(ctx); r.Status != provider.Fail || !strings.Contains(r.Reason, "HTTP 503") {
		t.Errorf("controller 503 = %+v", r)
	}
	ctl503.Close()
	cClosed := &checker{d: &Doctor{}, file: "jobvm.env", env: map[string]string{"JOBVM_LISTEN": ":" + port}}
	if r := cClosed.controller(ctx); r.Status != provider.Fail {
		t.Errorf("controller closed = %+v", r)
	}

	inst, _, err := (&Doctor{}).Discover(ctx, provider.DoctorOptions{
		Name:   "jobvm",
		Params: map[string]string{"env-file": filepath.Join(t.TempDir(), "missing.env"), "controller-url": "https://ci.example.com"},
	})
	if err != nil || inst.ControllerURL != "https://ci.example.com" || len(inst.ServiceURLs) != 1 {
		t.Fatalf("Discover controller-url = %+v, %v", inst, err)
	}
}
