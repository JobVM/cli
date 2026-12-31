// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package imageage tracks the age of the runner images of the install
// (images/README.md, "Image freshness and drift"). The janitor calls
// Tracker.Tick. At most once per Interval, the tracker reads the creation
// time of the newest image of each image family of the install plan (the
// default images and the image aliases). The gauge
// jobvm_image_age_days{family} reads Lines.
//
// An old image misses security updates and new tool versions. The alert
// "runner image is old" (terraform/slo.tf) fires at alerts.image_age_days.
package imageage

import (
	"context"
	"sort"
	"sync"
	"time"
)

// DefaultInterval is the time between two reads of the image facts. An
// image build takes hours, so a read every 6 hours is enough for a gauge
// in days.
const DefaultInterval = 6 * time.Hour

// Image is the newest image of one family.
type Image struct {
	// Family is the image family (the label of the gauge). An image with
	// no family has its name here.
	Family  string
	Name    string
	Created time.Time
}

// Source reads the newest image of each family of the install plan.
// It can return images and an error: the images that it could read.
type Source interface {
	Images(ctx context.Context) ([]Image, error)
}

// Line is one family with the age of its newest image.
type Line struct {
	Family  string
	Image   string
	AgeDays float64
	// RebuildNeeded: GitHub refused a runner version after the newest
	// image of the family was made (NoteRunnerDeprecated). The image
	// needs a build with a newer runner.
	RebuildNeeded bool
}

// Tracker keeps the image facts of the last read.
type Tracker struct {
	Source   Source
	Interval time.Duration // 0: DefaultInterval
	Now      func() time.Time

	mu         sync.Mutex
	images     []Image
	read       time.Time
	gen        uint64
	deprecated time.Time // the last runner version refusal
}

// NoteRunnerDeprecated records that GitHub refused a runner version at
// time at (the runner exit code 7, server/lifecycle.go). Each family
// whose newest image is older than the last refusal gets RebuildNeeded.
// The next Tick reads the images again, before the interval.
func (t *Tracker) NoteRunnerDeprecated(at time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if at.After(t.deprecated) {
		t.deprecated = at
		t.read = time.Time{}
		t.gen++
	}
}

func (t *Tracker) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tracker) interval() time.Duration {
	if t.Interval > 0 {
		return t.Interval
	}
	return DefaultInterval
}

// Tick reads the image facts when the last read is older than Interval.
// On an error it keeps the images that it could read; a family that it
// could not read keeps its old value. The next try is at the next
// Interval.
func (t *Tracker) Tick(ctx context.Context) error {
	if t == nil || t.Source == nil {
		return nil
	}
	now := t.now()
	t.mu.Lock()
	due := t.read.IsZero() || now.Sub(t.read) >= t.interval()
	var gen uint64
	if due {
		t.read = now
		t.gen++
		gen = t.gen
	}
	t.mu.Unlock()
	if !due {
		return nil
	}
	imgs, err := t.Source.Images(ctx)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.gen != gen {
		// A newer Tick or NoteRunnerDeprecated invalidated this read.
		return err
	}
	merged := map[string]Image{}
	for _, im := range imgs {
		if im.Family == "" || im.Created.IsZero() {
			continue
		}
		// One family: the newest image (the image that a launch gets).
		if cur, ok := merged[im.Family]; !ok || im.Created.After(cur.Created) {
			merged[im.Family] = im
		}
	}
	if err != nil {
		// A family that this read could not get keeps its old value.
		for _, im := range t.images {
			if _, ok := merged[im.Family]; !ok {
				merged[im.Family] = im
			}
		}
	}
	t.images = t.images[:0]
	for _, im := range merged {
		t.images = append(t.images, im)
	}
	sort.Slice(t.images, func(i, j int) bool { return t.images[i].Family < t.images[j].Family })
	return err
}

// Lines returns the age of the newest image of each family now.
func (t *Tracker) Lines() []Line {
	if t == nil {
		return nil
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Line, 0, len(t.images))
	for _, im := range t.images {
		out = append(out, Line{Family: im.Family, Image: im.Name, AgeDays: max(now.Sub(im.Created).Hours()/24, 0),
			RebuildNeeded: !t.deprecated.IsZero() && im.Created.Before(t.deprecated)})
	}
	return out
}
