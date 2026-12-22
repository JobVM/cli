// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package docsurl

import (
	"strings"
	"testing"
)

func TestURL(t *testing.T) {
	for in, want := range map[string]string{
		"docs/cache.md":                 "https://jobvm.dev/docs/cache",
		"docs/ai/gcp.md":                "https://jobvm.dev/docs/ai/gcp",
		"docs/ai/README.md":             "https://jobvm.dev/docs/ai/",
		"docs/ai/claude-skill/SKILL.md": "https://jobvm.dev/docs/ai/claude-skill",
		"docs/github-apps.md":           "https://jobvm.dev/docs/github-apps",
		"docs/migrate/labels.md":        "https://jobvm.dev/docs/migrate/labels",
		"docs/quotas.md#first-run":      "https://jobvm.dev/docs/quotas#first-run",
		"docs/rightsizing.md":           "docs/rightsizing.md", // not a page of the site
		"docs/research/study4.md":       "docs/research/study4.md",
		"docs/design/zz-example.md":     "docs/design/zz-example.md",
		"docs/ai/claude-skill/x.md":     "docs/ai/claude-skill/x.md",
		"README.md":                     "README.md", // a page, but not in docs/
		"docs/.md":                      "docs/.md",
		"cache.md":                      "cache.md",
	} {
		if got := URL(in); got != want {
			t.Errorf("URL(%q) = %q, want %q", in, got, want)
		}
		if Public(in) != (URL(in) != in) {
			t.Errorf("Public(%q) = %v, URL %q", in, Public(in), URL(in))
		}
	}
}

func TestSrc(t *testing.T) {
	for in, want := range map[string]string{
		"cache":           "docs/cache.md",
		"ai/":             "docs/ai/README.md",
		"ai":              "",
		"ai/claude-skill": "docs/ai/claude-skill/SKILL.md",
		"install":         "", // README.md is not in docs/
		"rightsizing":     "",
	} {
		if got := Src(in); got != want {
			t.Errorf("Src(%q) = %q, want %q", in, got, want)
		}
	}
	for _, p := range Pages {
		u := URL(p.Src)
		if u != p.Src && Src(strings.TrimPrefix(u, Base)) != p.Src {
			t.Errorf("Src(URL(%q)) = %q", p.Src, Src(strings.TrimPrefix(u, Base)))
		}
	}
}

func TestLinks(t *testing.T) {
	in := "See docs/telemetry.md and docs/egress.md, \"Private jobs\"; not docs/rightsizing.md or ../../../docs/knobs.md."
	want := "See https://jobvm.dev/docs/telemetry and https://jobvm.dev/docs/egress, \"Private jobs\"; not docs/rightsizing.md or ../../../docs/knobs.md."
	if got := Links(in); got != want {
		t.Errorf("Links:\n got %q\nwant %q", got, want)
	}
}

// TestInternalNeverPublic: a page in an internal folder gets no URL, also
// when Pages names it.
func TestInternalNeverPublic(t *testing.T) {
	saved := Pages
	defer func() { Pages = saved }()
	for _, f := range Internal {
		Pages = append(append([]Page(nil), saved...), Page{"docs/" + f + "/x.md", f + "/x"})
		if _, ok := pagePaths()["docs/"+f+"/x.md"]; ok {
			t.Errorf("docs/%s/x.md gets a URL", f)
		}
	}
	for _, p := range saved {
		if internal(p.Src) {
			t.Errorf("Pages names %s, a page in an internal folder", p.Src)
		}
	}
}
