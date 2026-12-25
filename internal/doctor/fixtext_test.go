// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The doctor checks must tell the user what to do. This test reads the
// source of each check package. For each call of a fail or warn helper it
// reads the fix argument. The fix must not be empty. A fix that is a
// plain text must name a command, a variable or a document.
//
// A fix that is not a plain text (a variable, a call, a concatenation)
// is not read here. Each such fix has a runtime test in its package.

var fixDirs = []string{
	"../../providers/gcp/doctor",
	"../../providers/homelab/doctor",
	".",
}

// fixCall returns the index of the fix argument of a helper call, or -1.
func fixCall(call *ast.CallExpr) int {
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return -1
	}
	switch id.Name {
	case "fail", "warn", "failf", "warnf":
		return 0
	}
	return -1
}

func TestFixTextNamesAnAction(t *testing.T) {
	var bad []string
	checked := 0
	for _, dir := range fixDirs {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				i := fixCall(call)
				if i < 0 || len(call.Args) <= i {
					return true
				}
				arg := call.Args[i]
				if c, ok := arg.(*ast.CallExpr); ok && len(c.Args) == 1 {
					// docsurl.Links("text") keeps its text.
					if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Links" {
						arg = c.Args[0]
					}
				}
				lit, ok := arg.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, _ := strconv.Unquote(lit.Value)
				checked++
				pos := fset.Position(lit.Pos())
				where := filepath.Base(name) + ":" + strconv.Itoa(pos.Line)
				switch {
				case strings.TrimSpace(s) == "":
					bad = append(bad, where+": empty fix")
				case !FixNamesAction(s):
					bad = append(bad, where+": fix names no command, variable or doc: "+strconv.Quote(s))
				}
				return true
			})
		}
	}
	if checked < 50 {
		t.Fatalf("read only %d fix texts: the test does not find the helpers", checked)
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Error(b)
	}
}

// TestResultLiteralsHaveFix: a provider.Result literal with the status WARN
// or FAIL has the field Fix. The helpers warn and fail have it already.
func TestResultLiteralsHaveFix(t *testing.T) {
	needSourceRepo(t)
	read := 0
	for _, dir := range append([]string{"../../providers/aws", "../../providers/example", "../../providers/aws/doctor"}, fixDirs...) {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if sel, ok := lit.Type.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Result" {
					return true
				}
				bad, fix := false, false
				for _, e := range lit.Elts {
					kv, ok := e.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					switch kv.Key.(*ast.Ident).Name {
					case "Status":
						sel, ok := kv.Value.(*ast.SelectorExpr)
						bad = ok && (sel.Sel.Name == "Warn" || sel.Sel.Name == "Fail")
					case "Fix":
						fix = true
					}
				}
				if bad {
					read++
				}
				if bad && !fix {
					t.Errorf("%s: a WARN or FAIL result without Fix", fset.Position(lit.Pos()))
				}
				return true
			})
		}
	}
	if read < 30 {
		t.Fatalf("read only %d results", read)
	}
}

// needSourceRepo skips a test in the CLI mirror, which has only the
// exported packages (docs/launch-rehearsal.md, section 13).
func needSourceRepo(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("../../../terraform/main.tf"); err != nil {
		t.Skip("not in the JobVM source repository")
	}
}
