// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package migrate

// The migration plan: the engine of `jobvm migrate`. It takes workflow
// files as bytes and returns a patch for each file and a summary. It
// reads no file, makes no network call and writes nothing. The CLI uses
// it with LocalDir now. A later console page and the PR-writing GitHub
// App use the same plan with another WorkflowReader and a PROpener
// (pr.go).

import (
	"context"
	"sort"
)

// File is one workflow file: its path in the repository (for example
// ".github/workflows/ci.yml") and its text.
type File struct {
	Path string
	Data []byte
}

// WorkflowReader gives the workflow files of one repository. LocalDir
// reads a local checkout. A reader through the GitHub App (contents:
// read) can come later.
type WorkflowReader interface {
	Workflows(ctx context.Context) ([]File, error)
}

// Plan is the result of the rewrite of the workflow files of one
// repository.
type Plan struct {
	Files   []FileResult // one patch for each file, in the order of the input
	Summary Summary
}

// Summary tells what the plan found and changed.
type Summary struct {
	Files        int `json:"files"`
	FilesChanged int `json:"files_changed"`
	Changes      int `json:"changes"`
	NotMapped    int `json:"not_mapped"`
	// LabelsFound counts each runs-on value that the rewrite saw (mapped
	// and not mapped).
	LabelsFound map[string]int `json:"labels_found"`
	// Mappings are the rewrites, one for each old and new value pair.
	Mappings []Mapping `json:"mappings"`
	// Sizes counts the new JobVM labels (the sizes after the migration).
	Sizes map[string]int `json:"sizes"`
	// BySource counts the changes of each source (github, runson, ...).
	BySource map[string]int `json:"by_source"`
	// Warnings are the notes of the changes and the reasons of the values
	// that are not mapped, each one time.
	Warnings []string `json:"warnings"`
}

// Mapping is one old and new runs-on value pair of a plan.
type Mapping struct {
	Old    string `json:"old"`
	New    string `json:"new"`
	Source string `json:"source"`
	Count  int    `json:"count"`
}

// NewPlan rewrites each file and makes the summary.
func NewPlan(files []File, o Options) Plan {
	p := Plan{Summary: Summary{LabelsFound: map[string]int{}, Sizes: map[string]int{}, BySource: map[string]int{},
		Mappings: []Mapping{}, Warnings: []string{}}}
	maps := map[[3]string]int{}
	warned := map[string]bool{}
	warn := func(w string) {
		if w != "" && !warned[w] {
			warned[w] = true
			p.Summary.Warnings = append(p.Summary.Warnings, w)
		}
	}
	for _, f := range files {
		r := Rewrite(f.Path, f.Data, o)
		p.Files = append(p.Files, r)
		p.Summary.Files++
		if r.Changed() {
			p.Summary.FilesChanged++
		}
		for _, c := range r.Changes {
			p.Summary.Changes++
			p.Summary.LabelsFound[c.Old]++
			p.Summary.Sizes[c.New]++
			p.Summary.BySource[c.Source]++
			maps[[3]string{c.Old, c.New, c.Source}]++
			if c.Note != "" {
				warn(c.Old + " -> " + c.New + ": " + c.Note)
			}
		}
		for _, s := range r.Skips {
			p.Summary.NotMapped++
			p.Summary.LabelsFound[s.Value]++
			warn("not mapped: " + s.Value + ": " + s.Reason)
		}
	}
	for k, n := range maps {
		p.Summary.Mappings = append(p.Summary.Mappings, Mapping{Old: k[0], New: k[1], Source: k[2], Count: n})
	}
	sort.Slice(p.Summary.Mappings, func(i, j int) bool {
		a, b := p.Summary.Mappings[i], p.Summary.Mappings[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Old+"\x00"+a.New < b.Old+"\x00"+b.New
	})
	return p
}

// Changes returns the changes of all files.
func (p Plan) Changes() []Change {
	out := []Change{}
	for _, r := range p.Files {
		out = append(out, r.Changes...)
	}
	return out
}

// Skips returns the values of all files that the rewrite did not map.
func (p Plan) Skips() []Skip {
	out := []Skip{}
	for _, r := range p.Files {
		out = append(out, r.Skips...)
	}
	return out
}
