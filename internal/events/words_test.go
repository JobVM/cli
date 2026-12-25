// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"strings"
	"testing"
)

// TestWords: each event has readable words, no two events have the same, and
// no word has the form of an internal name.
func TestWords(t *testing.T) {
	seen := map[string]Name{}
	for _, s := range Catalog {
		w := nameWords[s.Name]
		if w == "" || strings.Contains(w, "_") || len(w) > 44 {
			t.Errorf("%s has the words %q", s.Name, w)
		}
		if o, twice := seen[w]; twice {
			t.Errorf("%s and %s have the same words %q", o, s.Name, w)
		}
		seen[w] = s.Name
		for _, r := range append(s.Reasons, Other) {
			if w := ReasonWords(s.Name, r); w == "" || strings.Contains(w, "_") || len(w) > 44 {
				t.Errorf("%s %s has the words %q", s.Name, r, w)
			}
		}
	}
	if w := Name("x.y").Words(); w != "x.y" {
		t.Errorf("an event that is not known: %q", w)
	}
}
