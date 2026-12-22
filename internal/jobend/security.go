// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// The security notable events of the eBPF plugin: the guest attribute
// jobvm/security (ebpf/internal/tracker/security.go; docs/ebpf.md,
// "Security notable events"). The plugin writes it at its stop when the
// VM metadata jobvm-ebpf-security has the destination logging. The
// controller writes the event job.security from it.
//
// A guest is not trusted: job code with sudo can write the attribute.
// The parser keeps only the known kinds, cuts each text and refuses a
// value that is too large or too deep.

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/jsonguard"
)

// AttrSecurity is the guest attribute of the security notable events.
const AttrSecurity = "jobvm/security"

// The limits of the security parser.
const (
	// maxSecurityBytes is the largest value (the plugin limit is 8 KiB).
	maxSecurityBytes = 8 << 10
	// MaxSecurityEvents is the most events of one job (the plugin limit).
	MaxSecurityEvents = 20
	maxSecExe         = 256
	maxSecStep        = 64
	maxSecDetail      = 512
	maxSecCount       = 100_000
)

// SecurityKinds are the kinds of the notable events of the plugin
// (ebpf/internal/tracker/tracker.go and docs/ebpf.md, "Output").
var SecurityKinds = []string{
	"runner_process_read", "process_memory_read", "runner_credentials_read", "egress_not_allowed",
	"exec_from_shm", "credential_file_read", "ssh_key_read", "cloud_credentials_read",
	"metadata_server", "egress_without_dns", "plugin_drops",
}

var securityShape = jsonguard.Limits{MaxDepth: 4, MaxContainers: 200, MaxValues: 2_000}

// SecurityEvent is one notable event.
type SecurityEvent struct {
	Time     time.Time `json:"time"`
	Kind     string    `json:"kind"`
	Severity string    `json:"severity"` // warn or info
	Pid      int64     `json:"pid,omitempty"`
	Exe      string    `json:"exe,omitempty"`
	Step     string    `json:"step,omitempty"`
	// Detail is the file path of a file open, or the address, the port
	// and the DNS name of an egress event. A path can name a file of
	// the customer.
	Detail string `json:"detail,omitempty"`
}

// Security is the parsed guest attribute.
type Security struct {
	// Counts has the count of all events of each kind (also the events
	// that are not in Events).
	Counts  map[string]int64
	Events  []SecurityEvent
	Dropped int64
}

// Warn tells if one event or more has the severity warn.
func (s Security) Warn() bool {
	for _, e := range s.Events {
		if e.Severity == "warn" {
			return true
		}
	}
	return false
}

// Total is the count of all events.
func (s Security) Total() int64 {
	var n int64
	for _, c := range s.Counts {
		n += c
	}
	return n
}

// ParseSecurity reads the guest attribute jobvm/security. ok is false
// for an empty or bad value, or for a value with no known event.
func ParseSecurity(v string) (Security, bool) {
	if v == "" || len(v) > maxSecurityBytes || jsonguard.Check(v, securityShape) != nil {
		return Security{}, false
	}
	var raw struct {
		V  int              `json:"v"`
		N  map[string]int64 `json:"n"`
		Ev []struct {
			T    int64  `json:"t"`
			K    string `json:"k"`
			S    string `json:"s"`
			Pid  int64  `json:"pid"`
			Exe  string `json:"exe"`
			Step string `json:"step"`
			D    string `json:"d"`
		} `json:"ev"`
		Dropped int64 `json:"dropped"`
	}
	if err := json.Unmarshal([]byte(v), &raw); err != nil || raw.V != 1 {
		return Security{}, false
	}
	s := Security{Counts: map[string]int64{}, Dropped: max(0, min(raw.Dropped, maxSecCount))}
	for k, n := range raw.N {
		if slices.Contains(SecurityKinds, k) && n > 0 {
			s.Counts[k] = min(n, maxSecCount)
		}
	}
	for _, e := range raw.Ev {
		if len(s.Events) >= MaxSecurityEvents || !slices.Contains(SecurityKinds, e.K) {
			continue
		}
		sev := "info"
		if e.S == "warn" {
			sev = "warn"
		}
		// ms drops a bad time. JSON has no form for a year above 9999: one
		// such time removed the details of all events of the job.
		ev := SecurityEvent{Time: ms(e.T), Kind: e.K, Severity: sev, Pid: max(0, min(e.Pid, 1<<22)),
			Exe: printable(e.Exe, maxSecExe), Step: printable(e.Step, maxSecStep), Detail: printable(e.D, maxSecDetail)}
		s.Events = append(s.Events, ev)
		if s.Counts[e.K] == 0 {
			s.Counts[e.K] = 1 // the count of a report with a bad N
		}
	}
	if len(s.Counts) == 0 {
		return Security{}, false
	}
	return s, true
}

// Kinds returns the kinds of the events, sorted.
func (s Security) Kinds() []string {
	out := make([]string, 0, len(s.Counts))
	for k := range s.Counts {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// KindsText is the kinds as one comma list (for a log line).
func (s Security) KindsText() string { return strings.Join(s.Kinds(), ",") }
