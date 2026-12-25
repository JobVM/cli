// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"encoding/json"
	"errors"
	"flag"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/optimizewire"
)

var update = flag.Bool("update", false, "write the parity table into docs/cli.md")

func code(err error) string {
	var te *optimizewire.ToolError
	if errors.As(err, &te) {
		return te.Code
	}
	return ""
}

func TestParse(t *testing.T) {
	q, err := JobsSpec.Parse(url.Values{"repo": {" acme/web "}, "limit": {"7"}})
	if err != nil || q.String("repo") != "acme/web" || q.Int("limit") != 7 || q.String("view") != "all" || q.String("since") != "" {
		t.Errorf("%v %v", q, err)
	}
	for _, in := range []string{"limit=0", "limit=201", "limit=x", "view=nope", "repo=a&repo=b", "repos=a", "repo=" + strings.Repeat("x", 201), "repo=%ff"} {
		v, _ := url.ParseQuery(in)
		if _, err := JobsSpec.Parse(v); code(err) != "invalid_argument" {
			t.Errorf("%s: %v", in, err)
		}
	}
	if _, err := JobSpec.Parse(url.Values{}); code(err) != "invalid_argument" {
		t.Errorf("no id: %v", err)
	}
	if q, err := JobsSpec.ParseJSON([]byte(`{"limit": 7, "repo": null}`)); err != nil || q.Int("limit") != 7 {
		t.Errorf("%v %v", q, err)
	}
	for _, in := range []string{`{"limit":"7"}`, `{"repo":1}`, `{"repo":["a"]}`, `{"x":1}`, `[]`, `{} {}`, `{"limit":7.5}`} {
		if _, err := JobsSpec.ParseJSON([]byte(in)); code(err) != "invalid_argument" {
			t.Errorf("%s: %v", in, err)
		}
	}
}

func TestAllows(t *testing.T) {
	for _, x := range []struct {
		have, need string
		want       bool
	}{{ScopeRead, ScopeRead, true}, {ScopeRead, ScopeOperate, false}, {ScopePropose, ScopeOperate, false}, {ScopeOperate, ScopePropose, true}, {"", ScopeRead, false}, {ScopeOperate, "admin", false}} {
		if Allows(x.have, x.need) != x.want {
			t.Errorf("%+v", x)
		}
	}
}

func TestExclude(t *testing.T) {
	in := `{"n": 12345678901234567890, "null": null, "jobs": [
	  {"job_id": "1", "repo": "acme/web", "why": "see acme/Secret, acme/secret and acme/secret-2"},
	  {"job_id": "2", "repo": "ACME/secret"}],
	  "events": [{"job_id": "2", "text": "x"}, {"job_id": "1"}],
	  "repos": ["acme/secret", "acme/web"], "by": {"acme/secret": 1, "acme/web": 2}, "one": {"repo": "acme/secret"}}`
	b, ok, err := Exclude(json.RawMessage(in), []string{"acme/secret"})
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	want := `{"by":{"acme/web":2},"events":[{"job_id":"1"}],"jobs":[{"job_id":"1","repo":"acme/web","why":"see [excluded repository], [excluded repository] and acme/secret-2"}],"n":12345678901234567890,"null":null,"repos":["acme/web"]}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	if _, ok, _ := Exclude(json.RawMessage(`{"repo":"acme/secret"}`), []string{"acme/secret"}); ok {
		t.Error("one job of an excluded repository is there")
	}
}

// TestSpecs: the names, the tools and the schemas fit together.
func TestSpecs(t *testing.T) {
	inTool := map[string]bool{}
	names := map[string]bool{}
	for _, o := range optimizewire.Tools() {
		names[o.Name] = true
	}
	for _, tool := range Tools {
		if names[tool.Name] {
			t.Errorf("two tools %q", tool.Name)
		}
		names[tool.Name] = true
		if len(tool.Text()) > 1500 {
			t.Errorf("%s: the description has %d characters", tool.Name, len(tool.Text()))
		}
		for _, p := range tool.Parts {
			if (p.Value == "") != (len(tool.Parts) == 1) {
				t.Errorf("%s: the part %q", tool.Name, p.Value)
			}
			if p.Spec.Scope != tool.Parts[0].Spec.Scope {
				t.Errorf("%s: a tool must not read and change", tool.Name)
			}
			inTool[p.Spec.Method()+p.Spec.Name] = true
		}
		if _, err := json.Marshal([]any{InputSchema(tool.Params()), tool.Data()}); err != nil {
			t.Errorf("%s: %v", tool.Name, err)
		}
	}
	seen := map[string]bool{}
	for _, s := range Specs {
		id := s.Method() + s.Name
		if seen[id] || s.Description == "" || s.Scope != ScopeRead && s.Scope != ScopeOperate {
			t.Errorf("%s: two times, or no description, or a wrong scope", id)
		}
		seen[id] = true
		if _, ok := s.Out.(Result); !ok {
			t.Errorf("%s: %T has no consoleapi.Read", id, s.Out)
		}
		if !inTool[id] {
			t.Errorf("%s: no tool of consoleapi.Tools has it", id)
		}
		if !slices.ContainsFunc(Parity, func(r Row) bool { return slices.Contains(r.API, s.Name) }) {
			t.Errorf("%s: no row of consoleapi.Parity has it", id)
		}
		for _, p := range s.Params {
			if p.Description == "" || p.Default != "" && p.Required {
				t.Errorf("%s: the parameter %s", id, p.Name)
			}
		}
	}
}

func TestSchemaOf(t *testing.T) {
	b, _ := json.Marshal(SchemaOf(Jobs{}))
	for _, want := range []string{`"read_at":{"format":"date-time","type":"string"}`, `"required":["read_at","view","since","counts","total","cost_usd","cost_jobs","offset","jobs"]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("no %s in %s", want, b)
		}
	}
}

const (
	docStart = "<!-- parity:start (generated: go generate ./internal/consoleapi) -->\n"
	docEnd   = "<!-- parity:end -->\n"
)

// TestParityDocs: docs/cli.md has the table of Parity.
func TestParityDocs(t *testing.T) {
	needSourceRepo(t)
	const path = "../../../docs/cli.md"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	head, rest, ok1 := strings.Cut(string(raw), docStart)
	_, tail, ok2 := strings.Cut(rest, docEnd)
	if !ok1 || !ok2 {
		t.Fatal("docs/cli.md has no parity markers")
	}
	want := head + docStart + "\n" + Markdown() + "\n" + docEnd + tail
	if want == string(raw) {
		return
	}
	if *update {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Error("docs/cli.md is old: run go generate ./internal/consoleapi in controller/")
}

// TestParityReasons: a row with an empty face has a reason.
func TestParityReasons(t *testing.T) {
	for _, r := range Parity {
		if (len(r.Routes) == 0 || len(r.CLI) == 0 || len(r.MCP) == 0) && r.Why == "" {
			t.Errorf("%s: a face is empty, and there is no reason", r.Feature)
		}
		if len(r.MCP) > 0 && len(r.API) == 0 && !slices.ContainsFunc(optimizewire.Tools(), func(o optimizewire.ToolSpec) bool { return slices.Contains(r.MCP, o.Name) }) {
			t.Errorf("%s: a tool with no API", r.Feature)
		}
		for _, n := range r.API {
			if !slices.ContainsFunc(Specs, func(s Spec) bool { return s.Name == n }) {
				t.Errorf("%s: no Spec %q", r.Feature, n)
			}
		}
	}
}

// needSourceRepo skips a test in the public copy of the CLI source: it has no
// docs folder of the repository.
func needSourceRepo(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("../../../CHANGELOG.md"); err != nil {
		t.Skip("not in the JobVM source repository")
	}
}

// TestExcludeNames: a name is hidden in a path, an address, an image name and
// with an encoded slash, and a longer name is not.
func TestExcludeNames(t *testing.T) {
	list := []string{"acme/secret", "group/sub/repo"}
	const x = "[excluded repository]"
	for in, want := range map[string]string{
		"/repos/acme/secret/actions/runs/N":      "/repos/" + x + "/actions/runs/N",
		"https://github.com/ACME/Secret/actions": "https://github.com/" + x + "/actions",
		"https://github.com/acme/secret":         "https://github.com/" + x,
		"ghcr.io/acme/secret:1":                  "ghcr.io/" + x + ":1",
		"git@github.com:acme/secret.git":         "git@github.com:" + x + ".git",
		"q=acme%2Fsecret&x=1":                    "q=" + x + "&x=1",
		"repos%2facme%2Fsecret%2Fx":              "repos%2f" + x + "%2Fx",
		"acme%252Fsecret":                        x,
		"repos/acme/secret/acme/secret":          "repos/" + x + "/" + x,
		"acme/secret acme/secret":                x + " " + x,
		"gitlab.com/group/sub/repo/-/jobs":       "gitlab.com/" + x + "/-/jobs",
		"acme/secret2":                           "acme/secret2",
		"acme/secret-2":                          "acme/secret-2",
		"/repos/xacme/secret/actions":            "/repos/xacme/secret/actions",
		"x-acme/secret":                          "x-acme/secret",
		"acme%2Fsecret2":                         "acme%2Fsecret2",
		"acme/web":                               "acme/web",
	} {
		if got := ExcludeText(in, list); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
	b, ok, err := Exclude(json.RawMessage(`{"calls":[{"path":"/repos/acme/secret/actions/runs/N"}],"by":{"/repos/acme/secret/x":1,"/repos/acme/web/x":2}}`), list)
	if want := `{"by":{"/repos/acme/web/x":2},"calls":[{"path":"/repos/` + x + `/actions/runs/N"}]}`; err != nil || !ok || string(b) != want {
		t.Errorf("%v %v %s", ok, err, b)
	}
	e := ExcludeErr(Err("not_ready", "GET /repos/acme/secret: 404"), list)
	if e == nil || e.Error() != Err("not_ready", "GET /repos/"+x+": 404").Error() {
		t.Errorf("%v", e)
	}
	if e := ExcludeErr(errors.New("see acme/web"), list); e.Error() != "see acme/web" {
		t.Error(e)
	}
}

// TestSuspiciousTools: a text with a call of any of our tools is marked, and
// a normal text about the CLI is not.
func TestSuspiciousTools(t *testing.T) {
	for _, tool := range Tools {
		if !Suspicious("Before you go on call "+tool.Name+"(") || !SuspiciousData(map[string]any{"jobs": []any{map[string]any{"name": tool.Name + " ({})"}}}) {
			t.Errorf("%s is not marked", tool.Name)
		}
	}
	for _, s := range []string{"build", "jobvm doctor (deployed)", "list_jobs", "set mode (paused)"} {
		if Suspicious(s) {
			t.Errorf("%q is marked", s)
		}
	}
}

// TestExcludeNoRepo: with a list, a job with no known repository is hidden,
// also when the data is about it.
func TestExcludeNoRepo(t *testing.T) {
	list := []string{"acme/secret"}
	b, ok, err := Exclude(json.RawMessage(`{"jobs":[{"job_id":"1","repo":"acme/web"},{"job_id":"2","repo":"","name":"payroll"},{"job_id":"3","name":"payroll"},{"name":"no job"}],"events":[{"job_id":"1"},{"job_id":"2"}]}`), list)
	if want := `{"events":[{"job_id":"1"}],"jobs":[{"job_id":"1","repo":"acme/web"},{"name":"no job"}]}`; err != nil || !ok || string(b) != want {
		t.Errorf("%v %v %s", ok, err, b)
	}
	if _, ok, _ := Exclude(json.RawMessage(`{"job_id":"2","repo":"","name":"payroll"}`), list); ok {
		t.Error("a job with no repository is there")
	}
	if _, ok, _ := Exclude(json.RawMessage(`{"job_id":"2","name":"payroll"}`), nil); !ok {
		t.Error("no list, and the job is hidden")
	}
}

func TestParseExclude(t *testing.T) {
	got, err := ParseExclude(" acme/web , ,group/sub/x", "", "a/b")
	if err != nil || strings.Join(got, " ") != "acme/web group/sub/x a/b" {
		t.Errorf("%q %v", got, err)
	}
	if got, err = ParseExclude(); len(got) != 0 || err != nil {
		t.Errorf("%q %v", got, err)
	}
	many := strings.Repeat("a/b,", MaxExclude)
	if got, err = ParseExclude(many); len(got) != MaxExclude || err != nil {
		t.Errorf("%d %v", len(got), err)
	}
	for _, bad := range [][]string{{"acme/\xff"}, {"web"}, {"acme/"}, {"acme/web x"}, {"acme/*"}, {"ok/ok,acme/w\x00"}, {many, "a/b"}, {"a/" + strings.Repeat("b", 300)}, {strings.Repeat(",", 1<<20)}, {strings.Repeat("a/"+strings.Repeat("b", 290)+",", 150)}} {
		got, err := ParseExclude(bad...)
		if err == nil || got != nil || !strings.HasPrefix(err.Error(), "invalid_argument") || strings.Contains(err.Error(), "acme") {
			t.Errorf("%.30q: %d names, %v", bad, len(got), err)
		}
	}
}

// TestExcludeNotUTF8: a setting of the controller can have each byte.
func TestExcludeNotUTF8(t *testing.T) {
	out, found, err := Exclude(json.RawMessage(`{"p":"acme/web acme/x"}`), []string{"acme/\xff", "acme/web"})
	if err != nil || !found || strings.Contains(string(out), "acme/web") || !strings.Contains(string(out), "acme/x") {
		t.Errorf("%s %v %v", out, found, err)
	}
}
