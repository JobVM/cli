// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The image age source of the controller (internal/imageage, gauge
// jobvm_image_age_days): the newest image of each image family of the
// install plan. The plan has the default images (JOBVM_IMAGE_X64,
// JOBVM_IMAGE_ARM64) and the image aliases (JOBVM_CATALOG "images"). One
// images.get call for each distinct path: a family path gives the newest
// image of the family. Public images of other projects count too (for
// example ubuntu-os-cloud).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	img "github.com/jobvm/cli/internal/image"
	"github.com/jobvm/cli/internal/imageage"
)

// ImageAgeSource implements imageage.Source.
type ImageAgeSource struct {
	API API
	F   *Facts
}

// Paths returns the distinct image paths of the install plan, sorted.
func (s *ImageAgeSource) Paths() []string {
	set := map[string]bool{}
	add := func(p string) {
		if p = img.Normalize(p); strings.HasPrefix(p, "projects/") {
			set[p] = true
		}
	}
	add(s.F.Get("JOBVM_IMAGE_X64", ""))
	add(s.F.Get("JOBVM_IMAGE_ARM64", ""))
	var cat struct {
		Images map[string]img.Def `json:"images"`
	}
	if js := s.F.Get("JOBVM_CATALOG", ""); js != "" && json.Unmarshal([]byte(js), &cat) == nil {
		for _, d := range cat.Images {
			add(d.Path)
			add(d.X64)
			add(d.Arm64)
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// familyOfPath returns F of "projects/P/global/images/family/F", else "".
func familyOfPath(p string) string {
	parts := strings.Split(p, "/")
	if len(parts) == 6 && parts[4] == "family" {
		return parts[5]
	}
	return ""
}

// Images implements imageage.Source. It returns the images that it could
// read and an error for the others.
func (s *ImageAgeSource) Images(ctx context.Context) ([]imageage.Image, error) {
	var out []imageage.Image
	var errs []error
	for _, p := range s.Paths() {
		var im image
		if err := s.API.Get(ctx, computeAPI+imagePath(p), &im); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
			continue
		}
		fam := im.Family
		if fam == "" {
			fam = familyOfPath(p)
		}
		if fam == "" {
			fam = im.Name
		}
		out = append(out, imageage.Image{Family: fam, Name: im.Name, Created: im.CreationTimestamp})
	}
	return out, errors.Join(errs...)
}
