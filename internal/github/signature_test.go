// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func hmacHex(key, body []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// TestVerifySignatureRefuses: each incomplete signature is refused. The
// digest in each case is correct, so only the named rule refuses it.
func TestVerifySignatureRefuses(t *testing.T) {
	key, body := []byte("k"), []byte(`{"a":1}`)
	good := hmacHex(key, body)
	if !VerifySignature(key, body, "sha256="+good) {
		t.Fatal("the correct signature is refused")
	}
	for name, c := range map[string]struct {
		key    []byte
		header string
	}{
		"no prefix":                {key, good},
		"sha1 prefix":              {key, "sha1=" + good},
		"empty secret, own HMAC":   {nil, "sha256=" + hmacHex(nil, body)},
		"no header":                {key, ""},
		"prefix only":              {key, "sha256="},
		"text after the digest":    {key, "sha256=" + good + "zz"},
		"one digit less":           {key, "sha256=" + good[:63]},
		"digest of another body":   {key, "sha256=" + hmacHex(key, []byte("x"))},
		"digest of another secret": {key, "sha256=" + hmacHex([]byte("other"), body)},
	} {
		if VerifySignature(c.key, body, c.header) {
			t.Errorf("%s: the signature is accepted", name)
		}
	}
}

// TestRunInfoUnknownRepositories: a run with an unknown repository ID is
// never a known fork, and it is always from outside.
func TestRunInfoUnknownRepositories(t *testing.T) {
	head := &RunRepo{ID: 2}
	if (&RunInfo{HeadRepository: head}).ForkHead() {
		t.Error("ForkHead with no repository ID")
	}
	if (&RunInfo{HeadRepository: &RunRepo{}, Repository: RunRepo{ID: 1}}).ForkHead() {
		t.Error("ForkHead with no head repository ID")
	}
	if !(&RunInfo{Event: "push", HeadRepository: &RunRepo{}}).FromOutside() {
		t.Error("two unknown IDs are the same repository")
	}
}
