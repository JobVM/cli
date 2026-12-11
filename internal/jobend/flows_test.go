// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"strings"
	"testing"
)

// D1: the flow part of the profile. Only registrable domains and the
// size of the flow file reach job.timeline; a raw host name or an
// address from a hostile guest is dropped.
func TestParseProfileFlows(t *testing.T) {
	in := `{"v":1,"parts":["flows"],"offcpu":{"ms":5,"waits":{"fsync":3000,"io":2}},
"net":{"flows":812,"file_bytes":21400,"raw_bytes":160000,"hosts":40,"domains":12,"top":[
 {"domain":"githubusercontent.com","tx":1000,"rx":480000000,"conns":30,"failed":1,"superseded":2,"ms":41000},
 {"domain":"npmjs.org","tx":10,"rx":20,"conns":1,"ms":5},
 {"domain":"(no-dns)","tx":1,"rx":1,"conns":1,"ms":1},
 {"domain":"(private)","tx":1,"rx":1,"conns":1,"ms":1},
 {"domain":"10.0.0.1","tx":1,"rx":1,"conns":1,"ms":1},
 {"domain":"Evil Host!","tx":1,"rx":1,"conns":1,"ms":1},
 {"domain":"a.b","tx":1,"rx":1,"conns":-1,"ms":-5}]}}`
	p, ok := ParseProfile(in)
	if !ok {
		t.Fatal("refused")
	}
	if len(p.Parts) != 1 || p.Parts[0] != "flows" {
		t.Fatalf("parts %v", p.Parts)
	}
	if p.OffCPU.Waits["fsync"] != 3000 {
		t.Fatalf("waits %v", p.OffCPU.Waits)
	}
	n := p.Net
	if n == nil || n.Flows != 812 || n.FileBytes != 21400 || n.RawBytes != 160000 || n.Hosts != 40 || n.Domains != 12 {
		t.Fatalf("net %+v", n)
	}
	var names []string
	for _, d := range n.Top {
		names = append(names, d.Domain)
	}
	if strings.Join(names, " ") != "githubusercontent.com npmjs.org (no-dns) (private) a.b" {
		t.Fatalf("domains %v", names)
	}
	if g := n.Top[0]; g.Rx != 480000000 || g.Failed != 1 || g.Superseded != 2 || g.MS != 41000 || g.Conns != 30 {
		t.Fatalf("top %+v", g)
	}
	if a := n.Top[4]; a.Conns != 0 || a.MS != 0 {
		t.Fatalf("clamp %+v", a)
	}
	// At most 10 domains; negative sizes are 0.
	var b strings.Builder
	b.WriteString(`{"v":1,"net":{"flows":1,"file_bytes":-4,"top":[`)
	for i := 0; i < 15; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"domain":"d` + string(rune('a'+i)) + `.com","conns":1}`)
	}
	b.WriteString(`]}}`)
	p, ok = ParseProfile(b.String())
	if !ok || len(p.Net.Top) != 10 || p.Net.FileBytes != 0 {
		t.Fatalf("ok=%v net %+v", ok, p.Net)
	}
}
