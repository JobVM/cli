// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package docsurl gives the public URL of a docs page (setup review C3).
// A user with a release binary has no docs/ folder, so a message names
// the page on the site, not the path in the source repository.
//
// The site publishes some pages of docs/ only. The list of these pages
// is PAGES in scripts/sync-docs.mjs of the site repository; the sync
// copies only these files. Pages below is a copy of that list. The
// operator did not decide the final list yet (an open
// decision), but these pages are on the
// preview site. TestPagesMatchSite compares Pages with
// scripts/check-public-docs.sh of this repository, and with
// sync-docs.mjs when a site checkout is in $JOBVM_SITE (or
// ../jobvm-site). When the site list changes, change Pages too.
//
// The internal folders (design/, research/, business/, drafts/,
// outreach/, plans/, policies/) are never public: a page in them gets
// no URL, also when a list names it. For another page that is not public,
// Covers names the public page of the same topic. With no such page, a
// message uses plain words: URL keeps the source path, and Links removes
// a remark in parentheses that names only this page.
package docsurl

import (
	"regexp"
	"strings"
)

// Base is the URL of the docs site. It is the only place of this URL.
const Base = "https://jobvm.dev/docs/"

// Page is one page of the site: the source file in this repository and
// the page path under Base.
type Page struct {
	Src  string // for example "docs/ai/gcp.md"
	Slug string // for example "ai/gcp"
}

// Pages holds the pages of PAGES in sync-docs.mjs of the site, in the
// same order. Keep the two lists the same.
var Pages = []Page{
	{"README.md", "install"},
	{"docs/golden-setup.md", "golden-setup"},
	{"docs/troubleshooting.md", "troubleshooting"},
	{"docs/labels.md", "labels"},
	{"docs/cli.md", "cli"},
	{"docs/doctor-checks.md", "doctor-checks"},
	{"docs/knobs.md", "knobs"},
	{"docs/architecture.md", "architecture"},
	{"docs/ai/README.md", "ai"},
	{"docs/ai/gcp.md", "ai/gcp"},
	{"docs/ai/homelab.md", "ai/homelab"},
	{"docs/ai/aws.md", "ai/aws"},
	{"docs/ai/claude-skill/SKILL.md", "ai/claude-skill"},
	{"docs/quotas.md", "quotas"},
	{"docs/egress.md", "egress"},
	{"docs/start-time.md", "start-time"},
	{"docs/multi-region.md", "multi-region"},
	{"docs/runner-lifecycle.md", "runner-lifecycle"},
	{"docs/spot-notice.md", "spot-notice"},
	{"docs/capacity-advice.md", "capacity-advice"},
	{"docs/github-apps.md", "github-apps"},
	{"docs/cloud-access.md", "cloud-access"},
	{"docs/several-installs.md", "several-installs"},
	{"docs/upgrade.md", "upgrade"},
	{"docs/uninstall.md", "uninstall"},
	{"docs/homelab.md", "homelab"},
	{"docs/cost.md", "cost"},
	{"docs/spend-controls.md", "spend-controls"},
	{"docs/usage-metering.md", "usage-metering"},
	{"docs/cost-reporting.md", "cost-reporting"},
	{"docs/optimize.md", "optimize"},
	{"docs/optimize-example.md", "optimize-example"},
	{"docs/telemetry-cost.md", "telemetry-cost"},
	{"docs/cache.md", "cache"},
	{"docs/docker-cache.md", "docker-cache"},
	{"docs/build-caches.md", "build-caches"},
	{"docs/sticky-disks.md", "sticky-disks"},
	{"docs/observability.md", "observability"},
	{"docs/events.md", "events"},
	{"docs/ebpf.md", "ebpf"},
	{"docs/job-summary.md", "job-summary"},
	{"docs/otelcol.md", "otelcol"},
	{"docs/migrate/runson.md", "migrate/runson"},
	{"docs/migrate/buildjet.md", "migrate/buildjet"},
	{"docs/migrate/cirrus.md", "migrate/cirrus"},
	{"docs/migrate/gcrunner.md", "migrate/gcrunner"},
	{"docs/migrate/labels.md", "migrate/labels"},
	{"docs/license.md", "license"},
	{"docs/telemetry.md", "telemetry"},
	{"docs/support-data.md", "support-data"},
	{"docs/security.md", "security"},
	{"docs/cmek.md", "cmek"},
}

// Covers maps a page that is not public to the public page that covers its
// topic: the URL path under Base. It is a copy of the rules for docs/ in
// scripts/public-link-rules.txt (TestCoversMatchRules).
var Covers = map[string]string{
	"docs/warm-pool.md":       "architecture#fleets-presets-pull-intake-warm-pools",
	"docs/scale-sets.md":      "architecture#fleets-presets-pull-intake-warm-pools",
	"docs/worker-pools.md":    "architecture#worker-pools",
	"docs/repo-config.md":     "golden-setup#9-repository-config",
	"docs/registries.md":      "golden-setup#7-caches",
	"docs/package-mirrors.md": "golden-setup#7-caches",
	"docs/git-cache.md":       "golden-setup#7-caches",
	"docs/cache-health.md":    "cache",
	"docs/rightsizing.md":     "optimize#rules",
	"docs/prices.md":          "cost#unit-prices-of-the-default-families-us-central1",
	"docs/prices-update.md":   "cost#price-sources",
	"docs/runson-compat.md":   "migrate/runson#label-mapping",
}

// Internal holds the folders of docs/ that are never public.
var Internal = []string{"design", "research", "business", "drafts", "outreach", "plans", "policies"}

// bySrc maps a docs path to its URL path under Base. A slug that is the
// folder of other pages ("ai") ends with "/" ("ai/"), so that a relative
// link on the page resolves in the folder.
var bySrc = pagePaths()

// pagePaths builds bySrc from Pages.
func pagePaths() map[string]string {
	m := map[string]string{}
	for _, p := range Pages {
		if !strings.HasPrefix(p.Src, "docs/") || internal(p.Src) {
			continue // only docs/ pages get a URL here
		}
		path := p.Slug
		for _, q := range Pages {
			if strings.HasPrefix(q.Slug, p.Slug+"/") {
				path += "/"
				break
			}
		}
		m[p.Src] = path
	}
	return m
}

// internal reports whether a docs path is in an internal folder.
func internal(path string) bool {
	for _, f := range Internal {
		if strings.HasPrefix(path, "docs/"+f+"/") {
			return true
		}
	}
	return false
}

// name returns the URL path of a public docs path ("docs/cache.md" gives
// "cache"), or "" when the path is not a public page.
func name(path string) string {
	return bySrc[path]
}

// Src returns the docs path of a URL path under Base ("ai/gcp" gives
// "docs/ai/gcp.md"), or "" when no public page has that URL path.
func Src(urlPath string) string {
	for src, p := range bySrc {
		if p == urlPath {
			return src
		}
	}
	return ""
}

// Public reports whether the docs path (for example "docs/cache.md") is a
// public page of the site.
func Public(path string) bool {
	page, _, _ := strings.Cut(path, "#")
	return name(page) != ""
}

// URL returns the public URL of a docs path: "docs/cache.md" gives
// "https://jobvm.dev/docs/cache", and "docs/ai/gcp.md#step-3" gives
// "https://jobvm.dev/docs/ai/gcp#step-3". For a page that is not public,
// URL returns the URL of the page in Covers (without the fragment of
// path), or the path unchanged.
func URL(path string) string {
	page, frag, hasFrag := strings.Cut(path, "#")
	n := name(page)
	if n == "" {
		if c := Covers[page]; c != "" {
			return Base + c
		}
		return path
	}
	if hasFrag {
		return Base + n + "#" + frag
	}
	return Base + n
}

var docPath = regexp.MustCompile(`\bdocs/[A-Za-z0-9_./-]+\.md(#[A-Za-z0-9_-]+)?`)

// docRemark is a remark in parentheses that starts with a docs path.
var docRemark = regexp.MustCompile(` \((docs/[A-Za-z0-9_./-]+\.md)(#[A-Za-z0-9_-]+)?(, [^()]*)?\)`)

// Links replaces each public docs path in a text with its URL. Use it
// for a text from another source, for example a Terraform variable
// description. In a message of the code, use URL.
// A path that follows a "/" or a "." (a path in another folder) stays.
// Links removes a remark that has only the path, with or without a section,
// of a page that has no URL: the reader cannot open it.
func Links(text string) string {
	text = docRemark.ReplaceAllStringFunc(text, func(m string) string {
		if p := docRemark.FindStringSubmatch(m)[1]; URL(p) == p && !docPath.MatchString(docRemark.FindStringSubmatch(m)[3]) {
			return ""
		}
		return m
	})
	var b strings.Builder
	last := 0
	for _, m := range docPath.FindAllStringIndex(text, -1) {
		if m[0] > 0 && strings.ContainsRune("/.", rune(text[m[0]-1])) {
			continue
		}
		b.WriteString(text[last:m[0]])
		b.WriteString(URL(text[m[0]:m[1]]))
		last = m[1]
	}
	b.WriteString(text[last:])
	return b.String()
}
