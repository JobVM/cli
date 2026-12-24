// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// TestHostileLabels: a label is text of a stranger. An error is one line of
// printable ASCII, it has at most 300 bytes (the limit of the event), and
// the address of the page is not cut.
func TestHostileLabels(t *testing.T) {
	bad := []string{
		"", "\x1b[31mred\x1b[0m", "a\n::error::b", "a\r\n::set-output name=x::y", "\u202ecpu", "сpu", "<script>alert(1)</script>",
		"%0A%0D::stop-commands::x", "`rm -rf`", "[x](https://evil.example)", "\xff\xfe\x00", "\"quote\"",
		strings.Repeat("a", 5000), strings.Repeat("\U000e0001", 500), strings.Repeat("4,ram=8 ", 200), strings.Repeat("%", 256),
	}
	for _, b := range bad {
		parts := []string{b, b + "=1", b + "=" + b, "cpus=" + b}
		for _, k := range knownKeys {
			parts = append(parts, k+"="+b)
		}
		for _, p := range parts {
			// "/" separates the parts, so take it out: each part stays whole.
			p = strings.ReplaceAll(p, "/", "|")
			for _, l := range [][]string{{"jobvm/" + p}, {"jobvm", p}} {
				_, err := Parse(l)
				if err == nil {
					continue
				}
				s := err.Error()
				if len(s) > 300 || strings.ContainsFunc(s, func(r rune) bool { return r > unicode.MaxASCII || !unicode.IsPrint(r) }) {
					t.Errorf("label %.60q: %d bytes: %q", p, len(s), s)
				}
				if strings.Contains(s, " See ") && !strings.HasSuffix(s, seeKeys) && !strings.HasSuffix(s, seeExtras) {
					t.Errorf("label %.60q: the address is cut: %q", p, s)
				}
			}
		}
	}
}

// TestKnownKeys: knownKeys has the keys of the switch in Spec.apply, and
// each name of knownExtras is valid.
func TestKnownKeys(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "labels.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "apply" {
			continue
		}
		for _, st := range fn.Body.List {
			sw, ok := st.(*ast.SwitchStmt)
			if !ok {
				continue
			}
			for _, c := range sw.Body.List {
				for _, e := range c.(*ast.CaseClause).List {
					k, err := strconv.Unquote(e.(*ast.BasicLit).Value)
					if err != nil {
						t.Fatal(err)
					}
					got = append(got, k)
				}
			}
		}
	}
	want := slices.Sorted(slices.Values(knownKeys))
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("keys of apply %v\nknownKeys     %v", got, want)
	}
	for _, x := range knownExtras() {
		if err := new(Extras).parse(x); err != nil {
			t.Errorf("extras=%s: %v", x, err)
		}
	}
	for k, n := range otherNames {
		if n != "" && !slices.Contains(knownKeys, n) || slices.Contains(knownKeys, k) {
			t.Errorf("otherNames[%q] = %q", k, n)
		}
	}
}
