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

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// jobvm init checks the controller image read-only (finding 7 of the
// fresh install test of 2026-12-05). An image that exists gets no build
// step. A repository that exists gets no create command.
func TestInitImageStep(t *testing.T) {
	const img = "us-central1-docker.pkg.dev/acme-ci-123/jobvm/controller:latest"
	const repo = "https://artifactregistry.googleapis.com/v1/projects/acme-ci-123/locations/us-central1/repositories/jobvm"
	cases := []struct {
		name    string
		answers map[string]any // the registry answers, by URL prefix
		want    []string
		no      []string
	}{
		{"exists", map[string]any{repo: map[string]any{"name": "r"}},
			[]string{"controller image: " + img + " exists; no build step"},
			[]string{"Build and push the controller image", "repositories create"}},
		{"no tag", map[string]any{repo: map[string]any{"name": "r"}, repo + "/packages/": &gcpdoctor.HTTPError{Code: 404}},
			[]string{"Build and push the controller image", "the repository jobvm exists", "docker push " + img},
			[]string{"repositories create", "no build step"}},
		{"no repository", nil,
			[]string{"Build and push the controller image (from the JobVM source): gcloud artifacts repositories create jobvm", "docker push " + img},
			[]string{"no build step", "when it is not in the registry"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeInstalls(t)
			oldSleep := initSleep
			t.Cleanup(func() { initSleep = oldSleep })
			initSleep = func(time.Duration) {} // the quota pre-check tries again
			for u, a := range tc.answers {
				f.get[u] = a
			}
			initDoctor = func(context.Context, []string, io.Writer) (int, error) { return 0, nil }
			var out bytes.Buffer
			args := []string{"init", "--yes", "--dir", t.TempDir(), "--provider", "gcp", "--project", "acme-ci-123",
				"--owner", "acme", "--name", "ci", "--env", "staging", "--controller-image", img}
			if code, err := run(context.Background(), args, &out); code != 0 || err != nil {
				t.Fatalf("%d %v\n%s", code, err, out.String())
			}
			for _, w := range tc.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("no %q in:\n%s", w, out.String())
				}
			}
			for _, n := range tc.no {
				if strings.Contains(out.String(), n) {
					t.Errorf("%q in:\n%s", n, out.String())
				}
			}
		})
	}
}

// With --no-doctor, no check runs: the step says when to build and when
// to create the repository.
func TestImageStepUnknown(t *testing.T) {
	o := &initOpts{Project: "acme-ci-123", Region: "us-central1", ControllerImage: "us-central1-docker.pkg.dev/acme-ci-123/jobvm/controller:latest"}
	s := o.imageStep()
	for _, w := range []string{"when it is not in the registry", "When the repository jobvm does not exist, first: gcloud artifacts repositories create jobvm"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in %q", w, s)
		}
	}
}

// A folder with a space is quoted in each printed -chdir command.
func TestNextStepsQuoteDir(t *testing.T) {
	var out bytes.Buffer
	dir := t.TempDir() + "/my install"
	args := []string{"init", "--yes", "--no-doctor", "--dir", dir, "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme"}
	if code, err := run(context.Background(), args, &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	s := out.String()
	for _, w := range []string{"-chdir='" + dir + "' init && ", "-chdir='" + dir + "' plan ", "-chdir='" + dir + "' apply ", "-chdir='" + dir + "' output -raw setup_url", "--tf '" + dir + "'"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
	if strings.Contains(s, "-chdir="+dir) || strings.Contains(s, "cd "+dir) {
		t.Errorf("a path with no quotes:\n%s", s)
	}
}

// The create command uses the location and the project of the image
// path, not the region and the project of the install.
func TestImageStepRepoLocation(t *testing.T) {
	o := &initOpts{Project: "acme-ci-123", Region: "us-central1", ControllerImage: "europe-docker.pkg.dev/acme-images/r/controller:v1", image: imageNoRepo}
	s := o.imageStep()
	if !strings.Contains(s, "gcloud artifacts repositories create r --repository-format=docker --location=europe --project=acme-images;") {
		t.Errorf("create command: %q", s)
	}
}
