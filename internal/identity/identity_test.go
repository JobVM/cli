// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package identity

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestParseAndFor(t *testing.T) {
	m, err := Parse(`{"Acme/API": "api@p.iam.gserviceaccount.com", "acme/*": "acme@p.iam.gserviceaccount.com",
		"other/web": "web@p.iam.gserviceaccount.com"}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		owner, repo string
		scope       Scope
		want        string
	}{
		{"acme", "api", ScopeRepo, "api@p.iam.gserviceaccount.com"},
		{"ACME", "Api", ScopeRepo, "api@p.iam.gserviceaccount.com"}, // case is ignored
		{"acme", "tools", ScopeRepo, "acme@p.iam.gserviceaccount.com"},
		{"acme", "api", ScopeOwner, "acme@p.iam.gserviceaccount.com"}, // owner/repo entries do not apply
		{"acme", "api", ScopeNone, ""},
		{"other", "web", ScopeRepo, "web@p.iam.gserviceaccount.com"},
		{"other", "app", ScopeRepo, ""}, // no owner/* entry: the default
		{"other", "web", ScopeOwner, ""},
		{"nobody", "x", ScopeRepo, ""},
		{"", "", ScopeRepo, ""},
	} {
		if got := m.For(c.owner, c.repo, c.scope); got != c.want {
			t.Errorf("For(%s, %s, %d) = %q, want %q", c.owner, c.repo, c.scope, got, c.want)
		}
	}
	if m.Len() != 3 {
		t.Errorf("Len = %d", m.Len())
	}
	want := []string{"acme@p.iam.gserviceaccount.com", "api@p.iam.gserviceaccount.com", "web@p.iam.gserviceaccount.com"}
	if got := m.Accounts(); !slices.Equal(got, want) {
		t.Errorf("Accounts = %v", got)
	}
	if got := m.RepoKeys(); !slices.Equal(got, []string{"acme/api", "other/web"}) {
		t.Errorf("RepoKeys = %v", got)
	}
}

func TestParseEmptyAndNil(t *testing.T) {
	for _, s := range []string{"", "  ", "{}"} {
		m, err := Parse(s, nil)
		if err != nil || m != nil {
			t.Errorf("Parse(%q) = %v, %v", s, m, err)
		}
	}
	var m *Map
	if m.For("a", "b", ScopeRepo) != "" || m.Len() != 0 || m.Accounts() != nil || m.RepoKeys() != nil {
		t.Error("nil map is not empty")
	}
}

func TestParseErrors(t *testing.T) {
	for _, s := range []string{
		`[]`,
		`{"acme": "a@p.iam.gserviceaccount.com"}`,
		`{"*/*": "a@p.iam.gserviceaccount.com"}`,
		`{"acme/a*": "a@p.iam.gserviceaccount.com"}`,
		`{"acme/x/y": "a@p.iam.gserviceaccount.com"}`,
		`{"acme/x": ""}`,
		`{"acme/x": "a@p, b@p"}`,
		`{"acme/x": "a@p.iam.gserviceaccount.com", "ACME/X": "b@p.iam.gserviceaccount.com"}`,
	} {
		if _, err := Parse(s, nil); err == nil {
			t.Errorf("Parse(%s): no error", s)
		}
	}
	bad := errors.New("not a service account")
	_, err := Parse(`{"acme/x": "nope"}`, func(a string) error {
		if !strings.Contains(a, "@") {
			return bad
		}
		return nil
	})
	if !errors.Is(err, bad) {
		t.Errorf("check error not returned: %v", err)
	}
}
