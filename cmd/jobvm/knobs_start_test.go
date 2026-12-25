// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/labels"
)

// docs/knobs.md starts with the settings that most installs decide: 8 to
// 12, each with one sentence, the default of the module and the reason to
// change it. The part has no table and no wide line, so a phone shows it.
func TestKnobsStartHere(t *testing.T) {
	doc := renderKnobsDoc(moduleKnobs)
	start, ref := strings.Index(doc, "\n## Start here\n"), strings.Index(doc, "\n## All variables\n")
	if start < 0 || ref < start {
		t.Fatalf("Start here at %d, All variables at %d", start, ref)
	}
	part := doc[start:ref]
	if strings.Contains(part, "\n|") {
		t.Error("a table in Start here")
	}
	if n := strings.Count(part, "\n### "); n != len(startHere) || n < 8 || n > 12 {
		t.Errorf("%d settings, want 8 to 12", n)
	}
	for _, l := range strings.Split(part, "\n") {
		if len(l) > 80 && !strings.Contains(l, "](") {
			t.Errorf("a line with %d characters: %s", len(l), l)
		}
	}
	byName := map[string]Knob{}
	for _, k := range moduleKnobs {
		byName[k.Name] = k
	}
	for _, s := range startHere {
		k, ok := byName[s.Name]
		if !ok {
			t.Errorf("%s: not a variable of the module", s.Name)
			continue
		}
		if s.What == "" || s.Change == "" || strings.Count(s.What, ". ") > 0 || !strings.HasSuffix(s.What, ".") {
			t.Errorf("%s: want one sentence and a reason to change it", s.Name)
		}
		def := "`" + k.Default + "`"
		if k.Required() {
			def = "required"
		}
		_, own, ok := strings.Cut(part, "\n### `"+s.Name+"`\n")
		own, _, _ = strings.Cut(own, "\n### ")
		if !ok || !strings.Contains(own, "\n- Default: "+def+".") {
			t.Errorf("%s: no heading, or not the default %s in its part", s.Name, def)
		}
		if !strings.Contains(own, "](") {
			t.Errorf("%s: no link to a page", s.Name)
		}
	}
	// The reference has each variable, also the ones of Start here.
	if n := strings.Count(doc[ref:], "\n| `") + strings.Count(doc[ref:], "\n| [`"); n != len(moduleKnobs) {
		t.Errorf("%d rows, want %d", n, len(moduleKnobs))
	}
}

// A description that is too long for a phone goes below the table, with
// all its words.
func TestKnobsLongDescriptions(t *testing.T) {
	long := strings.Repeat("One more sentence with a|b. ", 20)
	desc := "The first sentence. " + strings.TrimSpace(long)
	doc := renderKnobsDoc([]Knob{{Name: "a_long", Default: "1", Description: desc}, {Name: "max_vms", Default: "0", Description: desc}, {Name: "b_short", Default: "2", Description: "Short."}})
	for _, want := range []string{
		"| [`a_long`](#a_long) | `1` | The first sentence. |\n",
		"| [`max_vms`](#max_vms-1) | `0` | The first sentence. |\n",
		"| `b_short` | `2` | Short. |\n",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("no row %q", want)
		}
	}
	_, part, _ := strings.Cut(doc, "\n### `a_long`\n")
	part, _, _ = strings.Cut(part, "\n### ")
	if got := strings.Join(strings.Fields(part), " "); got != desc {
		t.Errorf("the long description lost text:\n%s", got)
	}
	if s, ok := shortKnob(strings.Repeat("word, ", 100)); !ok || len(s) > knobCellMax/2+4 || !strings.HasSuffix(s, "word ...") {
		t.Errorf("one long sentence: %q, %v", s, ok)
	}
}

// The values that Start here names beside the module default come from
// the code: the cap of jobvm install, the disk of a job label and the
// values of --production.
func TestKnobsStartHereValues(t *testing.T) {
	notes := map[string]string{}
	for _, s := range startHere {
		notes[s.Name] = s.Note
	}
	for name, want := range map[string]string{
		"max_vms":                 fmt.Sprintf("writes `%d`", defaultMaxVMs),
		"disk_default_gb":         fmt.Sprintf("means %d GB", labels.Defaults().DiskGB),
		"spend_limit_daily_usd":   "`--production` writes `" + productionValue("spend_limit_daily_usd") + "`",
		"spend_limit_monthly_usd": "`--production` writes `" + productionValue("spend_limit_monthly_usd") + "`",
		"alerts":                  "`--production` writes `" + productionValue("alerts") + "`",
	} {
		if !strings.Contains(notes[name], want) || strings.Contains(want, "``") {
			t.Errorf("%s: the note %q does not have %q", name, notes[name], want)
		}
	}
	// A line with "# " in front is not a value of --production.
	for _, n := range []string{"max_vcpus", "no_such_variable"} {
		if v := productionValue(n); v != "" {
			t.Errorf("productionValue(%s) = %q, want empty", n, v)
		}
	}
}
