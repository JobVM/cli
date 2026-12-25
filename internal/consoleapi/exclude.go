// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/jobvm/cli/internal/optimizewire"
)

// The limits of an exclude list of a client.
const (
	MaxExclude     = 500 // names
	maxExcludeName = 300 // bytes of one name
	// maxExcludeSize is the size of the list in bytes: each result is searched
	// for each name.
	maxExcludeSize = 32 << 10
)

var excludeNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)

// ParseExclude reads the exclude list of a client: comma lists of owner/name.
// A bad name or a list that is too long is an error. The list is never cut:
// a cut list shows the names that it lost. The error does not have the name.
func ParseExclude(values ...string) ([]string, error) {
	var out []string
	size := 0
	for _, v := range values {
		if size += len(v); size > maxExcludeSize {
			return nil, Err("invalid_argument", "the exclude list is too long: want at most %d names and %d bytes", MaxExclude, maxExcludeSize)
		}
		for s := range strings.SplitSeq(v, ",") {
			if s = strings.TrimSpace(s); s == "" {
				continue
			}
			if len(s) > maxExcludeName || !excludeNameRE.MatchString(s) {
				return nil, Err("invalid_argument", "the exclude list: name %d is not owner/name", len(out)+1)
			}
			if len(out) == MaxExclude {
				return nil, Err("invalid_argument", "the exclude list has more than %d names", MaxExclude)
			}
			out = append(out, s)
		}
	}
	return out, nil
}

// Exclude removes the data of the repositories of list from the JSON data of
// a result:
//
//   - an element of a list whose "repo" is in the list;
//   - an element of a list with the "job_id" of a removed element;
//   - an element of a list, or the data itself, about a job with no known
//     repository: nobody can tell if the list has it;
//   - a text that names a repository of the list, in each other place.
//
// found is false when the data itself is about such a repository (one job).
// The function does not change the sums and the counts. The feature removes the
// repositories before it counts, or it says that they are in the sums.
func Exclude(data json.RawMessage, list []string) (out json.RawMessage, found bool, err error) {
	if len(list) == 0 {
		return data, true, nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, false, err
	}
	x := excluder{list: list, jobs: map[string]bool{}, known: map[string]bool{}, re: excludeRE(list)}
	x.find(v)
	if x.gone(v) {
		return nil, false, nil
	}
	out, err = json.Marshal(x.clean(v))
	return out, true, err
}

// excludeRE finds the names of list in a text: also in a path, in an address
// ("https://github.com/acme/web/actions"), in an image name, and with an
// encoded slash ("acme%2Fweb"). It does not find a longer name: "acme/web2",
// "acme/web-2" or "xacme/web". "acme/web.js" loses its first part: a name
// that ends in ".js" and the file web.js look the same.
func excludeRE(list []string) *regexp.Regexp {
	var alt []string
	for _, r := range list {
		var parts []string
		// A setting can have each byte, and a regexp takes only UTF-8.
		for _, p := range strings.Split(strings.ToValidUTF8(r, "\uFFFD"), "/") {
			parts = append(parts, regexp.QuoteMeta(p))
		}
		alt = append(alt, strings.Join(parts, `(?:\\?/|%(?:25)*2f)`))
	}
	// A name after an encoded slash has the letter F before it.
	return regexp.MustCompile(`(?i)(^|%(?:25)*2f|[^a-z0-9_.-])(?:` + strings.Join(alt, "|") + `)($|[^a-z0-9_-])`)
}

// hide replaces each name of the list. Two names with one character between
// them need two runs.
func hide(re *regexp.Regexp, s string) string {
	const with = "${1}[excluded repository]${2}"
	return re.ReplaceAllString(re.ReplaceAllString(s, with), with)
}

// ExcludeText is s without the names of the repositories of list.
func ExcludeText(s string, list []string) string {
	if len(list) == 0 {
		return s
	}
	return hide(excludeRE(list), s)
}

// ExcludeErr is err without the names of the repositories of list. The code
// of the error stays.
func ExcludeErr(err error, list []string) error {
	if err == nil || len(list) == 0 {
		return err
	}
	text := ExcludeText(err.Error(), list)
	if text == err.Error() {
		return err
	}
	var te *optimizewire.ToolError
	if errors.As(err, &te) {
		x := *te
		x.Message = ExcludeText(te.Message, list)
		return &x
	}
	return errors.New(text)
}

// ExcludeNames replaces the names of the repositories of list in each text of
// data. It removes no element.
func ExcludeNames(data json.RawMessage, list []string) (json.RawMessage, error) {
	if len(list) == 0 {
		return data, nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	re := excludeRE(list)
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			return hide(re, v)
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		case map[string]any:
			for k, x := range v {
				v[k] = walk(x)
			}
		}
		return v
	}
	return json.Marshal(walk(v))
}

type excluder struct {
	list []string
	jobs map[string]bool // of a repository of the list
	// known are the jobs with a repository.
	known map[string]bool
	re    *regexp.Regexp
}

func (x *excluder) repo(m map[string]any) bool {
	r, _ := m["repo"].(string)
	return optimizewire.RepoIn(x.list, r)
}

func jobID(m map[string]any) string {
	switch v := m["job_id"].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

func (x *excluder) find(v any) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			x.find(e)
		}
	case map[string]any:
		if id := jobID(v); id != "" && id != "0" {
			if x.repo(v) {
				x.jobs[id] = true
			}
			if r, _ := v["repo"].(string); r != "" {
				x.known[id] = true
			}
		}
		for _, e := range v {
			x.find(e)
		}
	}
}

func (x *excluder) gone(v any) bool {
	switch v := v.(type) {
	case string:
		return optimizewire.RepoIn(x.list, v)
	case map[string]any:
		id := jobID(v)
		return x.repo(v) || x.jobs[id] || id != "" && id != "0" && !x.known[id]
	}
	return false
}

func (x *excluder) clean(v any) any {
	switch v := v.(type) {
	case string:
		return hide(x.re, v)
	case []any:
		out := make([]any, 0, len(v))
		for _, e := range v {
			if !x.gone(e) {
				out = append(out, x.clean(e))
			}
		}
		return out
	case map[string]any:
		for k, e := range v {
			if x.re.MatchString(k) {
				delete(v, k)
				continue
			}
			if m, ok := e.(map[string]any); ok && x.gone(m) {
				delete(v, k)
				continue
			}
			v[k] = x.clean(e)
		}
	}
	return v
}
