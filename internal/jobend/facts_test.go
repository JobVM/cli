// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"strings"
	"testing"
)

// A report with the job facts of the plugin (step timing, top tools and
// processes, bytes per host group, run context).
const factsJSON = `{"v":1,"psi":true,"job":{"n":10},
 "run":{"event":"pull_request","pr":42},
 "steps":[
  {"step":"build","n":8,"exe":"bash","start_ms":1200,"wall_ms":90000,"cpu_ms":250000,"procs":310,"exit":0,"tx":1000,"rx":500000},
  {"step":"test","exe":"/usr/bin/evil/path","start_ms":-5,"wall_ms":9000000000000000,"cpu_ms":-1,"procs":-3,"exit":1}],
 "tools":[{"tool":"go","cpu_ms":200000,"procs":300},{"tool":"bad tool!","cpu_ms":1,"procs":1}],
 "top":[
  {"step":"build","exe":"compile","tool":"go","cpu_ms":40000,"wall_ms":41000,"exit":0,"rd":10,"wr":20,"args":"0123456789abcdef"},
  {"step":"build","exe":"go","cpu_ms":1000,"wall_ms":2000,"exit":0,"args":"go build -ldflags=-X main.token=abc"},
  {"step":"bad\u0000id","exe":"x","cpu_ms":1}],
 "groups":[{"host":"registry.npmjs.org","tx":100,"rx":900000},{"host":"secret.acme.example","tx":1,"rx":1}]}`

func TestParseHealthFacts(t *testing.T) {
	h, ok := ParseHealth(factsJSON, validGroup)
	if !ok {
		t.Fatal("not ok")
	}
	if h.Run == nil || h.Run.Event != "pull_request" || h.Run.PR != 42 {
		t.Fatalf("run %+v", h.Run)
	}
	if len(h.Steps) != 2 {
		t.Fatalf("steps %+v", h.Steps)
	}
	b := h.Steps[0]
	if b.Exe != "bash" || b.StartMS != 1200 || b.WallMS != 90000 || b.CPUMS != 250000 || b.Procs != 310 ||
		b.Exit == nil || *b.Exit != 0 || b.Tx != 1000 || b.Rx != 500000 {
		t.Fatalf("build %+v", b)
	}
	// Values out of range are clamped; an exe with a path keeps the base
	// name only.
	s := h.Steps[1]
	if s.Exe != "path" || s.StartMS != 0 || s.WallMS != MaxFactMS || s.CPUMS != 0 || s.Procs != 0 || s.Exit == nil || *s.Exit != 1 {
		t.Fatalf("test %+v", s)
	}
	if len(h.Tools) != 1 || h.Tools[0].Tool != "go" {
		t.Fatalf("tools %+v", h.Tools)
	}
	// A process with a bad step is dropped; an args value that is not a
	// hash is dropped (a command line never gets through).
	if len(h.Top) != 2 || h.Top[0].Args != "0123456789abcdef" || h.Top[1].Args != "" {
		t.Fatalf("top %+v", h.Top)
	}
	if len(h.Groups) != 1 || h.Groups[0].Rx != 900000 {
		t.Fatalf("groups %+v", h.Groups)
	}
	out, _ := json.Marshal(h)
	for _, bad := range []string{"token", "acme", "evil"} {
		if strings.Contains(string(out), bad) {
			t.Errorf("%q in the parsed report: %s", bad, out)
		}
	}
}

func TestParseHealthRunContext(t *testing.T) {
	for in, want := range map[string]HealthRun{
		`{"event":"push"}`:                {Event: "push"},
		`{"event":"Push; DROP","pr":-1}`:  {},
		`{"event":"pull_request","pr":0}`: {Event: "pull_request"},
		`{"pr":2000000000}`:               {},
	} {
		h, ok := ParseHealth(`{"v":1,"job":{},"run":`+in+`}`, validGroup)
		if !ok {
			t.Fatalf("%s: not ok", in)
		}
		var got HealthRun
		if h.Run != nil {
			got = *h.Run
		}
		if got != want {
			t.Errorf("%s: %+v, want %+v", in, got, want)
		}
	}
}

// Many tools and processes: the parser keeps a fixed number.
func TestParseHealthFactLimits(t *testing.T) {
	var tools, top []string
	for range 50 {
		tools = append(tools, `{"tool":"go","cpu_ms":1,"procs":1}`)
		top = append(top, `{"exe":"go","cpu_ms":1}`)
	}
	h, ok := ParseHealth(`{"v":1,"job":{},"tools":[`+strings.Join(tools, ",")+`],"top":[`+strings.Join(top, ",")+`]}`, validGroup)
	if !ok {
		t.Fatal("not ok")
	}
	if len(h.Tools) != maxHealthTools || len(h.Top) != maxHealthTop {
		t.Fatalf("tools %d top %d", len(h.Tools), len(h.Top))
	}
}
