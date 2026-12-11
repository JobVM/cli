// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"strings"
	"testing"
)

// D8: the inventory part of the profile. Only fixed folder labels, fixed
// ecosystems and action refs in the form OWNER/REPO reach job.timeline.
// The controller sets the pinned flag itself.
func TestParseProfileInventory(t *testing.T) {
	sha := "11bd71901bbe5b1630ceea73d27597364c9af683"
	in := `{"v":1,"parts":["inventory","bogus"],"inv":{"file_bytes":980,"raw_bytes":3400,"dur_ms":1200,"cut":true,
"disk_bytes":80000000000,"disk_used":12000000000,
"sizes":{"workspace":1000,"npm":200,"go_mod":300,"docker_images":5000,"/etc/passwd":1,"tmp":-5},
"sizes_cut":["work","work","bogus"],"actions":4,"unpinned":9,
"act":[{"name":"actions/checkout","ref":"v4","pinned":true},
 {"name":"docker/setup-buildx-action","ref":"` + sha + `","pinned":false},
 {"name":"acme/deploy","ref":"release/v1"},
 {"name":"evil","ref":"v1"},
 {"name":"a/b","ref":"../../x"},
 {"name":"a/b","ref":"v1 && curl x"}],
"pkgs":12,"eco":[{"eco":"npm","pkgs":10,"installs":2,"rx":5000},{"eco":"npm","pkgs":1},{"eco":"evil","pkgs":1},{"eco":"deb","pkgs":2}],
"images":1}}`
	p, ok := ParseProfile(in)
	if !ok {
		t.Fatal("refused")
	}
	if strings.Join(p.Parts, ",") != "inventory" {
		t.Fatalf("parts %v", p.Parts)
	}
	v := p.Inv
	if v == nil || v.FileBytes != 980 || v.RawBytes != 3400 || v.DurMS != 1200 || !v.ScanCut || v.DiskUsed != 12000000000 {
		t.Fatalf("inv %+v", v)
	}
	if len(v.Sizes) != 5 || v.Sizes["tmp"] != 0 || v.Sizes["workspace"] != 1000 || v.CacheBytes() != 500 {
		t.Fatalf("sizes %v", v.Sizes)
	}
	if strings.Join(v.SizesCut, ",") != "work" {
		t.Fatalf("cut %v", v.SizesCut)
	}
	if v.Actions != 4 || v.Unpinned != 4 {
		t.Fatalf("counts %d %d", v.Actions, v.Unpinned)
	}
	var refs []string
	for _, a := range v.Act {
		s := a.Name + "@" + a.Ref
		if a.Pinned {
			s += "!"
		}
		refs = append(refs, s)
	}
	if strings.Join(refs, " ") != "actions/checkout@v4 docker/setup-buildx-action@"+sha+"! acme/deploy@release/v1" {
		t.Fatalf("act %v", refs)
	}
	if len(v.Eco) != 2 || v.Eco[0].Eco != "npm" || v.Eco[0].Pkgs != 10 || v.Eco[0].Rx != 5000 || v.Eco[1].Eco != "deb" {
		t.Fatalf("eco %+v", v.Eco)
	}
	// At most 30 action refs.
	var b strings.Builder
	b.WriteString(`{"v":1,"inv":{"act":[`)
	for i := range 40 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"name":"o/r` + strings.Repeat("x", i) + `","ref":"v1"}`)
	}
	b.WriteString(`]}}`)
	if p, ok = ParseProfile(b.String()); !ok || len(p.Inv.Act) != 30 {
		t.Fatalf("ok=%v act %d", ok, len(p.Inv.Act))
	}
}

// scan_cut is the new name of the inventory flag "the size scan stopped
// at its time budget" (not a cut of inventory.json.gz: files_cut has
// that). The controller reads the old name cut of an older plugin and
// writes only scan_cut.
func TestProfileInventoryScanCut(t *testing.T) {
	for _, in := range []string{
		`{"v":1,"parts":["inventory"],"inv":{"file_bytes":1,"dur_ms":3000,"scan_cut":true,"sizes_cut":["toolcache"]}}`,
		`{"v":1,"parts":["inventory"],"inv":{"file_bytes":1,"dur_ms":3000,"cut":true,"sizes_cut":["toolcache"]}}`,
	} {
		p, ok := ParseProfile(in)
		if !ok || p.Inv == nil || !p.Inv.ScanCut {
			t.Fatalf("%s: %+v", in, p.Inv)
		}
		b, _ := json.Marshal(p.Inv)
		if !strings.Contains(string(b), `"scan_cut":true`) || strings.Contains(string(b), `"cut":`) {
			t.Errorf("%s: %s", in, b)
		}
	}
	p, _ := ParseProfile(`{"v":1,"parts":["inventory"],"inv":{"file_bytes":1}}`)
	if p.Inv.ScanCut {
		t.Error("no flag: scan_cut")
	}
}
