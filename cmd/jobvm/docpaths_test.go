// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// TestNamedDocsExist (setup review C3, R-SU-2): each docs/... page that
// the code names must exist. The CLI, the doctor checks, the optimizer
// findings and the Terraform variable descriptions give such paths to
// the user. Before this test, a finding named docs/labels.md, which did
// not exist. The test also checks the public URLs of the docs pages
// (internal/docsurl): each URL maps to a file and to a public page, and
// a message of the controller names a public page by its URL.

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/docsurl"
)

// docPath finds a docs page path in a text. The optional prefix names a
// page of another repository; such a path is not checked.
var docPath = regexp.MustCompile(`(jobvm-licensing )?\bdocs/[A-Za-z0-9_./-]+\.md`)

func TestNamedDocsExist(t *testing.T) {
	needSourceRepo(t)
	const root = "../../.."
	// The trees and the file kinds that ship to a user. Test files are
	// not in the list: their paths are test data.
	trees := map[string][]string{
		"controller": {".go", ".sh", ".ps1"},
		"cache":      {".go", ".sh"},
		"otelcol":    {".go"},
		"terraform":  {".tf"},
	}
	missing := map[string][]string{}
	n := 0
	for tree, exts := range trees {
		err := filepath.WalkDir(filepath.Join(root, tree), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if name := d.Name(); name == "testdata" || name == ".terraform" || name == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(p, "_test.go") || !hasExt(p, exts) {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for line := range strings.Lines(string(b)) {
				// A path has no line break. The regular expression is
				// slow with -race, and few lines have a path.
				if !strings.Contains(line, "docs/") {
					continue
				}
				for _, m := range docPath.FindAllStringSubmatch(line, -1) {
					if m[1] != "" {
						continue
					}
					page := m[0]
					n++
					if _, err := os.Stat(filepath.Join(root, page)); err != nil {
						rel, _ := filepath.Rel(root, p)
						missing[page] = append(missing[page], rel)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if n < 50 {
		t.Fatalf("only %d docs paths found; the scan is broken", n)
	}
	pages := make([]string, 0, len(missing))
	for p := range missing {
		pages = append(pages, p)
	}
	sort.Strings(pages)
	for _, p := range pages {
		t.Errorf("%s does not exist; named in %s", p, strings.Join(uniq(missing[p]), ", "))
	}

	// Each public URL in the code maps to a file and to a public page.
	urls := 0
	for tree, exts := range trees {
		err := filepath.WalkDir(filepath.Join(root, tree), func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() && d.Name() == "docsurl" {
				return filepath.SkipDir // the package that makes the URLs
			}
			if err != nil || d.IsDir() || strings.HasSuffix(p, "_test.go") || !hasExt(p, exts) {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, u := range docURL.FindAllString(string(b), -1) {
				urls++
				checkDocURL(t, root, u, p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// The export of docs/ai/ (scripts/cli-release/docs-links.txt) uses
	// the same URLs as the code.
	f, err := os.Open(filepath.Join(root, "scripts/cli-release/docs-links.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	links := 0
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		links++
		if got := docsurl.URL(fields[0]); got != fields[1] {
			t.Errorf("docs-links.txt: %s is %s, docsurl.URL gives %s", fields[0], fields[1], got)
		}
		checkDocURL(t, root, fields[1], "docs-links.txt")
	}
	if links == 0 {
		t.Error("docs-links.txt: no links; the parse is broken")
	}
	urls += checkDocCalls(t, root)
	if urls < 30 {
		t.Fatalf("only %d docs URLs found; the scan is broken", urls)
	}
}

// docURL finds a URL of the docs site in a text.
var docURL = regexp.MustCompile(regexp.QuoteMeta(docsurl.Base) + `[A-Za-z0-9_./#-]*`)

// checkDocURL checks that u maps to a file of docs/ and to a public page.
func checkDocURL(t *testing.T, root, u, where string) {
	t.Helper()
	page, _, _ := strings.Cut(strings.TrimPrefix(u, docsurl.Base), "#")
	page = strings.TrimRight(page, ".")
	path := docsurl.Src(page)
	if path == "" {
		t.Errorf("%s (in %s): no public page has this URL", u, where)
		return
	}
	if !docsurl.Public(path) {
		t.Errorf("%s (in %s): %s is not a public page", u, where, path)
	}
	if docsurl.URL(path) != docsurl.Base+page {
		t.Errorf("%s (in %s): %s gives the URL %s", u, where, path, docsurl.URL(path))
	}
	if _, err := os.Stat(filepath.Join(root, path)); err != nil {
		t.Errorf("%s (in %s): %s does not exist", u, where, path)
	}
}

// checkDocCalls parses the Go files of the controller. The argument of
// each docsurl.URL call must be a public page that exists. A string
// literal that names a public page outside a docsurl.URL or
// docsurl.Links call is an error: the user gets a source path, not the
// URL. A string literal that names a page that is not public is an error
// too: the user cannot open it. In docsurl.Links, it can name a page that
// docsurl.Covers or the removal of a remark handles.
// It returns the count of docsurl.URL and docsurl.Links calls.
func checkDocCalls(t *testing.T, root string) int {
	t.Helper()
	public := regexp.MustCompile(`(^|[^/.\w])(docs/[A-Za-z0-9_./-]+\.md)`)
	n := 0
	err := filepath.WalkDir(filepath.Join(root, "controller"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "docsurl" {
				return filepath.SkipDir
			}
			return nil
		}
		// knobs_gen.go holds the Terraform descriptions; knobLines
		// gives them to the user through docsurl.Links.
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || d.Name() == "knobs_gen.go" {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		var stack []ast.Node
		tags := map[*ast.BasicLit]bool{}
		inDocsurl := func() bool {
			for _, a := range stack {
				if c, ok := a.(*ast.CallExpr); ok {
					if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
						if x, ok := sel.X.(*ast.Ident); ok && x.Name == "docsurl" {
							return true
						}
					}
				}
			}
			return false
		}
		ast.Inspect(f, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return false
			}
			stack = append(stack, node)
			// A struct tag is not a message. The code that reads a doc
			// tag gives it to docsurl.Links (repoconfig: the schema).
			if fd, ok := node.(*ast.Field); ok && fd.Tag != nil {
				tags[fd.Tag] = true
			}
			if c, ok := node.(*ast.CallExpr); ok {
				if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok && x.Name == "docsurl" && sel.Sel.Name == "Links" {
						n++
					}
					if x, ok := sel.X.(*ast.Ident); ok && x.Name == "docsurl" && sel.Sel.Name == "URL" && len(c.Args) == 1 {
						lit, ok := c.Args[0].(*ast.BasicLit)
						if !ok {
							t.Errorf("%s: docsurl.URL wants a string literal", fset.Position(c.Pos()))
							return true
						}
						v, _ := strconv.Unquote(lit.Value)
						n++
						checkDocURL(t, root, docsurl.URL(v), fset.Position(c.Pos()).String())
					}
				}
			}
			if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING && inDocsurl() {
				if v, err := strconv.Unquote(lit.Value); err == nil {
					for _, m := range public.FindAllStringSubmatch(docsurl.Links(v), -1) {
						t.Errorf("%s: %s is not a public page, and docsurl.Links keeps its path", fset.Position(lit.Pos()), m[2])
					}
				}
			}
			if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING && !inDocsurl() && !tags[lit] {
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				for _, m := range public.FindAllStringSubmatch(v, -1) {
					// The source file of the --changelog flag, not a page.
					if !docsurl.Public(m[2]) && m[2] != "docs/release-notes.md" {
						t.Errorf("%s: %s is not a public page; use docsurl.Links, or plain words", fset.Position(lit.Pos()), m[2])
					}
				}
				for _, m := range public.FindAllStringSubmatch(v, -1) {
					if docsurl.Public(m[2]) {
						t.Errorf("%s: %s is a public page; use docsurl.URL or docsurl.Links", fset.Position(lit.Pos()), m[2])
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func hasExt(p string, exts []string) bool {
	for _, e := range exts {
		if strings.HasSuffix(p, e) {
			return true
		}
	}
	return false
}

func uniq(s []string) []string {
	sort.Strings(s)
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}
