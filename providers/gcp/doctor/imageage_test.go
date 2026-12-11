// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestImageAgeSource(t *testing.T) {
	api := newFake()
	created := now.Add(-20 * 24 * time.Hour)
	api.set("GET", computeAPI+"projects/p/global/images/family/jobvm-runner-ubuntu-2404",
		map[string]any{"name": "jobvm-runner-ubuntu-2404-20261101", "family": "jobvm-runner-ubuntu-2404", "creationTimestamp": created})
	api.set("GET", computeAPI+"projects/p/global/images/family/jobvm-runner-ubuntu-2404-full",
		map[string]any{"name": "full-1", "creationTimestamp": now}) // no family field: the family of the path
	api.set("GET", computeAPI+"projects/p/global/images/pinned-image",
		map[string]any{"name": "pinned-image", "creationTimestamp": now})
	f := &Facts{Env: map[string]string{
		"JOBVM_IMAGE_X64":   "projects/p/global/images/family/jobvm-runner-ubuntu-2404",
		"JOBVM_IMAGE_ARM64": "https://www.googleapis.com/compute/v1/projects/p/global/images/family/jobvm-runner-ubuntu-2404-arm64",
		"JOBVM_CATALOG": `{"images": {"full": {"x64": "projects/p/global/images/family/jobvm-runner-ubuntu-2404-full"},
			"pin": "projects/p/global/images/pinned-image", "dup": "projects/p/global/images/family/jobvm-runner-ubuntu-2404"}}`,
	}}
	s := &ImageAgeSource{API: api, F: f}
	want := []string{
		"projects/p/global/images/family/jobvm-runner-ubuntu-2404",
		"projects/p/global/images/family/jobvm-runner-ubuntu-2404-arm64",
		"projects/p/global/images/family/jobvm-runner-ubuntu-2404-full",
		"projects/p/global/images/pinned-image",
	}
	if got := s.Paths(); !slices.Equal(got, want) {
		t.Fatalf("paths %v", got)
	}
	imgs, err := s.Images(context.Background())
	if err == nil {
		t.Error("no error for the arm64 family that the fake does not have")
	}
	if len(imgs) != 3 {
		t.Fatalf("images %+v", imgs)
	}
	fams := map[string]string{}
	for _, im := range imgs {
		fams[im.Family] = im.Name
	}
	if fams["jobvm-runner-ubuntu-2404"] != "jobvm-runner-ubuntu-2404-20261101" || fams["jobvm-runner-ubuntu-2404-full"] != "full-1" || fams["pinned-image"] != "pinned-image" {
		t.Errorf("families %v", fams)
	}
	if len(api.calls) != 4 {
		t.Errorf("calls %v", api.calls)
	}
}
