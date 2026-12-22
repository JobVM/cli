// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// D4: the build part of the profile. Unknown tools, sources, cache
// results and switches are dropped; names are cut; numbers are clamped.
func TestParseProfileBuild(t *testing.T) {
	in := `{"v":1,"parts":["build"],"build":{"scan_ms":31,"switches":["go","make","go"],"tools":[
 {"tool":"go","src":"actiongraph","runs":1,"units":668,"ms":296403,"wall_ms":76445,"misses":668,"top_pct":41,
  "top":[{"name":"cloud.google.com/go/compute/apiv1/computepb","ms":31315,"cache":"miss"},
         {"name":"x\u0001y` + strings.Repeat("z", 300) + `","ms":-4,"cache":"bogus","n":2}]},
 {"tool":"ccache","src":"stats","hits":118,"misses":58,"hit_pct":67,"uncacheable":9,
  "reasons":{"called_for_link":7,"bad key!":1,"unsupported_compiler_option":2}},
 {"tool":"make","src":"stats","hits":1},
 {"tool":"ninja","src":"bogus","units":1},
 {"tool":"gradle","src":"task_listener","units":1,"hit_pct":400,"top":[{"name":":app:test","ms":9000,"cache":"up_to_date","failed":true}]}]}}`
	p, ok := ParseProfile(in)
	if !ok {
		t.Fatal("refused")
	}
	if len(p.Parts) != 1 || p.Parts[0] != "build" {
		t.Fatalf("parts %v", p.Parts)
	}
	b := p.Build
	if b == nil || len(b.Tools) != 3 || b.ScanMS != 31 || strings.Join(b.Switches, ",") != "go" {
		t.Fatalf("build %+v", b)
	}
	g := b.Tools[0]
	if g.Tool != "go" || g.Units != 668 || g.TopShare != 41 || len(g.Top) != 2 || g.Top[0].MS != 31315 {
		t.Errorf("go %+v", g)
	}
	if u := g.Top[1]; len(u.Name) > maxFnLen || u.Name[1] != '?' || u.MS != 0 || u.Cache != "" || u.N != 2 {
		t.Errorf("unit %+v", u)
	}
	c := b.Tools[1]
	if c.Hits != 118 || c.Misses != 58 || !slices.Equal(c.ReasonCounts, []ProfileReason{{"called_for_link", 7}, {"unsupported_compiler_option", 2}}) {
		t.Errorf("ccache %+v", c)
	}
	if gr := b.Tools[2]; gr.HitPct != 100 || gr.Top[0].Cache != "up_to_date" || !gr.Top[0].Failed {
		t.Errorf("gradle %+v", gr)
	}
}

// The plugin sends the reasons as an object. In the event, each key of an
// object is a BigQuery column, and a build tool chooses the names. So the
// event has a list. A reader gets the same value from an event of 1.2.0 or
// older and from a new one.
func TestBuildReasonsList(t *testing.T) {
	keys := []string{}
	for i := range 40 {
		keys = append(keys, fmt.Sprintf("%q:%d", fmt.Sprintf("reason-%02d", i), i))
	}
	old := `{"v":1,"parts":["build"],"build":{"tools":[{"tool":"gradle","src":"task_listener","reasons":{` + strings.Join(keys, ",") + `}}]}}`
	p, ok := ParseProfile(old)
	if !ok {
		t.Fatal("refused")
	}
	b, err := json.Marshal(p)
	if err != nil || strings.Contains(string(b), `"reasons"`) || !strings.Contains(string(b), `"reason_counts":[{"name":"reason-39","n":39},{"name":"reason-38","n":38}`) {
		t.Fatalf("event %s, %v", b, err)
	}
	again, ok := ParseProfile(string(b))
	got := again.Build.Tools[0].ReasonCounts
	if !ok || len(got) != maxBuildReasons || !slices.Equal(got, p.Build.Tools[0].ReasonCounts) {
		t.Errorf("read again: %+v", got)
	}
	// A job can write the new form too.
	p, _ = ParseProfile(`{"v":1,"build":{"tools":[{"tool":"go","src":"actiongraph","reason_counts":[{"name":"a","n":1},{"name":"a","n":9},{"name":"bad\u0001","n":1},{"name":"b","n":-4}]}]}}`)
	if got := p.Build.Tools[0].ReasonCounts; !slices.Equal(got, []ProfileReason{{"a", 9}, {"b", 0}}) {
		t.Errorf("bad list: %+v", got)
	}
}
