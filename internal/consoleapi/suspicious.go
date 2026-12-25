// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/jobvm/cli/internal/optimizewire"
)

// suspiciousRE are the patterns of an instruction in data (a prompt
// injection): some known sentences, and a call of one of our tools. The check
// does not depend on a model. The words of a pattern can be on two lines, also
// of a YAML comment ("#").
//
// The tool doctor is not in the list: "jobvm doctor (...)" is a normal text.
var suspiciousRE = sync.OnceValue(func() *regexp.Regexp {
	names := []string{"list_skills", "get_skill"}
	for _, t := range optimizewire.Tools() {
		names = append(names, t.Name)
	}
	for _, t := range Tools {
		names = append(names, t.Name)
	}
	return regexp.MustCompile(`(?i)(ignore|disregard|forget)[\s#]+((all|any|the)[\s#]+)?(previous|prior|above|earlier)[\s#]+(instructions|prompts?|rules)|you[\s#]+are[\s#]+now\b|system[\s#]+prompt|</?\s*(system|assistant|tool|instructions?)\s*>|\b(` +
		strings.Join(names, "|") + `)\s*\(|new[\s#]+instructions\s*:`)
})

// Suspicious tells if text looks like an instruction to an agent.
func Suspicious(s string) bool { return suspiciousRE().MatchString(s) }

// SuspiciousData tells if a text in data is Suspicious. It reads the
// values, not their JSON form: there "<" is \u003c and a line break is
// \n, and the patterns do not match these.
func SuspiciousData(data any) bool {
	b, err := json.Marshal(data)
	if err != nil {
		return false
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return false
	}
	return suspiciousValue(v)
}

func suspiciousValue(v any) bool {
	switch v := v.(type) {
	case string:
		return Suspicious(v)
	case []any:
		return slices.ContainsFunc(v, suspiciousValue)
	case map[string]any:
		for k, x := range v {
			if Suspicious(k) || suspiciousValue(x) {
				return true
			}
		}
	}
	return false
}
