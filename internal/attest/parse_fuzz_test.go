// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package attest

import (
	"bytes"
	"compress/gzip"
	"regexp"
	"sort"
	"testing"
	"unicode/utf8"
)

func fuzzGz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

// FuzzParseFlows: ParseFlows never panics on any bytes. A result is
// sorted, has at most MaxNetwork items, and each item has a valid port
// and a host or an address.
func FuzzParseFlows(f *testing.F) {
	f.Add(fuzzGz(`{"host":"example.com.","addr":"::ffff:1.2.3.4","port":443,"result":"failed"}` + "\n" + `{"addr":"10.0.0.1","port":80}` + "\n"))
	f.Add(fuzzGz("not json\n{\"port\":0}\n{\"cut\":true,\"port\":1,\"host\":\"a\"}\n"))
	f.Add(fuzzGz(""))
	f.Add([]byte("not gzip"))
	f.Fuzz(func(t *testing.T, b []byte) {
		out, dropped, err := ParseFlows(b)
		if err != nil {
			return
		}
		if dropped < 0 || len(out) > MaxNetwork {
			t.Fatalf("bad count: %d items, %d dropped", len(out), dropped)
		}
		if !sort.SliceIsSorted(out, func(i, j int) bool {
			a, b := out[i], out[j]
			if a.Hostname != b.Hostname {
				return a.Hostname < b.Hostname
			}
			if a.IP != b.IP {
				return a.IP < b.IP
			}
			return a.Port < b.Port
		}) {
			t.Fatal("result not sorted")
		}
		for _, n := range out {
			if n.Port <= 0 || n.Port > 65535 || (n.Hostname == "" && n.IP == "") || n.Connections < 1 || n.Failed > n.Connections {
				t.Fatalf("bad item: %+v", n)
			}
		}
	})
}

var fuzzDigestRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// FuzzParseSubjects: ParseSubjects never panics. Each subject has a
// sha256 digest and a valid name, and the count has a limit.
func FuzzParseSubjects(f *testing.F) {
	d := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	f.Add([]byte(d + "  a.txt\n" + d + " *b.bin\r\n"))
	f.Add([]byte("bad line\n\n"))
	f.Add([]byte(d + "  \x00\n"))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, b []byte) {
		out, dropped := ParseSubjects(b)
		if dropped < 0 || len(out) > MaxSubjects {
			t.Fatalf("bad count: %d items, %d dropped", len(out), dropped)
		}
		for _, r := range out {
			if !fuzzDigestRe.MatchString(r.Digest["sha256"]) || r.Name == "" || len(r.Name) > maxName || !utf8.ValidString(r.Name) || !printable(r.Name) {
				t.Fatalf("bad subject: %+v", r)
			}
		}
	})
}
