// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"strings"
	"testing"
	"time"
)

func TestNewView(t *testing.T) {
	at := time.Date(2026, 12, 23, 14, 5, 0, 0, time.UTC)
	st := &State{Facts: Facts{On: true, Provider: "gcp"}, NextSend: at.Add(24 * time.Hour)}
	rec := func(day, result, payload string) Record {
		return Record{Day: day, SentAt: at, Result: result, Payload: []byte(payload)}
	}
	v := NewView(st, []Record{
		rec("2026-12-22", "sent", `{"install_id":"abc","jobs_day":1234,"uptime_s":90000,"cache":{},"new_field":1}`),
		rec("2026-12-22", "error", `{"install_id":"abc"}`),
		rec("2026-12-21", "sent", `{"install_id":"abc"}`),
	})
	if !v.Known || !v.On || len(v.Days) != 2 || v.Days[0].Tries != 2 || v.Days[0].Result != "sent" {
		t.Fatalf("view %+v", v)
	}
	facts := map[string]string{}
	for _, f := range v.Summary {
		facts[f.Name] = f.Value
	}
	if facts["Jobs"] != "1,234 on the day" || facts["Controller uptime"] != "25 h" || facts["Other fields"] != "new_field" {
		t.Errorf("facts %v", facts)
	}
	if _, ok := facts["Cache"]; ok {
		t.Error("an empty group is in the summary")
	}
	if j := v.Days[0].JSON(); !strings.Contains(j, "\n  \"jobs_day\": 1234") {
		t.Errorf("JSON %s", j)
	}
	if v := NewView(nil, nil); v.Known || v.Last != nil || v.Days == nil {
		t.Errorf("empty view %+v", v)
	}
}
