// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package migrate

// The local checkout adapter: it reads the workflow files from a folder
// and writes the new text back. It is the only file of the package that
// touches the disk. The rewrite engine (Rewrite, NewPlan) works on bytes.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// LocalDir reads the workflow files of a local checkout:
// Dir/.github/workflows/*.yml and *.yaml.
type LocalDir struct {
	Dir string
}

var _ WorkflowReader = LocalDir{}

// Workflows implements WorkflowReader. File.Path is the path relative to
// Dir, with "/" between the parts.
func (l LocalDir) Workflows(_ context.Context) ([]File, error) {
	wf := filepath.Join(l.Dir, ".github", "workflows")
	st, err := os.Stat(wf)
	if err != nil {
		return nil, fmt.Errorf("migrate: no workflow folder: %w", err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("migrate: %s is not a folder", wf)
	}
	var names []string
	for _, pat := range []string{"*.yml", "*.yaml"} {
		m, err := filepath.Glob(filepath.Join(wf, pat))
		if err != nil {
			return nil, err
		}
		names = append(names, m...)
	}
	sort.Strings(names)
	var out []File
	for _, f := range names {
		fi, err := os.Stat(f)
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(l.Dir, f)
		if err != nil {
			rel = f
		}
		out = append(out, File{Path: filepath.ToSlash(rel), Data: data})
	}
	return out, nil
}

// Scan reads the workflow files of the checkout in dir and rewrites each
// file. FileResult.Path is the path on disk.
func Scan(dir string, o Options) ([]FileResult, error) {
	files, err := LocalDir{Dir: dir}.Workflows(context.Background())
	if err != nil {
		return nil, err
	}
	p := NewPlan(files, o)
	for i := range p.Files {
		p.Files[i].Path = filepath.Join(dir, filepath.FromSlash(p.Files[i].Rel))
	}
	return p.Files, nil
}

// WriteFiles writes the new text of each changed file in place, at
// FileResult.Path. It keeps the file mode.
func WriteFiles(rs []FileResult) error {
	var errs []error
	for _, r := range rs {
		if !r.Changed() {
			continue
		}
		fi, err := os.Stat(r.Path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		tmp := r.Path + ".jobvm-migrate.tmp"
		if err := os.WriteFile(tmp, r.New, fi.Mode().Perm()); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.Chmod(tmp, fi.Mode().Perm()); err != nil {
			os.Remove(tmp)
			errs = append(errs, err)
			continue
		}
		if err := os.Rename(tmp, r.Path); err != nil {
			os.Remove(tmp)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
