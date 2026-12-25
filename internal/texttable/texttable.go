// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package texttable writes the tables of the CLI. It is a tabwriter that
// drops the last columns when the terminal is too narrow for them: a wrapped
// table cannot be read. A pipe and a file always get all columns.
package texttable

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"unicode/utf8"
)

// WideEnough is the width from which a table has all columns.
const WideEnough = 120

// Columns is the width of the terminal of the output. 0: no terminal, or not
// known. The CLI sets it one time at the start.
var Columns int

// Table collects the rows. A cell ends with a tab, a row with a newline, as
// for a tabwriter. The first row is the header.
type Table struct {
	NoJSON bool // the command has no --json

	out   io.Writer
	flags uint
	buf   bytes.Buffer
}

// New makes a table. flags are the flags of a tabwriter.
func New(out io.Writer, flags uint) *Table { return &Table{out: out, flags: flags} }

func (t *Table) Write(p []byte) (int, error) { return t.buf.Write(p) }

// Flush writes the table and empties it.
func (t *Table) Flush() error {
	text := t.buf.String()
	t.buf.Reset()
	full := t.render(text)
	if Columns <= 0 || Columns >= WideEnough || widest(full) <= Columns {
		_, err := io.WriteString(t.out, full)
		return err
	}
	head, _, _ := strings.Cut(text, "\n")
	names := strings.Split(strings.TrimSuffix(head, "\t"), "\t")
	keep, s := len(names), full
	for keep > 2 && widest(s) > Columns {
		keep--
		s = t.render(cut(text, keep))
	}
	if keep < len(names) {
		or := ", or --json,"
		if t.NoJSON {
			or = ""
		}
		s += fmt.Sprintf("Not shown: %s. Use a wider terminal%s for all columns.\n", strings.Join(names[keep:], ", "), or)
	}
	_, err := io.WriteString(t.out, s)
	return err
}

func (t *Table) render(text string) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', t.flags)
	_, _ = io.WriteString(w, text)
	_ = w.Flush()
	return b.String()
}

// cut keeps the first n cells of each row.
func cut(text string, n int) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		cells := strings.Split(l, "\t")
		if len(cells) <= n {
			continue
		}
		end := ""
		if strings.HasSuffix(l, "\t") { // each cell has a tab, for AlignRight
			end = "\t"
		}
		lines[i] = strings.Join(cells[:n], "\t") + end
	}
	return strings.Join(lines, "\n")
}

func widest(s string) (n int) {
	for l := range strings.SplitSeq(s, "\n") {
		n = max(n, utf8.RuneCountInString(strings.TrimRight(l, " ")))
	}
	return n
}
