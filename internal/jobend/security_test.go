// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"strings"
	"testing"
)

func TestParseSecurity(t *testing.T) {
	// The report of the plugin test TestSecurityReport (ebpf/internal/tracker).
	v := `{"v":1,"n":{"runner_process_read":1,"credential_file_read":2,"made_up":4},"ev":[` +
		`{"t":1700000000000,"k":"runner_process_read","s":"warn","pid":500,"exe":"/usr/bin/python3","step":"1","d":"file.path=/proc/100/mem"},` +
		`{"t":1700000001000,"k":"credential_file_read","s":"info","exe":"/usr/bin/python3","d":"file.path=/home/runner/.npmrc"},` +
		`{"t":1700000002000,"k":"made_up","s":"warn"},` +
		`{"t":1700000003000,"k":"credential_file_read","s":"weird","exe":"/bin/x\u0007y","d":"` + strings.Repeat("p", 900) + `"}],"dropped":3}`
	s, ok := ParseSecurity(v)
	if !ok {
		t.Fatal("not parsed")
	}
	if len(s.Events) != 3 || s.Counts["made_up"] != 0 || s.Counts["credential_file_read"] != 2 || s.Dropped != 3 {
		t.Fatalf("security: %+v", s)
	}
	if !s.Warn() || s.Total() != 3 || s.KindsText() != "credential_file_read,runner_process_read" {
		t.Errorf("warn %v total %d kinds %s", s.Warn(), s.Total(), s.KindsText())
	}
	last := s.Events[2]
	if last.Severity != "info" || len(last.Detail) != maxSecDetail || strings.ContainsRune(last.Exe, 7) {
		t.Errorf("the guest text is not cleaned: %+v", last)
	}
	if s.Events[1].Detail != "file.path=/home/runner/.npmrc" || s.Events[0].Time.UnixMilli() != 1700000000000 {
		t.Errorf("event: %+v", s.Events[1])
	}
}

func TestParseSecurityRefused(t *testing.T) {
	for name, v := range map[string]string{
		"empty":     "",
		"version":   `{"v":2,"n":{"exec_from_shm":1}}`,
		"no kind":   `{"v":1,"n":{"x":1},"ev":[{"k":"x"}]}`,
		"too large": `{"v":1,"n":{"exec_from_shm":1},"pad":"` + strings.Repeat("a", maxSecurityBytes) + `"}`,
		"deep":      `{"v":1,"n":{"exec_from_shm":1},"x":[[[[[[1]]]]]]}`,
		"not json":  `v=1`,
	} {
		if _, ok := ParseSecurity(v); ok {
			t.Errorf("%s: parsed", name)
		}
	}
	// An event list longer than the limit keeps the first events.
	var b strings.Builder
	b.WriteString(`{"v":1,"n":{"exec_from_shm":40},"ev":[`)
	for i := range 40 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"k":"exec_from_shm","s":"warn"}`)
	}
	b.WriteString("]}")
	s, ok := ParseSecurity(b.String())
	if !ok || len(s.Events) != MaxSecurityEvents || s.Counts["exec_from_shm"] != 40 {
		t.Errorf("long list: %v %d", ok, len(s.Events))
	}
}

func TestParseGuestSecurity(t *testing.T) {
	g := ParseGuest(map[string]string{AttrSecurity: `{"v":1,"n":{"metadata_server":1},"ev":[{"k":"metadata_server","s":"info"}]}`})
	if g.Security == nil || g.Security.Warn() {
		t.Fatalf("guest security: %+v", g.Security)
	}
	if ParseGuest(nil).Security != nil {
		t.Error("no attribute must give nil")
	}
}
