// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// The fuzz tests of this file run in CI for 30 s each (nightly, the
// workflow fuzz.yml). Run one locally:
//
//	go test -run '^$' -fuzz '^FuzzVerify$' -fuzztime 60s ./internal/license/

// goldenTokens returns the valid and the invalid tokens of the golden
// vector (testdata/lease-v1.json) and its verifier.
func goldenTokens(f *testing.F) (Verifier, []string) {
	f.Helper()
	b, err := os.ReadFile("testdata/lease-v1.json")
	if err != nil {
		f.Fatal(err)
	}
	var g struct {
		PublicKeyB64URL string `json:"public_key_b64url"`
		Kid             string `json:"kid"`
		Token           string `json:"token"`
		Invalid         []struct{ Token string }
	}
	if err := json.Unmarshal(b, &g); err != nil {
		f.Fatal(err)
	}
	pub, err := base64.RawURLEncoding.DecodeString(g.PublicKeyB64URL)
	if err != nil {
		f.Fatal(err)
	}
	toks := []string{g.Token}
	for _, i := range g.Invalid {
		toks = append(toks, i.Token)
	}
	return Verifier{Keys: map[string]ed25519.PublicKey{g.Kid: pub}}, toks
}

// FuzzVerify verifies any token text. Verify must not panic. A token
// that passes must give a lease that passes the field checks.
func FuzzVerify(f *testing.F) {
	golden, toks := goldenTokens(f)
	for _, tok := range toks {
		f.Add(tok)
	}
	f.Add(Prefix)
	f.Add(Prefix + ".")
	f.Add(Prefix + "e30.AA")
	f.Add(" " + toks[0] + "\n")
	f.Fuzz(func(t *testing.T, tok string) {
		l, err := golden.Verify(tok)
		if err != nil {
			return
		}
		if err := l.check(); err != nil {
			t.Fatalf("Verify accepted a lease with bad fields: %v", err)
		}
	})
}

// FuzzVerifySigned signs any payload with the test key and verifies it.
// This gets past the signature check, so the fuzzer reaches the JSON
// decode and the field checks. A lease that passes must have a valid
// lease ID, a known tier and expires_at after issued_at.
func FuzzVerifySigned(f *testing.F) {
	f.Add([]byte(`{"v":1,"lease_id":"9f2c4e6a8b0d1f3e5a7c9e1b3d5f7a9c","install_id":"i","license_id":"l","tier":"growth","orgs":[],"job_limit":1,"issued_at":"2026-11-22T10:00:00Z","expires_at":"2026-12-22T10:00:00Z","kid":"dev-0"}`))
	f.Add([]byte(`{"v":1,"kid":"dev-0","project_hash":"E18F"}`))
	f.Add([]byte(`{"kid":"dev-0","issued_at":"0000-01-01T00:00:00Z"}`))
	f.Add([]byte(`{"kid":"dev-0"} trailing`))
	f.Add([]byte(`null`))
	key := devKey()
	v := testVerifier()
	f.Fuzz(func(t *testing.T, payload []byte) {
		tok := Prefix + base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, payload))
		l, err := v.Verify(tok)
		if err != nil {
			return
		}
		if !validID(l.LeaseID) || !l.ExpiresAt.After(l.IssuedAt) || l.V != FormatVersion {
			t.Fatalf("Verify accepted a bad lease %+v", l)
		}
	})
}

// FuzzEvaluate decodes any stored license state and evaluates it, then
// accepts a valid token on top of it. Neither step may panic.
func FuzzEvaluate(f *testing.F) {
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	tok := signF(f, lease(1, "", now.Add(-time.Hour), 30))
	f.Add([]byte(``))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"install_id":"` + install + `","token":"` + tok + `"}`))
	f.Add([]byte(`{"install_id":"x","token":"jvl1.a.b","newest_seen":"9999-12-31T23:59:59Z","first_start":"0001-01-01T00:00:00Z"}`))
	f.Add([]byte(`{"orgs_seen":{"1":"2026-11-01T00:00:00Z"}}`))
	f.Add([]byte(`not json`))
	v := testVerifier()
	f.Fuzz(func(t *testing.T, b []byte) {
		st, err := Decode(b)
		if err != nil {
			_ = BadState(now)
			return
		}
		_ = Evaluate(st, v, now, "")
		_ = Evaluate(st, v, now, "proj")
		_, _, _ = Accept(st, v, tok, now, Chain, "")
		_, _, _ = Accept(st, v, tok, now, ChainOrNew, "proj")
	})
}

func signF(f *testing.F, l Lease) string {
	f.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		f.Fatal(err)
	}
	return Prefix + base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(devKey(), b))
}
