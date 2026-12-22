// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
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
		if !strings.Contains(part, "\n### `"+s.Name+"`\n\n") || !strings.Contains(part, "\n- Default: "+def) {
			t.Errorf("%s: no heading or no default %s", s.Name, def)
		}
	}
	// The reference has each variable, also the ones of Start here.
	if n := strings.Count(doc[ref:], "\n| `"); n != len(moduleKnobs) {
		t.Errorf("%d rows, want %d", n, len(moduleKnobs))
	}
}
