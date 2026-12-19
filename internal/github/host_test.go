// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestParseHost(t *testing.T) {
	for _, c := range []struct {
		in             string
		kind           HostKind
		name, web, api string
	}{
		{"", Dotcom, "github.com", "https://github.com", "https://api.github.com"},
		{"github.com", Dotcom, "github.com", "https://github.com", "https://api.github.com"},
		{"https://GitHub.com/", Dotcom, "github.com", "https://github.com", "https://api.github.com"},
		{"ghe.example.com", GHES, "ghe.example.com", "https://ghe.example.com", "https://ghe.example.com/api/v3"},
		{"https://ghe.example.com:443", GHES, "ghe.example.com", "https://ghe.example.com", "https://ghe.example.com/api/v3"},
		{"ghe.example.com:8443", GHES, "ghe.example.com:8443", "https://ghe.example.com:8443", "https://ghe.example.com:8443/api/v3"},
		{"octocorp.ghe.com", GHECom, "octocorp.ghe.com", "https://octocorp.ghe.com", "https://api.octocorp.ghe.com"},
		{"http://127.0.0.1:8080", GHES, "127.0.0.1:8080", "http://127.0.0.1:8080", "http://127.0.0.1:8080/api/v3"},
	} {
		h, err := ParseHost(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if h.Kind() != c.kind || h.Name() != c.name || h.Web() != c.web || h.API() != c.api {
			t.Errorf("%q: kind %s name %s web %s api %s", c.in, h.Kind(), h.Name(), h.Web(), h.API())
		}
		// The web URL of the API URL is the web URL of the host.
		if w := WebFromAPI(h.API()); w != c.web && c.kind != Dotcom {
			t.Errorf("%q: WebFromAPI(%s) = %s, want %s", c.in, h.API(), w, c.web)
		}
	}
	for _, bad := range []string{"api.github.com", "api.octocorp.ghe.com", "a.b.ghe.com", "ghe.example.com/path",
		"http://ghe.example.com", "user@ghe.example.com", "ghe.example.com:0", "ghe.example.com:99999"} {
		if _, err := ParseHost(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
	if e := MustHost("ghe.example.com").EgressHosts(); strings.Join(e, ",") != "ghe.example.com,*.ghe.example.com" {
		t.Errorf("egress %v", e)
	}
	if e := MustHost("").EgressHosts(); e != nil {
		t.Errorf("github.com egress %v", e)
	}
}

func TestVersions(t *testing.T) {
	v, err := ParseVersion("3.9.4")
	if err != nil || !v.Less(MinGHES) || v.String() != "3.9" {
		t.Errorf("3.9.4: %v %v", v, err)
	}
	if v, _ := ParseVersion("v3.10.0"); v.Less(MinGHES) {
		t.Error("3.10 is the minimum")
	}
	if v, _ := ParseVersion("4.0"); v.Less(MinGHES) {
		t.Error("4.0 is newer")
	}
	if _, err := ParseVersion("enterprise"); err == nil {
		t.Error("want an error")
	}
	if !RunnerOlder("2.330.0", "2.334.0") || RunnerOlder("2.334.0", "2.334.0") || RunnerOlder("2.338.2", "2.334.0") || RunnerOlder("x", "2.1.0") {
		t.Error("RunnerOlder")
	}
}

// TestClientGHES runs the App token, the JIT config, a runner list and
// a GraphQL call against a fake GitHub Enterprise Server: the REST API is
// under /api/v3, GraphQL is /api/graphql (docs/ghes.md).
func TestClientGHES(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v3/app/installations/42/access_tokens":
			w.WriteHeader(201)
			io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		case r.Method == "POST" && r.URL.Path == "/api/v3/orgs/acme/actions/runners/generate-jitconfig":
			if r.Header.Get("Authorization") != "Bearer ghs_x" {
				t.Errorf("auth %q", r.Header.Get("Authorization"))
			}
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			if in["name"] != "vm-1" || in["runner_group_id"] != float64(1) {
				t.Errorf("JIT body %v", in)
			}
			w.WriteHeader(201)
			io.WriteString(w, `{"runner":{"id":5,"name":"vm-1"},"encoded_jit_config":"abc"}`)
		case r.Method == "GET" && r.URL.Path == "/api/v3/orgs/acme/actions/runners":
			io.WriteString(w, `{"total_count":1,"runners":[{"id":5,"name":"vm-1","status":"online","busy":false}]}`)
		case r.Method == "POST" && r.URL.Path == "/api/graphql":
			io.WriteString(w, `{"data":{"repository":{}}}`)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer srv.Close()
	host, err := ParseHost(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{AppID: 7, Key: key, BaseURL: host.API()}
	c := &Client{BaseURL: host.API(), Tokens: app}
	tg := Target{Owner: "acme", InstallationID: 42}
	jit, err := c.GenerateJITConfig(t.Context(), tg, "vm-1", []string{"jobvm"})
	if err != nil || jit.EncodedJITConfig != "abc" {
		t.Fatalf("JIT: %+v %v", jit, err)
	}
	rs, err := c.ListRunners(t.Context(), tg)
	if err != nil || len(rs) != 1 || rs[0].ID != 5 {
		t.Fatalf("runners: %+v %v", rs, err)
	}
	if _, err := c.Files(t.Context(), "acme", "app", 42, "main", []string{".github/jobvm.yml"}); err != nil {
		t.Fatalf("files: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range calls {
		if !strings.HasPrefix(p, "POST /api/v3/") && !strings.HasPrefix(p, "GET /api/v3/") && p != "POST /api/graphql" {
			t.Errorf("call outside /api/v3: %s", p)
		}
	}
	if len(calls) < 4 {
		t.Errorf("calls %v", calls)
	}
}

// An IPv6 literal keeps its brackets in the host name, so the web URL
// parses again. Found by FuzzParseHost.
func TestParseHostIPv6Brackets(t *testing.T) {
	for _, in := range []string{"[::]", "https://[2001:db8::1]", "https://[2001:db8::1]:443", "https://[2001:db8::1]:8443"} {
		h, err := ParseHost(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		h2, err := ParseHost(h.Web())
		if err != nil || h2.Name() != h.Name() {
			t.Fatalf("%q: name %q, web %q does not parse back: %v", in, h.Name(), h.Web(), err)
		}
	}
	if h, _ := ParseHost("[::]"); h.Name() != "[::]" {
		t.Fatalf("name %q", h.Name())
	}
}
