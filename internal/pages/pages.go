// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package pages reads the lists that an API gives page by page. Each loop
// has a limit of pages and stops at a repeated token. A list that is not
// complete is always an error, never a silent short list.
package pages

import (
	"errors"
	"fmt"
)

// ErrIncomplete is the error of a list that is not complete.
var ErrIncomplete = errors.New("the list is not complete")

// Guard checks the page tokens of one list. The zero value has no limit
// of pages, but it stops at a repeated token.
type Guard struct {
	Most int // the most pages; 0: no limit
	n    int
	seen map[string]bool
}

// Next checks the token of the next page. The caller calls it after each
// page. "" is the end of the list and gives no error.
func (g *Guard) Next(tok string) error {
	g.n++
	switch {
	case tok == "":
		return nil
	case g.seen[tok]:
		return fmt.Errorf("%w: the API gave the token of page %d again", ErrIncomplete, g.n)
	case g.Most > 0 && g.n >= g.Most:
		return fmt.Errorf("%w: it has more than %d pages", ErrIncomplete, g.Most)
	}
	if g.seen == nil {
		g.seen = map[string]bool{}
	}
	g.seen[tok] = true
	return nil
}

// Each calls read for each page, at most most times. read gets the token
// of the page ("": the first page) and returns the token of the next page
// ("": the list ends).
func Each(most int, read func(tok string) (next string, err error)) error {
	g := Guard{Most: most}
	for tok := ""; ; {
		next, err := read(tok)
		if err != nil {
			return err
		}
		if err := g.Next(next); err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		tok = next
	}
}
