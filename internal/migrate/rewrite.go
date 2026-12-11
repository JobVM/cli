// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package migrate

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Change is one rewritten runs-on value.
type Change struct {
	File   string `json:"file"`
	Line   int    `json:"line"` // the line of the runs-on key (1-based)
	Old    string `json:"old"`
	New    string `json:"new"`
	Source string `json:"source"`
	Note   string `json:"note,omitempty"`
}

// Skip is one runs-on value that the rewrite does not change.
type Skip struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Value  string `json:"value"`
	Reason string `json:"reason"`
}

// FileResult is the rewrite of one workflow file: the patch of the file
// (Old, New, Diff) and what changed. Rewrite and NewPlan make it from
// bytes only; they read and write no file.
type FileResult struct {
	Path    string // the path on disk (Scan) or the name (Rewrite)
	Rel     string // the path for the diff and the report
	Old     []byte
	New     []byte
	Changes []Change
	Skips   []Skip
	edits   []edit
	lines   []string // the old lines, each with its line end
}

// Changed tells if the rewrite changes the file.
func (r FileResult) Changed() bool { return len(r.Changes) > 0 }

// edit replaces the old lines [start, end) with lines.
type edit struct {
	start, end int
	lines      []string
}

var (
	runsOnKey = regexp.MustCompile(`^(\s*)runs-on:(\s*)`)
	// blockScalar matches a line that starts a block scalar (run: |).
	// The lines after it with a larger indent are text, not YAML keys.
	blockScalar = regexp.MustCompile(`^\s*(?:-\s+)?(?:[^#'"\s][^#'"]*:\s+)?[|>][-+0-9]*\s*(?:#.*)?$`)
	listItem    = regexp.MustCompile(`^(\s*)-(?:(\s+)|$)`)
)

// Rewrite rewrites the runs-on values of one workflow file. name is the
// path for the report.
func Rewrite(name string, data []byte, o Options) FileResult {
	r := FileResult{Path: name, Rel: filepath.ToSlash(name), Old: data}
	r.lines = splitLines(string(data))
	n := len(r.lines)
	block := -1 // the indent of the line that started a block scalar
	for i := 0; i < n; i++ {
		c := content(r.lines[i])
		t := strings.TrimSpace(c)
		ind := indentOf(c)
		if block >= 0 {
			if t == "" || ind > block {
				continue
			}
			block = -1
		}
		m := runsOnKey.FindStringSubmatchIndex(c)
		if m == nil {
			if blockScalar.MatchString(c) {
				block = ind
			}
			continue
		}
		i = r.value(i, m[1], o)
	}
	r.New = []byte(r.apply())
	return r
}

// value handles the runs-on key on line i. vs is the start of the value
// in the line. It returns the last line that it used.
func (r *FileResult) value(i, vs int, o Options) int {
	c := content(r.lines[i])
	val, comment := splitComment(c[vs:])
	ind := indentOf(c)
	skip := func(value, reason string) {
		r.Skips = append(r.Skips, Skip{File: r.Rel, Line: i + 1, Value: value, Reason: reason})
	}
	switch {
	case val == "":
		return r.blockList(i, ind, o)
	case strings.HasPrefix(val, "{"):
		skip(val, "runner group (group:, labels:): jobvm migrate does not map it")
	case strings.HasPrefix(val, "["):
		if !strings.HasSuffix(val, "]") {
			skip(val, "flow list on more than one line: change it by hand")
			break
		}
		var ls []string
		for _, it := range splitFlow(val[1 : len(val)-1]) {
			s, ok := unquote(it)
			if !ok {
				skip(val, "bad quotes")
				return i
			}
			ls = append(ls, s)
		}
		r.mapped(i, val, ls, o, func(res Result) {
			r.edits = append(r.edits, edit{i, i + 1, []string{c[:vs] + res.Label + comment + lineEnd(r.lines[i])}})
		})
	case strings.HasPrefix(val, "&"), strings.HasPrefix(val, "*"), strings.HasPrefix(val, "|"), strings.HasPrefix(val, ">"), strings.HasPrefix(val, "!"):
		skip(val, "YAML anchor, alias, tag or block scalar: change it by hand")
	default:
		s, ok := unquote(val)
		if !ok {
			skip(val, "bad quotes")
			break
		}
		r.mapped(i, val, []string{s}, o, func(res Result) {
			r.edits = append(r.edits, edit{i, i + 1, []string{c[:vs] + requote(res.Label, val) + comment + lineEnd(r.lines[i])}})
		})
	}
	return i
}

// blockList handles a runs-on key without a value on line i: a block list
// or a mapping (runner group) follows.
func (r *FileResult) blockList(i, ind int, o Options) int {
	type item struct {
		line, vs     int
		raw, comment string
	}
	var items []item
	last := i
	itemInd := -1
	for j := i + 1; j < len(r.lines); j++ {
		c := content(r.lines[j])
		t := strings.TrimSpace(c)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		ci := indentOf(c)
		m := listItem.FindStringSubmatchIndex(c)
		if m != nil && ci >= ind && (itemInd < 0 || ci == itemInd) {
			itemInd = ci
			raw, comment := splitComment(c[m[1]:])
			items = append(items, item{j, m[1], raw, comment})
			last = j
			continue
		}
		if ci > ind && len(items) == 0 {
			r.Skips = append(r.Skips, Skip{File: r.Rel, Line: i + 1, Value: t,
				Reason: "runner group (group:, labels:): jobvm migrate does not map it"})
			return i
		}
		if ci > ind && ci > itemInd {
			r.Skips = append(r.Skips, Skip{File: r.Rel, Line: i + 1, Value: t,
				Reason: "block list with nested values: change it by hand"})
			return last
		}
		break
	}
	if len(items) == 0 {
		r.Skips = append(r.Skips, Skip{File: r.Rel, Line: i + 1, Reason: "empty runs-on value"})
		return i
	}
	var ls, raws []string
	for _, it := range items {
		s, ok := unquote(it.raw)
		if !ok {
			r.Skips = append(r.Skips, Skip{File: r.Rel, Line: i + 1, Value: it.raw, Reason: "bad quotes"})
			return last
		}
		ls = append(ls, s)
		raws = append(raws, it.raw)
	}
	old := "[" + strings.Join(raws, ", ") + "]"
	r.mapped(i, old, ls, o, func(res Result) {
		for k, it := range items {
			if k != res.Primary {
				r.edits = append(r.edits, edit{it.line, it.line + 1, nil})
				continue
			}
			c := content(r.lines[it.line])
			r.edits = append(r.edits, edit{it.line, it.line + 1,
				[]string{c[:it.vs] + requote(res.Label, it.raw) + it.comment + lineEnd(r.lines[it.line])}})
		}
	})
	return last
}

// mapped maps the labels of the value on line i. It calls do for a
// mapped value and records the change or the skip.
func (r *FileResult) mapped(i int, old string, ls []string, o Options, do func(Result)) {
	res := MapLabels(ls, o)
	switch res.Status {
	case NotMapped:
		r.Skips = append(r.Skips, Skip{File: r.Rel, Line: i + 1, Value: old, Reason: res.Reason})
	case Mapped:
		do(res)
		r.Changes = append(r.Changes, Change{File: r.Rel, Line: i + 1, Old: old, New: res.Label,
			Source: res.Source, Note: strings.Join(res.Notes, "; ")})
	}
}

// apply returns the new text.
func (r *FileResult) apply() string {
	sort.Slice(r.edits, func(a, b int) bool { return r.edits[a].start < r.edits[b].start })
	var b strings.Builder
	at := 0
	for _, e := range r.edits {
		for ; at < e.start; at++ {
			b.WriteString(r.lines[at])
		}
		for _, l := range e.lines {
			b.WriteString(l)
		}
		at = e.end
	}
	for ; at < len(r.lines); at++ {
		b.WriteString(r.lines[at])
	}
	return b.String()
}

// context is the count of unchanged lines around a change in the diff.
const diffContext = 3

// Diff returns the unified diff of the rewrite, or "" without a change.
func (r FileResult) Diff() string {
	if len(r.edits) == 0 {
		return ""
	}
	edits := append([]edit(nil), r.edits...)
	sort.Slice(edits, func(a, b int) bool { return edits[a].start < edits[b].start })
	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", r.Rel, r.Rel)
	delta := 0 // new line count minus old line count before the hunk
	for g := 0; g < len(edits); {
		h := g + 1
		for h < len(edits) && edits[h].start-edits[h-1].end <= 2*diffContext {
			h++
		}
		from := max(0, edits[g].start-diffContext)
		to := min(len(r.lines), edits[h-1].end+diffContext)
		var body strings.Builder
		oldN, newN := 0, 0
		at := from
		for _, e := range edits[g:h] {
			for ; at < e.start; at++ {
				diffLine(&body, ' ', r.lines[at])
				oldN++
				newN++
			}
			for k := e.start; k < e.end; k++ {
				diffLine(&body, '-', r.lines[k])
				oldN++
			}
			for _, l := range e.lines {
				diffLine(&body, '+', l)
				newN++
			}
			at = e.end
		}
		for ; at < to; at++ {
			diffLine(&body, ' ', r.lines[at])
			oldN++
			newN++
		}
		fmt.Fprintf(&b, "@@ -%s +%s @@\n", hunkRange(from, oldN), hunkRange(from+delta, newN))
		b.WriteString(body.String())
		delta += newN - oldN
		g = h
	}
	return b.String()
}

func hunkRange(start, n int) string {
	switch n {
	case 0:
		return fmt.Sprintf("%d,0", start)
	case 1:
		return fmt.Sprintf("%d", start+1)
	}
	return fmt.Sprintf("%d,%d", start+1, n)
}

func diffLine(b *strings.Builder, op byte, l string) {
	b.WriteByte(op)
	b.WriteString(l)
	if !strings.HasSuffix(l, "\n") {
		b.WriteString("\n\\ No newline at end of file\n")
	}
}

// splitLines splits text into lines. Each line keeps its line end.
func splitLines(s string) []string {
	ls := strings.SplitAfter(s, "\n")
	if len(ls) > 0 && ls[len(ls)-1] == "" {
		ls = ls[:len(ls)-1]
	}
	return ls
}

// content returns the line without its line end ("\n" or "\r\n").
func content(l string) string { return strings.TrimSuffix(strings.TrimSuffix(l, "\n"), "\r") }

// lineEnd returns the line end of the line.
func lineEnd(l string) string { return l[len(content(l)):] }

func indentOf(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }

// splitComment splits a YAML value from its comment. The comment part
// keeps the spaces before the "#".
func splitComment(s string) (value, comment string) {
	var q byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case q != 0:
			if ch == q {
				q = 0
			}
		case ch == '\'' || ch == '"':
			if i == 0 || s[i-1] == ' ' || s[i-1] == '[' || s[i-1] == ',' {
				q = ch
			}
		case ch == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			v := strings.TrimRight(s[:i], " \t")
			return v, s[len(v):]
		}
	}
	v := strings.TrimRight(s, " \t")
	return v, s[len(v):]
}

// splitFlow splits the inside of a flow list at the commas. A comma in
// quotes or in a ${{ }} expression does not split.
func splitFlow(s string) []string {
	var out []string
	var q byte
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch {
		case q != 0:
			if s[i] == q {
				q = 0
			}
		case strings.HasPrefix(s[i:], "${{"):
			depth++
			i += 2
		case depth > 0 && strings.HasPrefix(s[i:], "}}"):
			depth--
			i++
		case s[i] == '\'' || s[i] == '"':
			q = s[i]
		case s[i] == ',' && depth == 0:
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	if last := strings.TrimSpace(s[start:]); last != "" || len(out) > 0 {
		out = append(out, last)
	}
	return out
}

// unquote removes the YAML quotes of a scalar.
func unquote(v string) (string, bool) {
	if v == "" || (v[0] != '\'' && v[0] != '"') {
		return v, true
	}
	if len(v) < 2 || v[len(v)-1] != v[0] {
		return "", false
	}
	in := v[1 : len(v)-1]
	if v[0] == '\'' {
		return strings.ReplaceAll(in, "''", "'"), true
	}
	return strings.ReplaceAll(in, `\"`, `"`), true
}

// requote puts the label in the quotes of the old value.
func requote(label, old string) string {
	if old != "" && (old[0] == '\'' || old[0] == '"') {
		return string(old[0]) + label + string(old[0])
	}
	return label
}
