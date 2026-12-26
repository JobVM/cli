// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// fieldTree reads a fields mask of a Google API: "a,b/c,d(e,f/g)". An
// empty tree keeps the full value.
type fieldTree map[string]fieldTree

func parseFields(s string) (fieldTree, string) {
	t := fieldTree{}
	for {
		at := t
		for {
			i := strings.IndexAny(s, ",/()")
			if i < 0 {
				i = len(s)
			}
			name := s[:i]
			s = s[i:]
			next := at[name]
			if next == nil {
				next = fieldTree{}
				at[name] = next
			}
			if strings.HasPrefix(s, "/") {
				at, s = next, s[1:]
				continue
			}
			if strings.HasPrefix(s, "(") {
				sub, rest := parseFields(s[1:])
				for k, v := range sub {
					next[k] = v
				}
				s = strings.TrimPrefix(rest, ")")
			}
			break
		}
		if !strings.HasPrefix(s, ",") {
			return t, s
		}
		s = s[1:]
	}
}

func (t fieldTree) apply(v any) any {
	if len(t) == 0 {
		return v
	}
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = t.apply(x[i])
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			sub, ok := t[k]
			if !ok {
				sub, ok = t["*"]
			}
			if ok {
				out[k] = sub.apply(e)
			}
		}
		return out
	}
	return v
}

// maskAPI answers a VM list as the Compute API does: only the fields of
// the parameter fields, one page for each token.
type maskAPI struct {
	API
	t     *testing.T
	pages map[string]string // by page token
	got   any               // the last answer
	masks []string
}

func (m *maskAPI) Get(_ context.Context, u string, out any) error {
	p, err := url.Parse(u)
	if err != nil {
		return err
	}
	var v any
	if err := json.Unmarshal([]byte(m.pages[p.Query().Get("pageToken")]), &v); err != nil {
		m.t.Fatal(err)
	}
	mask := p.Query().Get("fields")
	m.masks = append(m.masks, mask)
	if mask != "" {
		tree, rest := parseFields(mask)
		if rest != "" {
			m.t.Fatalf("mask %q: rest %q", mask, rest)
		}
		v = tree.apply(v)
	}
	m.got = v
	b, _ := json.Marshal(v)
	return json.Unmarshal(b, out)
}

const runnerPage = `{"id":"x","nextPageToken":"2","unreachables":["zones/us-central1-f"],"warning":{"code":"UNREACHABLE"},"items":{
	"zones/us-central1-f":{"warning":{"code":"UNREACHABLE","message":"m"}},
	"zones/us-central1-a":{"instances":[{"name":"jobvm-1","zone":"https://x/zones/us-central1-a","status":"RUNNING",
		"creationTimestamp":"2026-12-23T01:02:03Z","machineType":"https://x/zones/us-central1-a/machineTypes/n2d-standard-2",
		"labels":{"jobvm":"runner","jobvm-owner":"acme","jobvm-repo":"app","jobvm-workflow":"ci","jobvm-install":"two",
			"jobvm-fleet":"f","jobvm-preset":"p","jobvm-pool":"w","jobvm-job":"1","jobvm-taken":"1700000000"},
		"scheduling":{"provisioningModel":"SPOT","preemptible":true},"metadata":{"items":[{"key":"startup-script","value":"large"}]},
		"networkInterfaces":[{"subnetwork":"projects/p1/regions/us-central1/subnetworks/s","networkIP":"10.0.0.2"}]}]}}}`

// TestListRunnersFields: ListRunners asks only for the fields that it
// needs. Each field of Runner must have a value in the answer to its mask,
// so a new field of Runner that is not in the mask fails here. A caller
// (the console, jobvm status, the check gcp.vms) gets a Runner only.
func TestListRunnersFields(t *testing.T) {
	m := &maskAPI{t: t, pages: map[string]string{"": runnerPage, "2": strings.NewReplacer(`"nextPageToken":"2",`, "", `"jobvm-1"`, `"jobvm-2"`).Replace(runnerPage)}}
	rs, silent, err := ListRunners(context.Background(), m, "p1", "us-central1")
	if err != nil || len(rs) != 2 || len(m.masks) != 2 {
		t.Fatalf("%d VMs in %d pages, want 2 in 2: %v", len(rs), len(m.masks), err)
	}
	if len(silent) != 1 || silent[0] != "us-central1-f" {
		t.Errorf("silent zones %v; want us-central1-f", silent)
	}
	for _, r := range rs {
		v := reflect.ValueOf(r)
		for i := range v.NumField() {
			if v.Field(i).IsZero() {
				t.Errorf("%s: Runner.%s has no value: add its field to runnerFields, and to runnerPage of this test", r.Name, v.Type().Field(i).Name)
			}
		}
	}
	if m.masks[0] == "" {
		t.Fatal("the list has no fields mask: the metadata of a VM is about 160 KB")
	}
	b, _ := json.Marshal(m.got)
	if strings.Contains(string(b), "startup-script") {
		t.Error("the answer has the metadata of the VMs")
	}
	// The marks of an answer that is not complete stay.
	for _, want := range []string{`"unreachables":["zones/us-central1-f"]`, `"warning":{"code":"UNREACHABLE"}}`, `"zones/us-central1-f":{"warning":{"code":"UNREACHABLE"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the mask drops %s", want)
		}
	}
}
