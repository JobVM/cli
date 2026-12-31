// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"testing"
)

func TestIter54TrailingJSONAndPadding(t *testing.T) {
	v := testVerifier()
	validPayload := `{"v":1,"kid":"dev-0","lease_id":"` + id(1) + `","license_id":"lic-1"}`
	// Validly signed payload with trailing JSON object -> ErrPayload.
	trailing := validPayload + "{}"
	tokTrailing := Prefix + base64.RawURLEncoding.EncodeToString([]byte(trailing)) + "." +
		base64.RawURLEncoding.EncodeToString(ed25519.Sign(devKey(), []byte(trailing)))
	if _, err := v.Verify(tokTrailing); !errors.Is(err, ErrPayload) {
		t.Fatalf("trailing JSON: got err %v, want ErrPayload", err)
	}
	// Padded base64url -> ErrFormat.
	p64 := base64.RawURLEncoding.EncodeToString([]byte(validPayload)) + "="
	tokPad := Prefix + p64 + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(devKey(), []byte(validPayload)))
	if _, err := v.Verify(tokPad); !errors.Is(err, ErrFormat) {
		t.Fatalf("padded base64url: got err %v, want ErrFormat", err)
	}
}
