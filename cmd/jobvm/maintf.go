// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// tfValues are the install values of the module block of a main.tf that
// jobvm init or jobvm install wrote. "": main.tf has no literal value.
type tfValues struct {
	Project, Region, Name string
}

var (
	reTFModule  = regexp.MustCompile(`^module\s+"jobvm"\s*\{`)
	reTFHeredoc = regexp.MustCompile(`^<<-?([A-Za-z_][A-Za-z0-9_-]*)[ \t]*\r?\n`)
	reTFProject = regexp.MustCompile(`(?m)^\s*project_id\s*=\s*"([^"]+)"`)
	reTFRegion  = regexp.MustCompile(`(?m)^\s*region\s*=\s*"([^"]+)"`)
	reTFName    = regexp.MustCompile(`(?m)^\s*name\s*=\s*"([^"]+)"`)
)

// mainTFValues reads project_id, region and name of the module "jobvm"
// block. When the block does not set name, Name is the module default
// "jobvm". With no module "jobvm" block, all values are "". A name or a
// region inside a nested value, for example a worker_pools entry, does
// not count.
func mainTFValues(mainTF string) tfValues {
	block := moduleBlock(mainTF)
	if block == "" {
		return tfValues{}
	}
	get := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(block); m != nil && !strings.Contains(m[1], "${") && !strings.Contains(m[1], "%{") {
			return strings.TrimSpace(m[1])
		}
		return ""
	}
	v := tfValues{Project: get(reTFProject), Region: get(reTFRegion), Name: get(reTFName)}
	if v.Name == "" && !regexp.MustCompile(`(?m)^\s*name\s*=`).MatchString(block) {
		v.Name = "jobvm"
	}
	return v
}

// moduleBlock returns the top level of the module "jobvm" block
// (topLevelHCL), or "" with no such block. A block in a comment or in a
// heredoc does not count.
func moduleBlock(mainTF string) string {
	depth := 0
	for i := 0; i < len(mainTF); {
		if depth == 0 && (i == 0 || mainTF[i-1] == '\n') {
			if m := reTFModule.FindString(mainTF[i:]); m != "" {
				return topLevelHCL(mainTF[i+len(m):])
			}
		}
		n, _ := hclTokenLen(mainTF[i:])
		if n == 1 {
			switch mainTF[i] {
			case '{', '[', '(':
				depth++
			case '}', ']', ')':
				depth = max(depth-1, 0)
			}
		}
		i += n
	}
	return ""
}

// hclTokenLen returns the length of the string, the comment or the heredoc
// at the start of s, or 1 for another character. skip: the token is a
// comment or a heredoc.
func hclTokenLen(s string) (n int, skip bool) {
	switch {
	case s[0] == '"':
		return hclStringLen(s), false
	case s[0] == '#' || strings.HasPrefix(s, "//"):
		if n = strings.IndexByte(s, '\n'); n < 0 {
			n = len(s)
		}
		return n, true
	case strings.HasPrefix(s, "/*"):
		if e := strings.Index(s[2:], "*/"); e >= 0 {
			return e + 4, true
		}
		return len(s), true
	case strings.HasPrefix(s, "<<"):
		if n = heredocLen(s); n > 0 {
			return n, true
		}
	}
	return 1, false
}

// topLevelHCL returns the text of an HCL block body up to its closing
// brace, without the comments, the heredocs and the content of nested
// braces, brackets and parentheses. s starts after the opening brace.
func topLevelHCL(s string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); {
		n, skip := hclTokenLen(s[i:])
		keep := depth == 0 && !skip
		switch c := s[i]; {
		case n > 1 || skip:
		case c == '{' || c == '[' || c == '(':
			keep = false
			depth++
		case c == '}' || c == ']' || c == ')':
			if depth == 0 {
				return b.String()
			}
			keep = false
			depth--
		}
		if keep {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// heredocLen returns the length of the heredoc at the start of s, up to
// the end of its marker line (without the newline). 0: no heredoc.
func heredocLen(s string) int {
	m := reTFHeredoc.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n := len(m[0])
	for n < len(s) {
		line, _, more := strings.Cut(s[n:], "\n")
		n += len(line)
		if !more || strings.TrimSpace(line) == m[1] {
			break
		}
		n++
	}
	return n
}

// hclStringLen returns the length of the quoted string at the start of s,
// with its quotes. A "${" or "%{" template can hold more strings.
func hclStringLen(s string) int {
	depth := 0 // the open braces of a template
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && depth == 0:
			i++
		case c == '"' && depth == 0:
			return i + 1
		case c == '"':
			i += hclStringLen(s[i:]) - 1
		case depth == 0 && (strings.HasPrefix(s[i:], "$${") || strings.HasPrefix(s[i:], "%%{")):
			i += 2
		case depth == 0 && (strings.HasPrefix(s[i:], "${") || strings.HasPrefix(s[i:], "%{")):
			depth++
			i++
		case c == '{' && depth > 0:
			depth++
		case c == '}' && depth > 0:
			depth--
		}
	}
	return len(s)
}

// readMainTF returns the values of dir/main.tf. ok is false when dir is
// empty or the file cannot be read.
func readMainTF(dir string) (tfValues, bool) {
	if dir == "" {
		return tfValues{}, false
	}
	b, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		return tfValues{}, false
	}
	return mainTFValues(string(b)), true
}

// fillFromMainTF sets the project, the region and the name of the doctor
// from dir/main.tf, for each flag that the user did not set (set has the
// names of the flags on the command line). An explicit flag always wins.
// A main.tf value replaces an env value and the default. The result is a
// note that names main.tf and the values from it; "" when none changed.
func fillFromMainTF(c *common, set map[string]bool, dir string) string {
	v, ok := readMainTF(dir)
	if !ok {
		return ""
	}
	var used []string
	for _, f := range []struct {
		flag string
		dst  *string
		val  string
	}{{"project", &c.project, v.Project}, {"region", &c.region, v.Region}, {"name", &c.name, v.Name}} {
		if set[f.flag] || f.val == "" || f.val == *f.dst {
			continue
		}
		*f.dst = f.val
		used = append(used, "--"+f.flag+" "+f.val)
	}
	if len(used) == 0 {
		return ""
	}
	return "read from " + filepath.Join(dir, "main.tf") + ": " + strings.Join(used, ", ")
}
