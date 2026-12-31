// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package jsonguard limits the shape of a JSON document before a decode.
//
// The controller reads files that a job can write (the per-job files of
// the profiles bucket). A small file can hold millions of empty objects,
// and a gzip file of some KiB can hold many MiB of JSON. A decode of such
// a file can use all the memory of the controller (F-07 of
// the security review of 2026-11-27). The guard counts the
// bytes, the nesting depth, the objects and arrays, and the values as the
// bytes pass. It stops at the first limit, before encoding/json keeps the
// values in memory.
package jsonguard

import (
	"errors"
	"fmt"
	"io"
)

// ErrLimit tells that a document passes a limit.
var ErrLimit = errors.New("jsonguard: the JSON passes a limit")

// Limits are the limits of one document. A zero field means no limit.
type Limits struct {
	// MaxBytes is the largest document.
	MaxBytes int64
	// MaxDepth is the deepest nesting of objects and arrays.
	MaxDepth int
	// MaxContainers is the largest number of objects and arrays.
	MaxContainers int
	// MaxValues is the largest number of values: each object, array and
	// element or member after the first counts one.
	MaxValues int
}

// scanner keeps the state of the scan between reads.
type scanner struct {
	l                 Limits
	n                 int64
	depth, containers int
	values            int
	inString, escape  bool
}

func (s *scanner) scan(p []byte) error {
	s.n += int64(len(p))
	if s.l.MaxBytes > 0 && s.n > s.l.MaxBytes {
		return fmt.Errorf("%w: more than %d bytes", ErrLimit, s.l.MaxBytes)
	}
	for _, c := range p {
		if s.inString {
			switch {
			case s.escape:
				s.escape = false
			case c == '\\':
				s.escape = true
			case c == '"':
				s.inString = false
			}
			continue
		}
		switch c {
		case '"':
			s.inString = true
		case '{', '[':
			s.depth++
			s.containers++
			s.values++
			if s.l.MaxDepth > 0 && s.depth > s.l.MaxDepth {
				return fmt.Errorf("%w: nesting deeper than %d", ErrLimit, s.l.MaxDepth)
			}
			if s.l.MaxContainers > 0 && s.containers > s.l.MaxContainers {
				return fmt.Errorf("%w: more than %d objects and arrays", ErrLimit, s.l.MaxContainers)
			}
		case '}', ']':
			s.depth--
			if s.depth < 0 {
				return fmt.Errorf("%w: unexpected closing bracket", ErrLimit)
			}
		case ',':
			s.values++
		}
		if s.l.MaxValues > 0 && s.values > s.l.MaxValues {
			return fmt.Errorf("%w: more than %d values", ErrLimit, s.l.MaxValues)
		}
	}
	return nil
}

// Check checks a full document.
func Check[T ~string | ~[]byte](doc T, l Limits) error {
	s := &scanner{l: l}
	return s.scan([]byte(doc))
}

// reader passes the bytes of r and scans them.
type reader struct {
	r   io.Reader
	s   scanner
	err error
}

// NewReader returns a reader that gives the bytes of r. A read that
// passes a limit returns an error that wraps ErrLimit, and each later read
// returns the same error.
func NewReader(r io.Reader, l Limits) io.Reader {
	return &reader{r: r, s: scanner{l: l}}
}

func (g *reader) Read(p []byte) (int, error) {
	if g.err != nil {
		return 0, g.err
	}
	n, err := g.r.Read(p)
	if serr := g.s.scan(p[:n]); serr != nil {
		g.err = serr
		return 0, serr
	}
	return n, err
}
