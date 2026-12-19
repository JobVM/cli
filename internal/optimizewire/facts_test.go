// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestFactsReportJSON(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	in := FactsReport{
		Source:      SourceJobFacts,
		Since:       since,
		Until:       until,
		Jobs:        12,
		Steps:       34,
		BytesBilled: 10485760,
		Truncated:   true,
		Findings:    []Finding{},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, key := range []string{`"source":"job_facts"`, `"since"`, `"until"`, `"jobs":12`, `"steps":34`, `"bytes_billed":10485760`, `"truncated":true`, `"findings":[]`} {
		if !strings.Contains(s, key) {
			t.Errorf("json missing %s: %s", key, s)
		}
	}
	var out FactsReport
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Source != in.Source || !out.Since.Equal(in.Since) || !out.Until.Equal(in.Until) ||
		out.Jobs != in.Jobs || out.Steps != in.Steps || out.BytesBilled != in.BytesBilled ||
		out.Truncated != in.Truncated || out.Findings == nil || len(out.Findings) != 0 {
		t.Fatalf("round-trip mismatch: %+v", out)
	}
}
