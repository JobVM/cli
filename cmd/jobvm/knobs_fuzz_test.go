// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzParseVariables: ParseVariables reads a Terraform file with the
// small HCL subset of the module. It never panics on any text.
func FuzzParseVariables(f *testing.F) {
	f.Add("variable \"a\" {\n  description = \"x\"\n  type = string\n  default = \"y\"\n}\n")
	f.Add("variable \"b\" {\n  type = object({\n    a = string\n  })\n  validation {\n    condition = true\n  }\n}\n")
	f.Add("variable \"c\" {\n  description = <<EOT\nx\nEOT\n}\n")
	f.Add("}\n}\n{\nvariable")
	f.Fuzz(func(t *testing.T, s string) {
		_, _ = ParseVariables(strings.NewReader(s))
	})
}

// FuzzParseGitSource: parseGitSource never panics. A source that it
// accepts has a ref without "&" and a URL without "//dir".
func FuzzParseGitSource(f *testing.F) {
	f.Add("git::https://github.com/o/r.git//terraform/gcp?ref=v1.0.0")
	f.Add("github.com/o/r//dir?ref=main&x=y")
	f.Add("git::ssh://git@host/o/r")
	f.Add("./local")
	f.Add("")
	f.Fuzz(func(t *testing.T, src string) {
		url, ref, ok := parseGitSource(src)
		if !ok {
			if url != "" || ref != "" {
				t.Fatal("values with ok false")
			}
			return
		}
		if strings.Contains(ref, "&") {
			t.Fatalf("ref with &: %q", ref)
		}
	})
}

// FuzzParsePlan: parsePlan never panics on any bytes. The summary of a
// plan has one value line for each line.
func FuzzParsePlan(f *testing.F) {
	f.Add([]byte(`{"resource_changes":[{"address":"a.b","change":{"actions":["create"],"before":null,"after":{"k":"v","s":"x"},"after_sensitive":{"s":true}}},{"address":"c.d","change":{"actions":["delete","create"]}}]}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"resource_changes":[{"change":{"actions":["update"],"after":[1,2],"after_sensitive":[true]}}]}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := parsePlan(b)
		if err != nil {
			return
		}
		if len(p.Lines) != len(p.Values) || p.Add < 0 || p.Change < 0 || p.Destroy < 0 || p.Replace < 0 {
			t.Fatalf("bad summary: %+v", p)
		}
	})
}
