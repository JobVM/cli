// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package textcut

import "strings"

// Sentences cuts a text after each sentence: at ". " with a capital letter
// behind it. Text in parentheses stays in its sentence.
func Sentences(s string) []string { return split(s, '.') }

// Clauses cuts a text at each "; " that is not in parentheses.
func Clauses(s string) []string { return split(s, ';') }

func split(s string, mark byte) (out []string) {
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '(':
			depth++
		case c == ')':
			depth = max(0, depth-1)
		case c == mark && depth == 0 && i+2 < len(s) && s[i+1] == ' ' && (mark != '.' || s[i+2] >= 'A' && s[i+2] <= 'Z'):
			out = append(out, strings.TrimSpace(s[start:i+1]))
			start = i + 1
		}
	}
	if t := strings.TrimSpace(s[start:]); t != "" {
		out = append(out, t)
	}
	return out
}
