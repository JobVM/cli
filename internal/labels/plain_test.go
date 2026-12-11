// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"strings"
	"testing"
)

func withPlain(t *testing.T, text string) {
	t.Helper()
	m, err := ParsePlainLabels(text)
	if err != nil {
		t.Fatal(err)
	}
	SetPlainLabels(m)
	t.Cleanup(func() { SetPlainLabels(nil) })
}

func TestParsePlainLabels(t *testing.T) {
	m, err := ParsePlainLabels(`{"Dependabot":"cpu=2/ram=8/","code-scanning":"fleet=codeql","bare":""}`)
	if err != nil {
		t.Fatal(err)
	}
	if m["dependabot"] != "cpu=2/ram=8" || m["code-scanning"] != "fleet=codeql" || m["bare"] != "" || len(m) != 3 {
		t.Fatalf("got %v", m)
	}
	if m, err := ParsePlainLabels(" "); err != nil || len(m) != 0 {
		t.Fatalf("empty: %v %v", m, err)
	}
	for _, bad := range []string{
		`[]`,
		`{"self-hosted":"cpu=2"}`,
		`{"linux":"cpu=2"}`,
		`{"jobvm":"cpu=2"}`,
		`{"runs-on":"cpu=2"}`,
		`{"ubuntu-latest":"cpu=2"}`,
		`{"a=b":"cpu=2"}`,
		`{"a/b":"cpu=2"}`,
		`{"dependabot":"cpu=x"}`,
		`{"dependabot":"color=red"}`,
		`{"Dependabot":"cpu=2","dependabot":"cpu=4"}`,
	} {
		if _, err := ParsePlainLabels(bad); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
}

func TestPlainLabels(t *testing.T) {
	// Without a map, a plain label is not a JobVM job.
	if IsJobVM([]string{"dependabot"}) {
		t.Fatal("no map: dependabot must not be a JobVM job")
	}
	withPlain(t, `{"dependabot":"cpu=2/ram=8","code-scanning":"cpu=4/ram=16/disk=100/spot=false"}`)

	for _, l := range [][]string{{"dependabot"}, {"self-hosted", "Dependabot"}, {"code-scanning"}} {
		if !IsJobVM(l) {
			t.Errorf("%v: want a JobVM job", l)
		}
	}
	for _, l := range [][]string{{"self-hosted"}, {"linux", "x64"}, {"ubuntu-latest"}, {"dependabot-x"}} {
		if IsJobVM(l) {
			t.Errorf("%v: want not a JobVM job", l)
		}
		if _, err := Parse(l); err != ErrNotJobVM {
			t.Errorf("%v: want ErrNotJobVM, got %v", l, err)
		}
	}

	s, err := Parse([]string{"self-hosted", "dependabot"})
	if err != nil {
		t.Fatal(err)
	}
	if s.CPU != 2 || s.RAMGB != 8 || s.DiskGB != Defaults().DiskGB {
		t.Fatalf("dependabot: got %+v", s)
	}
	s, err = Parse([]string{"code-scanning"})
	if err != nil {
		t.Fatal(err)
	}
	if s.CPU != 4 || s.RAMGB != 16 || s.DiskGB != 100 || s.Spot {
		t.Fatalf("code-scanning: got %+v", s)
	}
	// A jobvm label wins over a plain label.
	s, err = Parse([]string{"dependabot", "jobvm/cpu=8"})
	if err != nil || s.CPU != 8 || s.RAMGB != 0 {
		t.Fatalf("jobvm wins: got %+v %v", s, err)
	}
	// Two different plain labels are an error.
	if _, err := Parse([]string{"dependabot", "code-scanning"}); err == nil || !strings.Contains(err.Error(), "two plain labels") {
		t.Fatalf("two plain labels: got %v", err)
	}
	if got := Parts([]string{"dependabot"}); len(got) != 2 || got[0] != [2]string{"cpu", "2"} {
		t.Fatalf("Parts: got %v", got)
	}
	SetPlainLabels(nil)
	if IsJobVM([]string{"dependabot"}) {
		t.Fatal("map cleared: dependabot must not be a JobVM job")
	}
}
