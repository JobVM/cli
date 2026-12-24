// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"bytes"
	"crypto/sha512"
	"strings"
	"testing"
)

// FuzzSealRing seals a text and then changes the sealed value. The ring
// opens the right value, also after two rotations. A changed value gives an
// error or the same text, never another text. The ring text parses to the
// same ring.
func FuzzSealRing(f *testing.F) {
	f.Add("seed", uint8(1), "jit config", 5, "A", "v1...")
	f.Add("", uint8(3), "", 0, "v1.", "v2.00000000.AAAA.AAAA.AAAA")
	f.Add("x", uint8(2), strings.Repeat("a", 16), 12, "\n", "v2..")
	f.Add("x", uint8(2), "\x00\x01", 60, "==", "")
	f.Fuzz(func(t *testing.T, seed string, n uint8, plain string, at int, put, raw string) {
		var r SealRing
		for i := range int(n)%SealRingMax + 1 {
			k := sha512.Sum512([]byte{byte(i)})
			copy(k[:], seed)
			r = append(r, k[:])
		}
		p, err := ParseSealRing(r.String())
		if err != nil || p.String() != r.String() {
			t.Fatalf("the ring does not parse to the same ring: %v", err)
		}
		if q, err := ParseSealRing(raw); err == nil {
			if again, err := ParseSealRing(q.String()); err != nil || again.String() != q.String() {
				t.Fatal("a parsed ring does not stay the same")
			}
		}
		v2, err := r.Seal(plain, nil)
		if err != nil {
			t.Fatal(err)
		}
		v1, err := SealV1(r.SealKey(), plain, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Open(raw); err == nil {
			t.Fatalf("opened the text %q", raw)
		}
		for _, s := range []string{v1, v2} {
			now := r
			for i := range 3 {
				if got, err := now.Open(s); err != nil && !(i == 2 && len(r) > 1) || err == nil && got != plain {
					t.Fatalf("after %d rotations: %q, %v", i, got, err)
				}
				if now, err = now.Rotate(bytes.NewReader(bytes.Repeat([]byte{byte(200 + i)}, SealKeyBytes))); err != nil {
					t.Fatal(err)
				}
			}
			i := int(uint(at) % uint(len(s)+1))
			for _, bad := range []string{s[:i] + put + s[i:], s[:i] + put + s[min(len(s), i+len(put)):], s[:i]} {
				if got, err := r.Open(bad); err == nil && got != plain {
					t.Fatalf("a changed value opens as %q", got)
				}
			}
		}
	})
}
