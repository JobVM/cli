// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// FuzzVerifySignature signs a message and then changes it. The right
// signature passes only inside the time limit. A changed ID, time or body
// and any other signature header do not pass.
func FuzzVerifySignature(f *testing.F) {
	const good = "whsec_c2VjcmV0LXNlY3JldA=="
	f.Add(good, "msg-1", int64(0), []byte(`{"object_kind":"build"}`), "v1,AAAA", "msg-2", []byte(`{}`))
	f.Add("plain", "a", int64(299), []byte(nil), "v1,", "", []byte("x"))
	f.Add("whsec_", "a", int64(0), []byte("x"), "v2,x v1,x,y", "a", []byte("x"))
	f.Add(" ", "a", int64(-301), []byte("x"), ", v1", "a.1", []byte("x"))
	f.Add(good, "a", int64(1)<<62, []byte("1.x"), "v1a,", "a", []byte("1.y"))
	now := time.Unix(1_800_000_000, 0)
	f.Fuzz(func(t *testing.T, secret, id string, age int64, body []byte, sigs, id2 string, body2 []byte) {
		at := time.Unix(now.Unix()-age, 0)
		sig := Sign([]byte(secret), id, at, body)
		verify := func(id string, at time.Time, sig string, body []byte) bool {
			h := http.Header{}
			h.Set(HeaderID, id)
			h.Set(HeaderTimestamp, strconv.FormatInt(at.Unix(), 10))
			h.Set(HeaderSignature, sig)
			return VerifySignature([]byte(secret), h, body, now, 0)
		}
		inTime := age <= 300 && age >= -300
		if got, want := verify(id, at, sig, body), sig != "" && id != "" && inTime; got != want {
			t.Fatalf("the right signature, age %d s: %v, want %v", age, got, want)
		}
		if sig == "" && verify(id, now, sigs, body) {
			t.Fatal("a secret with no key accepts a message")
		}
		if (id2 != id || !bytes.Equal(body2, body)) && verify(id2, at, sig, body2) &&
			// The three parts have a "." between them: the text can be the same.
			id2+"."+strconv.FormatInt(at.Unix(), 10)+"."+string(body2) != id+"."+strconv.FormatInt(at.Unix(), 10)+"."+string(body) {
			t.Fatalf("accepted the changed message %q %q", id2, body2)
		}
		if at2 := at.Add(time.Second); verify(id, at2, sig, body) {
			t.Fatal("accepted a changed time")
		}
		if verify(id, now, sigs, body) {
			want := strings.TrimPrefix(Sign([]byte(secret), id, now, body), "v1,")
			w, _ := base64.StdEncoding.DecodeString(want)
			if !slices.ContainsFunc(strings.Fields(sigs), func(s string) bool {
				g, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, "v1,"))
				return err == nil && bytes.Equal(g, w)
			}) {
				t.Fatalf("accepted the signature header %q", sigs)
			}
		}
	})
}

// FuzzVMMetadata makes the VM metadata for any job tags of a project. A
// job can write its tags. The tag must stay one value with no line break,
// and the metadata must never have the runner token or another isolation.
func FuzzVMMetadata(f *testing.F) {
	f.Add("jobvm/cpu=4/ram=16", "registry.example.com", "acme-cache", int64(380), int64(11))
	f.Add(" jobvm/cpu=2 \n", "a,b, a", "", int64(-1), int64(0))
	f.Add("jobvm/cpu=2\ndocker", ",", "x", int64(0), int64(1)<<62)
	f.Add("jobvm/image=ubuntu-24.04/sticky=a:10", "", "acme..cache", int64(1), int64(1))
	f.Add("jobvm/cpu=2/name=a\x00b\r", "gitlab.example.com", "a/b", int64(1), int64(1))
	const token, nonce = "glrt-0123456789abcdefTOKEN", "0123456789abcdefghijkl"
	fg := &Forge{Client: &Client{BaseURL: "https://gitlab.example.com", Token: "glpat-test"}}
	f.Fuzz(func(t *testing.T, tags, allow, bucket string, project, job int64) {
		jl, why := MapTags(strings.Split(tags, "\n"))
		if why != "" {
			if jl != nil {
				t.Fatalf("refused tags give the labels %q", jl)
			}
			return
		}
		if len(jl) != 1 || strings.ContainsFunc(jl[0], func(r rune) bool { return r < ' ' || r == 0x7f }) {
			t.Fatalf("tags %q give %q", tags, jl)
		}
		base := map[string]string{"jobvm-isolation": "standard", "jobvm-labels": "x", MetaRunnerToken: token,
			"jobvm-strict-egress": "allowlist", "jobvm-strict-egress-allow": allow}
		md, err := fg.VMMetadata(base, provider.RunnerCredential{Scope: provider.ScopeLabelSet, Secret: token},
			VMJob{ProjectID: project, JobID: job, Tag: jl[0], FetchNonce: nonce}, VMOptions{CacheBucket: bucket, TokenURL: "https://ctl.example.com"})
		if err != nil {
			if strings.Contains(err.Error(), token) {
				t.Fatal("the error has the token")
			}
			return
		}
		if md[MetaTag] != jl[0] || md["jobvm-isolation"] != "strict" || md[MetaTokenFetch] != nonce || md["jobvm-labels"] != "" {
			t.Fatalf("metadata %q", md)
		}
		for k, v := range md {
			if strings.Contains(v, token) || k != "jobvm-strict-egress-allow" && strings.ContainsAny(v, "\r\n\x00") {
				t.Fatalf("%s = %q", k, v)
			}
		}
		// The allow list keeps its hosts and has only the needed new hosts.
		want := map[string]bool{"gitlab.example.com": true}
		if bucket != "" {
			want["storage.googleapis.com"] = true
		}
		for _, h := range strings.Split(allow, ",") {
			if h = strings.TrimSpace(h); h != "" {
				want[h] = true
			}
		}
		got := strings.Split(md["jobvm-strict-egress-allow"], ",")
		for _, h := range got {
			if !want[h] {
				t.Fatalf("the allow list has the new host %q", h)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("the allow list %q, want %v", got, want)
		}
	})
}
