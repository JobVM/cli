// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jsonguard

import (
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

// FuzzGuard: Check and NewReader give the same answer for each document,
// also when the reader gets the bytes in small parts (the scan keeps its
// state between reads), and never panic. An error always wraps ErrLimit.
func FuzzGuard(f *testing.F) {
	f.Add([]byte(`{"a":[1,2],"b":{"c":"x"}}`), uint8(7))
	f.Add([]byte(`{"s":"[[[[\"]]]"}`), uint8(1))
	f.Add([]byte(`[[[[1]]]]`), uint8(3))
	f.Add([]byte(`[{},{},{},{},{}]`), uint8(2))
	f.Add([]byte(`"\\\\\"[[[["`), uint8(1))
	f.Add([]byte(`]]]]{{`), uint8(5))
	f.Fuzz(func(t *testing.T, doc []byte, chunk uint8) {
		l := Limits{MaxBytes: 256, MaxDepth: 3, MaxContainers: 4, MaxValues: 6}
		cerr := Check(doc, l)
		var r io.Reader = &chunkReader{b: doc, n: int(chunk%16) + 1}
		r = NewReader(iotest.HalfReader(r), l)
		_, rerr := io.ReadAll(r)
		if (cerr == nil) != (rerr == nil) {
			t.Fatalf("Check %v, reader %v", cerr, rerr)
		}
		if cerr != nil && !errors.Is(cerr, ErrLimit) {
			t.Fatalf("Check error %v does not wrap ErrLimit", cerr)
		}
		if rerr != nil && !errors.Is(rerr, ErrLimit) {
			t.Fatalf("reader error %v does not wrap ErrLimit", rerr)
		}
	})
}

// chunkReader gives at most n bytes for each read.
type chunkReader struct {
	b []byte
	n int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.b) == 0 {
		return 0, io.EOF
	}
	k := min(c.n, len(p), len(c.b))
	copy(p, c.b[:k])
	c.b = c.b[k:]
	return k, nil
}
