// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package identity

import (
	"strings"
	"testing"
)

// FuzzParse: Parse never panics. For an accepted map, each account has
// no space, comma or empty value, and the lookups never panic.
func FuzzParse(f *testing.F) {
	f.Add(`{"Org/Repo":"sa1","org/*":"sa2"}`, "org", "repo")
	f.Add(`{"a/b":"x","A/B":"y"}`, "a", "b")
	f.Add(`{"":""}`, "", "")
	f.Add(`{"a/b":" "}`, "a", "b")
	f.Add(`[]`, "a", "b")
	f.Fuzz(func(t *testing.T, s, owner, repo string) {
		m, err := Parse(s, nil)
		if err != nil {
			if m != nil {
				t.Fatal("error with a map")
			}
			return
		}
		for _, a := range m.Accounts() {
			if a == "" || strings.ContainsAny(a, " \t\r\n,") {
				t.Fatalf("bad account %q", a)
			}
		}
		_ = m.RepoKeys()
		_ = m.Len()
		_ = m.For(owner, repo, Scope(0))
	})
}
