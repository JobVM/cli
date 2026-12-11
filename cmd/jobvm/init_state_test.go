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

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// stateFake is initFake with the Cloud Storage bucket calls of
// --state-bucket and --create-state-bucket.
type stateFake struct {
	*initFake
	exists  bool
	created []map[string]any
	project string // the project query of the create call
	// The metadata of an existing bucket. newStateFake sets a good
	// bucket in the project acme-ci-123 (number 111).
	number, pap      string
	uniform, version bool
	getErr           error             // the error of the bucket GET
	numbers          map[string]string // project ID -> project number
}

const bucketsURL = "https://storage.googleapis.com/storage/v1/b"

const crmProjects = "https://cloudresourcemanager.googleapis.com/v1/projects/"

func (f *stateFake) Get(ctx context.Context, url string, out any) error {
	if strings.HasPrefix(url, bucketsURL+"/") {
		if f.getErr != nil {
			return f.getErr
		}
		if !f.exists {
			return &gcpdoctor.HTTPError{Code: 404, Msg: "fake: no bucket"}
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(url, bucketsURL+"/"), "?")
		return decodeInto(map[string]any{"name": name, "projectNumber": f.number,
			"versioning": map[string]any{"enabled": f.version},
			"iamConfiguration": map[string]any{"uniformBucketLevelAccess": map[string]any{"enabled": f.uniform},
				"publicAccessPrevention": f.pap}}, out)
	}
	if id, ok := strings.CutPrefix(url, crmProjects); ok {
		if n, ok := f.numbers[id]; ok {
			return decodeInto(map[string]any{"projectId": id, "projectNumber": n}, out)
		}
		return &gcpdoctor.HTTPError{Code: 403, Msg: "fake: no project"}
	}
	return f.initFake.Get(ctx, url, out)
}

func (f *stateFake) Post(ctx context.Context, url string, in any, out any) error {
	if strings.HasPrefix(url, bucketsURL+"?") {
		f.created = append(f.created, in.(map[string]any))
		f.project = url
		f.exists = true
		return nil
	}
	return f.initFake.Post(ctx, url, in, out)
}

func newStateFake(t *testing.T, exists bool) *stateFake {
	t.Helper()
	f := &stateFake{initFake: newInitFake(t), exists: exists, number: "111", pap: "enforced", uniform: true, version: true,
		numbers: map[string]string{"acme-ci-123": "111", "acme-admin": "222"}}
	for _, a := range gcpdoctor.InitAPIs {
		f.on[a] = true
	}
	initAPI = func(context.Context, string) (gcpdoctor.API, error) { return f, nil }
	return f
}

// TestInitStateBucket: --state-bucket writes a gcs backend with a prefix
// per install. The default stays the local state.
func TestInitStateBucket(t *testing.T) {
	onPath(t, "terraform")
	base := []string{"init", "--yes", "--no-doctor", "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme"}

	dir := t.TempDir()
	if code, err := run(context.Background(), append(base, "--dir", dir), &bytes.Buffer{}); code != 0 {
		t.Fatal(code, err)
	}
	if s := mustRead(t, filepath.Join(dir, "main.tf")); strings.Contains(s, `backend "gcs"`) {
		t.Error("default main.tf has a gcs backend")
	}

	for _, tc := range []struct {
		args       []string
		bucket     string
		wantPrefix string
	}{
		{[]string{"--state-bucket", "acme-tfstate"}, "acme-tfstate", "jobvm/acme-ci-123/jobvm"},
		{[]string{"--state-bucket", "gs://acme-tfstate", "--name", "ci2", "--env", "staging"}, "acme-tfstate", "jobvm/acme-ci-123/ci2"},
	} {
		dir := t.TempDir()
		var out bytes.Buffer
		if code, err := run(context.Background(), append(append(base, "--dir", dir), tc.args...), &out); code != 0 {
			t.Fatalf("%v: %d %v\n%s", tc.args, code, err, out.String())
		}
		s := mustRead(t, filepath.Join(dir, "main.tf"))
		for _, want := range []string{
			"  backend \"gcs\" {\n",
			"    bucket = \"" + tc.bucket + "\"\n",
			"    prefix = \"" + tc.wantPrefix + "\"\n",
		} {
			if !strings.Contains(s, want) {
				t.Errorf("%v: main.tf has no %q", tc.args, want)
			}
		}
		if !strings.Contains(out.String(), "gs://"+tc.bucket) {
			t.Errorf("%v: the output does not name the bucket:\n%s", tc.args, out.String())
		}
	}

	bad := [][]string{
		{"--state-bucket", "Bad_Bucket"},
		{"--state-bucket", "ab"},
		{"--state-bucket", "goog-state"},
		{"--state-bucket", "-state"},
		{"--create-state-bucket"},                                   // no bucket
		{"--state-bucket", "acme-tfstate", "--create-state-bucket"}, // with --no-doctor
	}
	for _, a := range bad {
		if code, err := run(context.Background(), append(append(base, "--dir", t.TempDir()), a...), &bytes.Buffer{}); code == 0 || err == nil {
			t.Errorf("%v accepted", a)
		}
	}
}

// TestInitCreateStateBucket: jobvm init creates the bucket only with
// --create-state-bucket, and in a terminal only after a yes.
func TestInitCreateStateBucket(t *testing.T) {
	onPath(t, "terraform")
	base := []string{"init", "--provider", "gcp", "--project", "acme-ci-123", "--region", "us-central1", "--owner", "acme", "--auth", "app", "--state-bucket", "acme-tfstate"}

	// No --create-state-bucket: no create. A missing bucket gives the fix.
	f := newStateFake(t, false)
	var out bytes.Buffer
	if code, err := run(context.Background(), append(base, "--yes", "--dir", t.TempDir()), &out); code != 0 {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	if len(f.created) != 0 {
		t.Errorf("created a bucket without --create-state-bucket: %v", f.created)
	}
	if !strings.Contains(out.String(), "--create-state-bucket") {
		t.Errorf("no fix for the missing bucket:\n%s", out.String())
	}

	// --yes --create-state-bucket: create with versioning, uniform
	// access and public access prevention, in the region of the install.
	f = newStateFake(t, false)
	out.Reset()
	if code, err := run(context.Background(), append(base, "--yes", "--create-state-bucket", "--dir", t.TempDir()), &out); code != 0 {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	if len(f.created) != 1 {
		t.Fatalf("created %d buckets, want 1\n%s", len(f.created), out.String())
	}
	b := f.created[0]
	if b["name"] != "acme-tfstate" || b["location"] != "us-central1" {
		t.Errorf("bucket: %v", b)
	}
	if v, _ := b["versioning"].(map[string]any); v["enabled"] != true {
		t.Errorf("versioning: %v", b["versioning"])
	}
	iam, _ := b["iamConfiguration"].(map[string]any)
	if u, _ := iam["uniformBucketLevelAccess"].(map[string]any); u["enabled"] != true {
		t.Errorf("uniform access: %v", iam)
	}
	if iam["publicAccessPrevention"] != "enforced" {
		t.Errorf("public access prevention: %v", iam)
	}
	if !strings.Contains(f.project, "project=acme-ci-123") {
		t.Errorf("create URL %s", f.project)
	}

	// The bucket exists: no create.
	f = newStateFake(t, true)
	out.Reset()
	if code, err := run(context.Background(), append(base, "--yes", "--create-state-bucket", "--dir", t.TempDir()), &out); code != 0 {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	if len(f.created) != 0 {
		t.Errorf("created a bucket that exists")
	}

	// In a terminal: "n" creates nothing, "y" creates the bucket.
	old := stdin
	t.Cleanup(func() { stdin = old })
	for _, tc := range []struct {
		answer string
		want   int
	}{{"n\n", 0}, {"\n", 0}, {"y\n", 1}} {
		f = newStateFake(t, false)
		stdin = strings.NewReader(tc.answer)
		out.Reset()
		if code, err := run(context.Background(), append(base, "--create-state-bucket", "--dir", t.TempDir()), &out); code != 0 {
			t.Fatalf("%q: %d %v\n%s", tc.answer, code, err, out.String())
		}
		if len(f.created) != tc.want {
			t.Errorf("answer %q: created %d buckets, want %d", tc.answer, len(f.created), tc.want)
		}
	}
}

// TestInitStateBucketOwner (F-05 of docs/research/security-review-2026-11-27.md):
// an existing state bucket must be in the install project (or in the
// project of --state-project), with uniform access and enforced public
// access prevention. jobvm init refuses another bucket.
func TestInitStateBucketOwner(t *testing.T) {
	onPath(t, "terraform")
	base := []string{"init", "--yes", "--provider", "gcp", "--project", "acme-ci-123", "--region", "us-central1", "--owner", "acme", "--auth", "app", "--state-bucket", "acme-tfstate"}
	for _, tc := range []struct {
		name  string
		set   func(f *stateFake)
		extra []string
		ok    bool
		want  string
	}{
		{"good", func(*stateFake) {}, nil, true, "gs://acme-tfstate exists"},
		{"other project", func(f *stateFake) { f.number = "999" }, nil, false, "not in the project acme-ci-123"},
		{"named project", func(f *stateFake) { f.number = "222" }, []string{"--state-project", "acme-admin"}, true, "exists"},
		{"named project, wrong", func(f *stateFake) { f.number = "999" }, []string{"--state-project", "acme-admin"}, false, "not in the project acme-admin"},
		{"no uniform access", func(f *stateFake) { f.uniform = false }, nil, false, "uniform bucket-level access"},
		{"public access", func(f *stateFake) { f.pap = "inherited" }, nil, false, "public access prevention"},
		{"no versioning", func(f *stateFake) { f.version = false }, nil, true, "versioning is off"},
		{"denied", func(f *stateFake) { f.getErr = &gcpdoctor.HTTPError{Code: 403, Msg: "fake: denied"} }, nil, false, "cannot check"},
		{"project unknown", func(f *stateFake) { delete(f.numbers, "acme-ci-123") }, nil, false, "cannot check"},
	} {
		f := newStateFake(t, true)
		tc.set(f)
		var out bytes.Buffer
		code, err := run(context.Background(), append(append(base, "--dir", t.TempDir()), tc.extra...), &out)
		text := out.String()
		if err != nil {
			text += "\n" + err.Error()
		}
		if (code == 0) != tc.ok {
			t.Errorf("%s: exit %d, want ok %v:\n%s", tc.name, code, tc.ok, text)
		}
		if !strings.Contains(text, tc.want) {
			t.Errorf("%s: no %q in:\n%s", tc.name, tc.want, text)
		}
		if len(f.created) != 0 {
			t.Errorf("%s: created a bucket", tc.name)
		}
	}
}

// jobvm install refuses a state bucket of another project before main.tf.
func TestInstallStateBucketOtherProject(t *testing.T) {
	setVersion(t, "0.2.0")
	_, r, _ := installFakes(t, "")
	f := newStateFake(t, true)
	f.number = "999"
	dir := t.TempDir()
	var out bytes.Buffer
	code, err := run(context.Background(), installArgs(dir, "--yes", "--state-bucket", "acme-tfstate"), &out)
	text := out.String()
	if err != nil {
		text += "\n" + err.Error()
	}
	if code == 0 || !strings.Contains(text, "not in the project acme-ci-123") {
		t.Fatalf("exit %d:\n%s", code, text)
	}
	if r.count("tofu") != 0 {
		t.Errorf("calls %v", r.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "main.tf")); err == nil {
		t.Error("main.tf written")
	}
}
