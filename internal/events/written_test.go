// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestEachEventIsWritten checks the event names of the code against
// Catalog (and thus against the table of docs/events.md, see
// TestDocsMatchCatalog):
//   - each Name constant of this package is in Catalog;
//   - each name in Catalog has a write in the controller code.
//
// A write is a use of the constant outside this package and outside a
// test, that is not a case of a switch, a comparison or a map key. Such
// uses only read events (the console, the optimizer).
func TestEachEventIsWritten(t *testing.T) {
	needSourceRepo(t)
	fset := token.NewFileSet()
	cat, err := parser.ParseFile(fset, "catalog.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	consts := map[string]Name{} // the constant identifier: its value
	for _, d := range cat.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, sp := range g.Specs {
			vs := sp.(*ast.ValueSpec)
			if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "Name" {
				continue
			}
			for i, n := range vs.Names {
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("constant %s: not a string", n.Name)
				}
				consts[n.Name] = Name(strings.Trim(lit.Value, `"`))
			}
		}
	}
	if len(consts) == 0 {
		t.Fatal("no Name constants in catalog.go")
	}
	for id, n := range consts {
		if !Known(string(n)) {
			t.Errorf("the constant %s (%s) is not in Catalog", id, n)
		}
	}

	written := map[Name]bool{}
	root := "../.."
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == "." || filepath.Base(p) == "events" && filepath.Base(filepath.Dir(p)) == "internal" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		alias := ""
		for _, im := range f.Imports {
			if strings.Trim(im.Path.Value, `"`) == "github.com/jobvm/cli/internal/events" {
				alias = "events"
				if im.Name != nil {
					alias = im.Name.Name
				}
			}
		}
		if alias == "" {
			return nil
		}
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == alias {
					if name, ok := consts[sel.Sel.Name]; ok && !readOnly(stack, sel) {
						written[name] = true
					}
				}
			}
			stack = append(stack, n)
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range Catalog {
		if !written[s.Name] {
			t.Errorf("event %s is in Catalog and docs/events.md, but no code writes it", s.Name)
		}
	}
}

// readOnly tells if the use sel (with its parents in stack) only reads
// an event: a case of a switch, a comparison, or a map key.
func readOnly(stack []ast.Node, sel ast.Expr) bool {
	if len(stack) == 0 {
		return false
	}
	switch p := stack[len(stack)-1].(type) {
	case *ast.CaseClause:
		return slices.Contains(p.List, sel)
	case *ast.BinaryExpr:
		return p.Op == token.EQL || p.Op == token.NEQ
	case *ast.KeyValueExpr:
		if p.Key != sel {
			return false
		}
		// A map key, not the field Name of an Event.
		_, field := p.Key.(*ast.Ident)
		return !field
	case *ast.IndexExpr:
		return p.Index == sel
	}
	return false
}
