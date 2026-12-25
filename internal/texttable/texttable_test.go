// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package texttable

import (
	"fmt"
	"strings"
	"testing"
	"text/tabwriter"
)

func at(t *testing.T, columns int, flags uint, rows ...string) string {
	t.Helper()
	old := Columns
	defer func() { Columns = old }()
	Columns = columns
	var b strings.Builder
	w := New(&b, flags)
	for _, r := range rows {
		fmt.Fprintln(w, r)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestNarrow(t *testing.T) {
	long := strings.Repeat("x", 60)
	rows := []string{"ID\tNAME\tWHY\tMORE", "1\tä\t" + long + "\t" + long}
	full := at(t, 0, 0, rows...)
	if strings.Contains(full, "Not shown") || strings.Count(full, long) != 2 {
		t.Errorf("no terminal:\n%s", full)
	}
	if got := at(t, 130, 0, rows...); got != full {
		t.Errorf("a wide terminal:\n%s", got)
	}
	got := at(t, 80, 0, rows...)
	if strings.Count(got, long) != 1 || !strings.Contains(got, "Not shown: MORE. Use a wider terminal, or --json, for all columns.\n") {
		t.Errorf("80 columns:\n%s", got)
	}
	if got := at(t, 40, 0, rows...); !strings.HasPrefix(got, "ID  NAME\n1   ä\nNot shown: WHY, MORE.") {
		t.Errorf("40 columns:\n%s", got)
	}
	// A table that fits has no note.
	if got := at(t, 80, 0, "A\tB", "1\t2"); got != "A  B\n1  2\n" {
		t.Errorf("a small table: %q", got)
	}
	// Two columns stay, also when they do not fit.
	if got := at(t, 80, 0, "A\tB", "1\t"+long+long); !strings.Contains(got, long+long) || strings.Contains(got, "Not shown") {
		t.Errorf("two columns:\n%s", got)
	}
}

func TestNarrowAlignRight(t *testing.T) {
	long := strings.Repeat("x", 90)
	if got := at(t, 80, tabwriter.AlignRight, "A\tB\tC\t", "10\t2\t"+long+"\t"); !strings.HasPrefix(got, "   A  B\n  10  2\nNot shown: C.") {
		t.Errorf("%q", got)
	}
}
