// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package consoleapi has the wire types of the JSON API of the console:
// GET /console/api/v1/NAME. The controller fills them, and the CLI and the
// MCP server (jobvm mcp) are clients. So the package has no import of the
// console, and the CLI stays small.
//
// One feature is one Spec (the name, the parameters, the scope) and one
// result struct. The page, the API, the CLI command and the MCP tool use
// the same result: see the table in parity.go and docs/cli.md ("Console, CLI
// and MCP").
package consoleapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jobvm/cli/internal/optimizewire"
)

const (
	// Version is the version of the names and of the results.
	Version = "v1"
	// Path is the address of a feature, before its name.
	Path = "/console/api/" + Version + "/"
	// FaceHeader names the client of a call: "cli" or "mcp". It is a claim
	// of the client.
	FaceHeader = "JobVM-Face"
	// ExcludeHeader has the repositories that the client must not see
	// ("jobvm mcp --exclude"), with commas. The controller removes them
	// before it counts, so a number does not tell that they exist. The list
	// can only hide more than the list of the controller.
	ExcludeHeader = "JobVM-Exclude"
	// MaxBytes is the largest result of the API.
	MaxBytes = 1 << 20
	// MaxMCPBytes is the largest result of an MCP tool.
	MaxMCPBytes = 200 << 10
)

// The scopes of jobvm mcp. Each scope has the rights of the scopes before
// it.
const (
	ScopeRead    = optimizewire.ScopeRead
	ScopePropose = optimizewire.ScopePropose
	// ScopeOperate lets a tool change the install. It is never the default.
	ScopeOperate = "operate"
)

// Scopes are the scopes, the smallest first.
var Scopes = []string{ScopeRead, ScopePropose, ScopeOperate}

// Allows tells if a session with the scope have can use a tool with the
// scope need. An unknown scope allows nothing.
func Allows(have, need string) bool {
	h, n := slices.Index(Scopes, have), slices.Index(Scopes, need)
	return h >= 0 && n >= 0 && h >= n
}

// The types of a parameter.
const (
	String  = "string"
	Integer = "integer"
	Boolean = "boolean"
)

// Param is one parameter of a feature.
type Param struct {
	Name, Type, Description string
	Enum                    []string // the values of a String
	Min, Max                int      // of an Integer; of a String: Max characters (0: 200)
	Default                 string
	Required                bool
	Pattern                 *regexp.Regexp // of a String
}

// Spec is one feature of the API. Scope ScopeRead is a GET. Scope
// ScopeOperate is a POST with a JSON object that has the same parameters.
type Spec struct {
	Name        string
	Description string
	Scope       string
	Params      []Param
	Out         any // the zero value of the result, for the schema
}

// Method is the HTTP method of the feature.
func (s Spec) Method() string {
	if s.Scope == ScopeOperate {
		return "POST"
	}
	return "GET"
}

// Query has the checked parameters of one call.
type Query struct {
	v     map[string]string
	given map[string]bool // the caller gave these; each other one has its default
}

// String returns a parameter, or its default.
func (q Query) String(name string) string { return q.v[name] }

// Int returns an Integer parameter.
func (q Query) Int(name string) int { n, _ := strconv.Atoi(q.v[name]); return n }

// Bool returns a Boolean parameter.
func (q Query) Bool(name string) bool { return q.v[name] == "true" }

// Err makes an error with a code: invalid_argument, not_found, denied,
// conflict, limit, off, not_ready or internal.
func Err(code, format string, a ...any) error {
	return &optimizewire.ToolError{Code: code, Message: fmt.Sprintf(format, a...)}
}

func bad(format string, a ...any) error { return Err("invalid_argument", format, a...) }

func (s Spec) names() string {
	if len(s.Params) == 0 {
		return "it has no parameters"
	}
	var out []string
	for _, p := range s.Params {
		out = append(out, p.Name)
	}
	return "want " + strings.Join(out, ", ")
}

// Parse checks the parameters of a GET. An unknown parameter is an error:
// a filter that has no effect gives a wrong answer.
func (s Spec) Parse(in url.Values) (Query, error) {
	m := map[string]string{}
	for k, v := range in {
		if len(v) != 1 {
			return Query{}, bad("%s: give one value", k)
		}
		m[k] = v[0]
	}
	return s.check(m)
}

// ParseJSON checks the parameters of a POST or of an MCP call.
func (s Spec) ParseJSON(b []byte) (Query, error) {
	if len(strings.TrimSpace(string(b))) == 0 || strings.TrimSpace(string(b)) == "null" {
		b = []byte("{}")
	}
	var in map[string]any
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	if err := d.Decode(&in); err != nil {
		return Query{}, bad("want one JSON object")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return Query{}, bad("want one JSON object")
	}
	m := map[string]string{}
	for k, v := range in {
		i := slices.IndexFunc(s.Params, func(p Param) bool { return p.Name == k })
		if i < 0 {
			return Query{}, bad("no parameter %q: %s", cut(k), s.names())
		}
		typ := s.Params[i].Type
		switch x := v.(type) {
		case nil:
		case string:
			if typ != String {
				return Query{}, bad("%s: want %s", k, typ)
			}
			m[k] = x
		case json.Number:
			if typ != Integer {
				return Query{}, bad("%s: want %s", k, typ)
			}
			m[k] = x.String()
		case bool:
			if typ != Boolean {
				return Query{}, bad("%s: want %s", k, typ)
			}
			m[k] = strconv.FormatBool(x)
		default:
			return Query{}, bad("%s: want %s", k, typ)
		}
	}
	return s.check(m)
}

func cut(s string) string {
	if r := []rune(s); len(r) > 40 {
		return string(r[:40]) + "..."
	}
	return s
}

func (s Spec) check(in map[string]string) (Query, error) {
	for _, k := range slices.Sorted(maps.Keys(in)) {
		if !slices.ContainsFunc(s.Params, func(p Param) bool { return p.Name == k }) {
			return Query{}, bad("no parameter %q: %s", cut(k), s.names())
		}
	}
	q := Query{v: map[string]string{}, given: map[string]bool{}}
	for _, p := range s.Params {
		v := strings.TrimSpace(in[p.Name])
		if v == "" {
			if p.Required {
				return Query{}, bad("%s is required: %s", p.Name, p.Description)
			}
			q.v[p.Name] = p.Default
			continue
		}
		switch p.Type {
		case Integer:
			n, err := strconv.Atoi(v)
			if err != nil || n < p.Min || n > p.Max {
				return Query{}, bad("%s: want a number from %d to %d", p.Name, p.Min, p.Max)
			}
			v = strconv.Itoa(n)
		case Boolean:
			b, err := strconv.ParseBool(v)
			if err != nil {
				return Query{}, bad("%s: want true or false", p.Name)
			}
			v = strconv.FormatBool(b)
		default:
			limit := p.Max
			if limit == 0 {
				limit = 200
			}
			switch {
			case len(p.Enum) > 0 && !slices.Contains(p.Enum, v):
				return Query{}, bad("%s: want one of %s", p.Name, strings.Join(p.Enum, ", "))
			case !utf8.ValidString(v) || utf8.RuneCountInString(v) > limit:
				return Query{}, bad("%s: want at most %d characters", p.Name, limit)
			case p.Pattern != nil && !p.Pattern.MatchString(v):
				return Query{}, bad("%s: the value is not valid (%s)", p.Name, p.Description)
			}
		}
		q.v[p.Name], q.given[p.Name] = v, true
	}
	return q, nil
}

// Values are the parameters that the caller gave, as the query of an address.
// A default is not in them: an older controller refuses a parameter that it
// does not know, and it has its own defaults.
func (q Query) Values() url.Values {
	out := url.Values{}
	for k := range q.given {
		out.Set(k, q.v[k])
	}
	return out
}

// Envelope is the answer of each feature.
type Envelope struct {
	API        string                  `json:"api"`
	APIVersion string                  `json:"api_version"`
	Install    string                  `json:"install"`
	Provenance optimizewire.Provenance `json:"provenance"`
	// SuspiciousContent: a text of the data looks like an instruction for an
	// agent. The names of repositories, workflows, jobs and steps are not
	// trusted.
	SuspiciousContent bool            `json:"suspicious_content"`
	Data              json.RawMessage `json:"data"`
}

// Read tells how good the data is. Each result has it.
type Read struct {
	ReadAt time.Time `json:"read_at"`
	// Errors: a read failed. The values of that read are not known: an empty
	// list or a 0 is then not "none".
	Errors []string `json:"errors,omitempty"`
	// Failures explain Errors: one entry for each cause.
	Failures []Failure `json:"failures,omitempty"`
	// Part tells that the data covers only a part of the period.
	Part string `json:"part,omitempty"`
	// Refreshing: this is the last read, and a new one runs now.
	Refreshing bool   `json:"refreshing,omitempty"`
	Note       string `json:"note,omitempty"`
}

// Failure is the cause of failed reads and the next step.
type Failure struct {
	Text       string   `json:"text"`                 // what is not known, and why
	Permission string   `json:"permission,omitempty"` // the missing permission of the cloud
	Role       string   `json:"role,omitempty"`       // a role that has it
	Next       string   `json:"next,omitempty"`
	Errors     []string `json:"errors"`
}

// SetFailures sets the failures.
func (r *Read) SetFailures(f []Failure) { r.Failures = f }

// Quality returns r: each result has this method.
func (r Read) Quality() Read { return r }

// Result is the data of each feature.
type Result interface{ Quality() Read }

// ErrLimit tells if err is the code limit.
func ErrLimit(err error) bool {
	var te *optimizewire.ToolError
	return errors.As(err, &te) && te.Code == "limit"
}

// JSON is the body of a POST with the parameters.
func (q Query) JSON(s Spec) map[string]any {
	out := map[string]any{}
	for _, p := range s.Params {
		switch v := q.v[p.Name]; {
		case !q.given[p.Name]: // see Values
		case p.Type == Integer:
			out[p.Name] = q.Int(p.Name)
		case p.Type == Boolean:
			out[p.Name] = q.Bool(p.Name)
		default:
			out[p.Name] = v
		}
	}
	return out
}
