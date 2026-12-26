// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pages

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestEach(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name  string
		next  func(n int) (string, error) // n: the number of the page, from 1
		reads int
		err   error
		text  string
	}{
		{"one page", func(int) (string, error) { return "", nil }, 1, nil, ""},
		{"the last page is the limit", func(n int) (string, error) {
			if n == 5 {
				return "", nil
			}
			return strconv.Itoa(n), nil
		}, 5, nil, ""},
		{"too many pages", func(n int) (string, error) { return strconv.Itoa(n), nil }, 5, ErrIncomplete, "more than 5 pages"},
		{"the same token", func(int) (string, error) { return "a", nil }, 2, ErrIncomplete, "token of page 2 again"},
		{"two tokens in turn", func(n int) (string, error) { return []string{"a", "b"}[n%2], nil }, 3, ErrIncomplete, "token of page 3 again"},
		{"an error of the read", func(int) (string, error) { return "a", boom }, 1, boom, "boom"},
	}
	for _, c := range cases {
		n, last := 0, ""
		err := Each(5, func(tok string) (string, error) {
			if n++; n > 10 {
				t.Fatalf("%s: the read does not stop", c.name)
			}
			if tok != last {
				t.Errorf("%s: page %d got the token %q, want %q", c.name, n, tok, last)
			}
			next, err := c.next(n)
			last = next
			return next, err
		})
		if n != c.reads || !errors.Is(err, c.err) || (err != nil && !strings.Contains(err.Error(), c.text)) {
			t.Errorf("%s: %d reads, error %v; want %d, %v", c.name, n, err, c.reads, c.err)
		}
	}
}

// A guard with no limit stops only at a repeated token.
func TestGuardNoLimit(t *testing.T) {
	var g Guard
	for i := range 3000 {
		if err := g.Next(strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.Next("7"); !errors.Is(err, ErrIncomplete) {
		t.Errorf("a repeated token: %v", err)
	}
}
