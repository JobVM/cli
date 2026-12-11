// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"

	"github.com/jobvm/cli/provider"
)

// The fuzz tests of this file run in CI for 30 s each (nightly, the
// workflow fuzz.yml). Run one locally:
//
//	go test -run '^$' -fuzz '^FuzzVerifySignature$' -fuzztime 60s ./internal/github/

func sign256(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// webhookSeeds are payloads in the form of the workflow_job webhook, and
// some broken forms.
var webhookSeeds = []string{
	`{"action":"queued","workflow_job":{"id":1,"run_id":2,"labels":["jobvm/cpu=4"],"created_at":"2026-11-22T10:00:00Z","started_at":null},"repository":{"name":"r","full_name":"o/r","private":true,"owner":{"login":"o","id":5,"type":"Organization"}},"installation":{"id":9}}`,
	`{"action":"completed","workflow_job":{"id":1,"conclusion":"success","completed_at":"2026-11-22T10:05:00Z"}}`,
	`{"action":"in_progress","workflow_job":{"id":-1,"run_attempt":2,"labels":null}}`,
	`{"workflow_job":{"created_at":"not a time"}}`,
	`{"workflow_job":{"id":1e400}}`,
	`[]`,
	`null`,
	``,
	`{"action":`,
}

// FuzzVerifySignature checks two properties: a header from the right
// HMAC always passes, and a header that passes is the right HMAC (in
// lower or upper case hex).
func FuzzVerifySignature(f *testing.F) {
	f.Add([]byte("secret"), []byte(`{"action":"queued"}`), "sha256=00")
	f.Add([]byte("secret"), []byte{}, "")
	f.Add([]byte{}, []byte("x"), "sha256=")
	f.Add([]byte("k"), []byte("body"), "sha1=abcd")
	f.Add([]byte("k"), []byte("body"), sign256([]byte("k"), []byte("body")))
	f.Fuzz(func(t *testing.T, secret, body []byte, header string) {
		ok := VerifySignature(secret, body, header)
		if len(secret) == 0 {
			if ok {
				t.Fatal("an empty secret must refuse each header")
			}
			return
		}
		good := sign256(secret, body)
		if !VerifySignature(secret, body, good) {
			t.Fatalf("the right signature %q fails", good)
		}
		if ok {
			got, err := hex.DecodeString(header[len("sha256="):])
			if err != nil || !hmac.Equal(got, mustHex(t, good[len("sha256="):])) {
				t.Fatalf("header %q passed, but the right signature is %q", header, good)
			}
		}
	})
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// FuzzParseWebhook sends a signed body of any content through the
// webhook parser. The parser must not panic. A body with a bad
// signature must give ErrBadSignature and nothing else.
func FuzzParseWebhook(f *testing.F) {
	for _, s := range webhookSeeds {
		f.Add([]byte(s), "workflow_job", true)
	}
	f.Add([]byte(webhookSeeds[0]), "ping", true)
	f.Add([]byte(webhookSeeds[0]), "workflow_job", false)
	secret := []byte("fuzz-secret")
	f.Fuzz(func(t *testing.T, body []byte, event string, signed bool) {
		h := http.Header{}
		h.Set("X-GitHub-Event", event)
		if signed {
			h.Set("X-Hub-Signature-256", sign256(secret, body))
		} else {
			h.Set("X-Hub-Signature-256", sign256([]byte("other"), body))
		}
		ev, err := Forge{}.ParseWebhook(h, body, secret)
		switch {
		case !signed:
			if !errors.Is(err, provider.ErrBadSignature) || ev != nil {
				t.Fatalf("bad signature: got %v, %v", ev, err)
			}
		case event != "workflow_job":
			if !errors.Is(err, provider.ErrNotJobEvent) || ev != nil {
				t.Fatalf("event %q: got %v, %v", event, ev, err)
			}
		case err == nil && ev == nil:
			t.Fatal("no error and no event")
		case err != nil && ev != nil:
			t.Fatal("an error and an event")
		}
	})
}
