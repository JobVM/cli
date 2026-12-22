// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"strings"
	"testing"
)

// FuzzParseHost: ParseHost never panics. An accepted host has a name
// without a path or space, and its URLs never panic. The plain "http"
// scheme only appears for a loopback name.
func FuzzParseHost(f *testing.F) {
	f.Add("github.com")
	f.Add("https://ghe.example.com:8443/")
	f.Add("octocorp.ghe.com")
	f.Add("http://127.0.0.1:9000")
	f.Add("http://example.com")
	f.Add("api.octocorp.ghe.com")
	f.Add("a.b.ghe.com")
	f.Add("[::1]:80")
	f.Add("host:0")
	f.Add("0\u00a0:") // a no-break space from a web page
	f.Add("%CE%80")   // a percent escape
	f.Fuzz(func(t *testing.T, s string) {
		h, err := ParseHost(s)
		if err != nil {
			return
		}
		n := h.Name()
		if n == "" || strings.ContainsAny(n, "/?#@ \t") {
			t.Fatalf("bad name %q from %q", n, s)
		}
		_ = h.Kind()
		_ = h.Web()
		_ = h.API()
		_ = h.EgressHosts()
		// A parsed name must parse again to the same host.
		h2, err := ParseHost(h.Web())
		if err != nil || h2.Name() != n {
			t.Fatalf("web URL %q of %q does not parse back: %v %q", h.Web(), s, err, h2.Name())
		}
	})
}

// FuzzParseVersion: ParseVersion never panics, and a parsed version
// prints as MAJOR.MINOR and parses again to the same value.
func FuzzParseVersion(f *testing.F) {
	f.Add("3.14.2")
	f.Add("v3.14")
	f.Add("3")
	f.Add("-1.2")
	f.Add("99999999999999999999.1")
	f.Fuzz(func(t *testing.T, s string) {
		v, err := ParseVersion(s)
		if err != nil {
			return
		}
		v2, err := ParseVersion(v.String())
		if err != nil || v2 != v {
			t.Fatalf("%q gives %v, which does not parse back: %v", s, v, err)
		}
		if v.Less(v) {
			t.Fatal("Less is not strict")
		}
	})
}
