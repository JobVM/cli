// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The eBPF plugin has a copy of the host list, the buckets and the
// suffix lists (ebpf/internal/hostgroup). Both lists must be the same: a change is a
// change of the disclosure (docs/telemetry.md).
func TestEBPFHostGroupsMatch(t *testing.T) {
	b, err := os.ReadFile("../../../ebpf/internal/hostgroup/hostgroup.go")
	if err != nil {
		t.Skipf("no ebpf module in this checkout: %v", err)
	}
	src := string(b)
	i := strings.Index(src, "var Hosts = []string{")
	if i < 0 {
		t.Fatal("no Hosts list in the ebpf copy")
	}
	j := strings.Index(src[i:], "\n}")
	if j < 0 {
		t.Fatal("no end of the Hosts list")
	}
	var got []string
	for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(src[i:i+j], -1) {
		got = append(got, m[1])
	}
	want := slices.Clone(EcosystemHosts)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("ebpf host list %v\nvendortel list %v", got, want)
	}
	for _, c := range []string{HostOtherPublic, HostPrivate, HostCloudProvider} {
		if !strings.Contains(src, `"`+c+`"`) {
			t.Errorf("bucket %q not in the ebpf copy", c)
		}
	}
	for _, s := range append(slices.Clone(cloudSuffixes), internalSuffixes...) {
		if !strings.Contains(src, `"`+s+`"`) {
			t.Errorf("suffix %q not in the ebpf copy", s)
		}
	}
}

func TestValidHostClass(t *testing.T) {
	for _, g := range []string{"registry.npmjs.org", HostOtherPublic, HostPrivate, HostCloudProvider} {
		if !ValidHostClass(g) {
			t.Errorf("%q not valid", g)
		}
	}
	for _, g := range []string{"", "acme.example", "github.com.evil.io"} {
		if ValidHostClass(g) {
			t.Errorf("%q valid", g)
		}
	}
}
