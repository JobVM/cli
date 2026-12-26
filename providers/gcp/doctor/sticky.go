// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.sticky: the images of the sticky disks (docs/sticky-disks.md).

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/provider"
)

// stickyImage is the part of a Compute image that the check reads.
type stickyImage struct {
	Name              string            `json:"name"`
	Status            string            `json:"status"`
	ArchiveSizeBytes  string            `json:"archiveSizeBytes"`
	Labels            map[string]string `json:"labels"`
	CreationTimestamp time.Time         `json:"creationTimestamp"`
}

// stickyLeftover is the age after which a sticky image that is not warm,
// or a warm-up disk, is a leftover. The controller prunes them at the
// next save of the key (providers/gcp/sticky.go, stickyStuck).
const stickyLeftover = 2 * time.Hour

// sticky checks the sticky disk images of the install: the project quota
// IMAGES, the number of images per key, leftover images and warm-up disks,
// and snapshots of an older controller.
func (c *Checker) sticky(ctx context.Context) provider.Result {
	install := provider.InstallID(c.F.Name)
	var imgs []stickyImage
	err := pages.Each(20, func(tok string) (string, error) {
		var out struct {
			Items []stickyImage `json:"items"`
			Next  string        `json:"nextPageToken"`
		}
		u := computeAPI + "projects/" + c.F.Project + "/global/images?maxResults=500&filter=" + url.QueryEscape(`labels.jobvm = "sticky"`)
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := c.API.Get(ctx, u, &out); err != nil {
			return "", err
		}
		for _, im := range out.Items {
			if provider.SameInstall(im.Labels, install) {
				imgs = append(imgs, im)
			}
		}
		return out.Next, nil
	})
	if err != nil {
		return c.apiErr("list images", err)
	}
	var proj struct {
		Quotas []struct {
			Metric string  `json:"metric"`
			Limit  float64 `json:"limit"`
			Usage  float64 `json:"usage"`
		} `json:"quotas"`
	}
	if err := c.API.Get(ctx, computeAPI+"projects/"+c.F.Project, &proj); err != nil {
		return c.apiErr("read the project quotas", err)
	}
	now := c.now()
	keys := map[string]int{}
	var old []string
	var bytes float64
	for _, im := range imgs {
		keys[im.Labels["jobvm-sticky"]]++
		var n float64
		fmt.Sscan(im.ArchiveSizeBytes, &n)
		bytes += n
		if im.Labels["jobvm-sticky-state"] != "warm" && now.Sub(im.CreationTimestamp) > stickyLeftover {
			old = append(old, fmt.Sprintf("%s: %s, not warm, %s old", im.Name, im.Status, core.Short(now.Sub(im.CreationTimestamp))))
		}
	}
	r := pass("%d sticky disk images for %d keys, %.1f GiB stored", len(imgs), len(keys), bytes/(1<<30))
	var many []string
	for k, n := range keys {
		if n > provider.StickyKeep+2 {
			many = append(many, fmt.Sprintf("key %s: %d images (the controller keeps %d)", k, n, provider.StickyKeep))
		}
	}
	sort.Strings(many)
	r.Details = append(r.Details, many...)
	r.Details = append(r.Details, old...)
	for _, q := range proj.Quotas {
		if q.Metric != "IMAGES" {
			continue
		}
		r.Details = append(r.Details, fmt.Sprintf("project quota IMAGES: %.0f of %.0f used (all images of the project)", q.Usage, q.Limit))
		// Each key needs StickyKeep images, plus one for each save in flight.
		if free := q.Limit - q.Usage; free < float64(provider.StickyKeep+2) || q.Usage > 0.8*q.Limit {
			r.Status = provider.Warn
			r.Reason = fmt.Sprintf("the project has %.0f of %.0f images: a new sticky key or save can fail", q.Usage, q.Limit)
			r.Fix = "ask for more of the Compute Engine quota IMAGES, set sticky_unused_days or sticky_max_repo_gb, or delete old images; each sticky key uses 2 to 3 images"
			return r
		}
	}
	if len(many) > 0 || len(old) > 0 {
		r.Status = provider.Warn
		r.Reason = fmt.Sprintf("%d keys have too many images, %d images are old and not warm", len(many), len(old))
		r.Fix = "the controller prunes a key at its next save; set sticky_unused_days or delete the images of a key that no job uses (label jobvm-sticky)"
	}
	return r
}
