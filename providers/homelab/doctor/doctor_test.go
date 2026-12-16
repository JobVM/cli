// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

type fakeInfo struct {
	os.FileInfo
	mode fs.FileMode
}

func (f fakeInfo) Mode() fs.FileMode { return f.mode }

func setup(t *testing.T, env string, mode os.FileMode) (string, *Doctor) {
	dir := t.TempDir()
	key := filepath.Join(dir, "app.pem")
	os.WriteFile(key, []byte("-----BEGIN RSA PRIVATE KEY-----\nx\n-----END RSA PRIVATE KEY-----\n"), 0o600)
	p := filepath.Join(dir, "jobvm.env")
	os.WriteFile(p, []byte(strings.ReplaceAll(env, "KEYFILE", key)), mode)
	os.Chmod(p, mode)
	answers := map[string]any{
		"/1.0":                map[string]any{"api_status": "stable", "environment": map[string]any{"server_version": "6.0.3"}},
		"/1.0/projects/jobvm": map[string]any{"name": "jobvm"},
		"/1.0/images/aliases/jobvm-runner?project=jobvm": map[string]any{"target": "abcdef0123456789"},
		"/1.0/instances?recursion=1&project=jobvm": []any{
			map[string]any{"name": "jobvm-1", "status": "Running", "created_at": time.Now()},
			map[string]any{"name": "jobvm-2", "status": "Stopped", "created_at": time.Now().Add(-time.Hour)},
		},
	}
	d := &Doctor{
		Incus: func(_ context.Context, path string, out any) error {
			v, ok := answers[path]
			if !ok {
				return &incusError{Code: 404, Msg: "not found"}
			}
			b, _ := json.Marshal(v)
			return json.Unmarshal(b, out)
		},
		Stat: func(name string) (os.FileInfo, error) {
			if name == "/dev/kvm" {
				return fakeInfo{mode: os.ModeDevice | 0o660}, nil
			}
			return os.Stat(name)
		},
	}
	return p, d
}

func get(t *testing.T, cs []provider.Check, id string) provider.Result {
	t.Helper()
	for _, c := range cs {
		if c.ID == id {
			return c.Run(context.Background())
		}
	}
	t.Fatalf("no check %s", id)
	return provider.Result{}
}

const goodEnv = "JOBVM_PROVIDER=homelab\nJOBVM_ALLOWED_OWNERS=acme\nJOBVM_INCUS_PROJECT=jobvm\nGITHUB_APP_ID=12\nGITHUB_APP_PRIVATE_KEY_FILE=KEYFILE\n"

func TestPreflight(t *testing.T) {
	p, d := setup(t, goodEnv, 0o600)
	cs, _ := d.Preflight(context.Background(), provider.DoctorOptions{Params: map[string]string{"env-file": p}})
	for id, want := range map[string]provider.Status{"pre.hl.env": provider.Pass, "pre.hl.kvm": provider.Pass, "pre.hl.incus": provider.Pass, "pre.hl.image": provider.Pass} {
		if r := get(t, cs, id); r.Status != want {
			t.Errorf("%s: %+v", id, r)
		}
	}
	r := get(t, cs, "pre.hl.env")
	if strings.Contains(strings.Join(r.Details, " "), "BEGIN") {
		t.Error("key value in the details")
	}

	p, d = setup(t, "JOBVM_PROVIDER=homelab\nJOBVM_INCUS_PROJECT=other\nJOBVM_IMAGE_X64=nope\n", 0o644)
	cs, _ = d.Preflight(context.Background(), provider.DoctorOptions{Params: map[string]string{"env-file": p}})
	if r := get(t, cs, "pre.hl.env"); r.Status != provider.Fail || len(r.Details) != 2 {
		t.Errorf("env: %+v", r)
	}
	if r := get(t, cs, "pre.hl.incus"); r.Status != provider.Fail || !strings.Contains(r.Fix, "incus project create other") {
		t.Errorf("incus: %+v", r)
	}
	if r := get(t, cs, "pre.hl.image"); r.Status != provider.Fail || !strings.Contains(r.Fix, "JOBVM_IMAGE_X64=images:ubuntu/24.04/cloud") || strings.Contains(r.Fix, "build-incus") {
		t.Errorf("image: %+v", r)
	}
	// Mode 0644 with complete settings is a WARN.
	p, d = setup(t, goodEnv, 0o644)
	cs, _ = d.Preflight(context.Background(), provider.DoctorOptions{Params: map[string]string{"env-file": p}})
	if r := get(t, cs, "pre.hl.env"); r.Status != provider.Warn {
		t.Errorf("mode: %+v", r)
	}
}

func TestDiscover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) }))
	defer srv.Close()
	env := goodEnv + "JOBVM_LISTEN=" + strings.TrimPrefix(srv.URL, "http://") + "\n"
	p, d := setup(t, env, 0o600)
	inst, cs, err := d.Discover(context.Background(), provider.DoctorOptions{Name: "jobvm", Params: map[string]string{"env-file": p}})
	if err != nil {
		t.Fatal(err)
	}
	if inst.Provider != "homelab" || len(inst.Owners) != 1 {
		t.Errorf("%+v", inst)
	}
	cred, err := inst.GitHubCredential(context.Background())
	if err != nil || cred.Kind != "app" || cred.AppID != 12 {
		t.Errorf("%+v %v", cred, err)
	}
	if r := get(t, cs, "hl.controller"); r.Status != provider.Pass {
		t.Errorf("controller: %+v", r)
	}
	if r := get(t, cs, "hl.instances"); r.Status != provider.Warn || !strings.Contains(r.Reason, "2 runner instances, 1 stopped") {
		t.Errorf("instances: %+v", r)
	}
}
