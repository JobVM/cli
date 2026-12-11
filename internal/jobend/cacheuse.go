// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// The cache content use part of the job profile (jobprof.CacheUseOut;
// D5 of docs/research/data-instrumentation-2026-11.md, docs/ebpf.md
// "Cache content use"): for each actions/cache restore, the restored
// bytes and files, the largest top folders of the archive with their
// size, and the share of their folders in which the job read a file
// after the restore. A folder has a label, not a path: the plugin keeps
// only the names of CacheLabelNames and writes "*" for each other part.
// The parser checks each label again (a guest is not trusted) and
// clamps each number.

import (
	"slices"
	"strings"
)

// CacheLabelNames are the folder names of a label (the same list as
// jobprof.CacheLabelNames).
var CacheLabelNames = []string{
	"node_modules", ".npm", "_cacache", "_npx", ".yarn", "yarn", "berry", ".pnpm-store", "pnpm", "store", ".bun", "install",
	".cache", "cache", "caches", "pip", "pypoetry", "uv", "virtualenvs", "go-build", "go", "pkg", "mod", "download",
	".gradle", "wrapper", "dists", "modules-2", "files-2.1", "build-cache-1", "transforms-3", "jars-9", ".m2", "repository",
	".cargo", "registry", "index", "git", "db", "checkouts", "target", "debug", "release", ".rustup", "toolchains",
	".venv", "venv", ".tox", ".nox", ".mypy_cache", ".pytest_cache", ".ruff_cache",
	".next", ".nuxt", ".turbo", ".nx", ".parcel-cache", ".angular", ".vite", ".svelte-kit", "dist", "build", "out",
	".terraform", ".terraform.d", "plugin-cache", "plugins", "providers", ".ccache", "ccache", "sccache", ".sccache",
	"bazel", ".bazel", "_bazel_runner", "vendor", "bundle", ".bundle", "gems", ".gem", "ruby", ".composer", "composer",
	".nuget", "packages", ".dotnet", "tools", ".deno", "deno", ".dart_tool", ".pub-cache", ".android", "avd", "sdk",
	".konan", ".ivy2", ".sbt", ".coursier", ".stack", ".cabal", "_build", "deps", ".hex", ".mix", ".local", "share",
	"bin", "lib", "ms-playwright", "Cypress", "puppeteer", ".docker", "buildx", ".buildx-cache", "docker",
	"hostedtoolcache", "_work", "_temp", "_tool", "tmp", "var", "opt", "usr", "local", "home", "runner", "root",
}

// The limits of the cache use part.
const (
	maxCacheEnt   = 8
	maxCacheRoots = 5
	maxCacheKids  = 3
	maxCacheLabel = 128
)

// ProfileCacheDir is one folder of a restore (jobprof.CacheDir).
type ProfileCacheDir struct {
	Label string            `json:"label"`
	Bytes int64             `json:"bytes"`
	Files int64             `json:"files"`
	Dirs  int64             `json:"dirs"`
	Used  int64             `json:"used"`
	Pct   float64           `json:"pct"`
	Kids  []ProfileCacheDir `json:"kids,omitempty"`
}

// ProfileCacheRestore is one actions/cache restore (jobprof.CacheRestore).
// The parser drops the start time: the job end has the job times.
type ProfileCacheRestore struct {
	MS           int64             `json:"ms"`
	Exit         int               `json:"exit,omitempty"`
	ArchiveBytes int64             `json:"archive_bytes"`
	Bytes        int64             `json:"bytes"`
	Files        int64             `json:"files"`
	Dirs         int64             `json:"dirs"`
	Used         int64             `json:"used"`
	Pct          float64           `json:"pct"`
	Saved        bool              `json:"saved,omitempty"`
	Roots        []ProfileCacheDir `json:"roots"`
}

// ProfileCacheUse is the cache use part of the profile
// (jobprof.CacheUseOut).
type ProfileCacheUse struct {
	Restores  int64                 `json:"restores"`
	Saves     int64                 `json:"saves,omitempty"`
	MS        int64                 `json:"ms"`
	Bytes     int64                 `json:"bytes"`
	Files     int64                 `json:"files"`
	Dirs      int64                 `json:"dirs"`
	Used      int64                 `json:"used"`
	UsedPct   float64               `json:"used_pct"`
	DeadBytes int64                 `json:"dead_bytes"`
	Capped    bool                  `json:"capped,omitempty"`
	ScanCut   bool                  `json:"scan_cut,omitempty"`
	ScanMS    int64                 `json:"scan_ms"`
	Bad       int64                 `json:"bad,omitempty"`
	Ent       []ProfileCacheRestore `json:"ent,omitempty"`
	FileBytes int64                 `json:"file_bytes,omitempty"`
}

// ValidCacheLabel tells if s is a label of the plugin: "+" (the other
// folders), or "~", "ws" or "" and then parts of CacheLabelNames or "*",
// with "/..." at the end of a long label.
func ValidCacheLabel(s string) bool {
	if s == "+" || s == "/" || s == "~" || s == "ws" {
		return true
	}
	if len(s) > maxCacheLabel {
		return false
	}
	rest := s
	for _, p := range []string{"~/", "ws/", "/"} {
		if r, ok := strings.CutPrefix(s, p); ok {
			rest = r
			break
		}
	}
	if rest == s || rest == "" {
		return false
	}
	parts := strings.Split(rest, "/")
	for i, p := range parts {
		if p == "*" || slices.Contains(CacheLabelNames, p) || (p == "..." && i == len(parts)-1) {
			continue
		}
		return false
	}
	return true
}

func (d *ProfileCacheDir) clean() bool {
	if !ValidCacheLabel(d.Label) {
		return false
	}
	c := func(v int64) int64 { return max(0, min(v, int64(maxProfileCnt))) }
	d.Bytes, d.Files, d.Dirs, d.Used = c(d.Bytes), c(d.Files), c(d.Dirs), c(d.Used)
	d.Used = min(d.Used, d.Dirs)
	d.Pct = clampPct(d.Pct)
	return true
}

func (u *ProfileCacheUse) clean() {
	c := func(v int64) int64 { return max(0, min(v, int64(maxProfileCnt))) }
	u.Restores, u.Saves, u.Bad = c(u.Restores), c(u.Saves), c(u.Bad)
	u.MS, u.ScanMS = clampBig(u.MS), clampMS(u.ScanMS)
	u.Bytes, u.Files, u.Dirs, u.Used = c(u.Bytes), c(u.Files), c(u.Dirs), c(u.Used)
	u.Used = min(u.Used, u.Dirs)
	u.DeadBytes = min(c(u.DeadBytes), u.Bytes)
	u.UsedPct = clampPct(u.UsedPct)
	u.FileBytes = c(u.FileBytes)
	ent := []ProfileCacheRestore{}
	for _, e := range u.Ent {
		if len(ent) >= maxCacheEnt {
			break
		}
		e.MS, e.Exit = clampMS(e.MS), max(0, min(e.Exit, 255))
		e.ArchiveBytes, e.Bytes, e.Files, e.Dirs, e.Used = c(e.ArchiveBytes), c(e.Bytes), c(e.Files), c(e.Dirs), c(e.Used)
		e.Used = min(e.Used, e.Dirs)
		e.Pct = clampPct(e.Pct)
		roots := []ProfileCacheDir{}
		for _, d := range e.Roots {
			if len(roots) >= maxCacheRoots || !d.clean() {
				continue
			}
			var kids []ProfileCacheDir
			for _, k := range d.Kids {
				if len(kids) < maxCacheKids && k.clean() {
					k.Kids = nil
					kids = append(kids, k)
				}
			}
			d.Kids = kids
			roots = append(roots, d)
		}
		e.Roots = roots
		ent = append(ent, e)
	}
	u.Ent = nil
	if len(ent) > 0 {
		u.Ent = ent
	}
}

// DeadRoot is the largest top folder of a restore with no used folder
// (the rule cache_dead_weight), or the largest child of a used top
// folder with no used folder. ok is false when there is none.
func (e ProfileCacheRestore) DeadRoot() (d ProfileCacheDir, ok bool) {
	for _, r := range e.Roots {
		if r.Dirs > 0 && r.Used == 0 && r.Bytes > d.Bytes {
			d, ok = r, true
		}
		for _, k := range r.Kids {
			if k.Dirs > 0 && k.Used == 0 && k.Bytes > d.Bytes {
				d, ok = k, true
			}
		}
	}
	d.Kids = nil
	return d, ok
}
