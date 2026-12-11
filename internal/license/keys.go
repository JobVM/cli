// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"maps"
)

// productionKeys are the public keys of the license server, by key ID
// (the payload field kid). The private keys never enter this
// repository.
//
// To add a production key
// (docs/design/license-keys-and-release-build.md, "Keys"):
//
//  1. Make the key pair on the signing host of the license server.
//  2. Put the base64 (standard encoding) of the 32-byte public key here
//     with a new key ID, for example "prod-1".
//  3. Release the controller. Keep the old key ID for 400 days
//     (MaxLeaseDays) after the server stops signing with it. An
//     air-gapped lease can be valid for 400 days, and the controller must
//     still verify it. A daily lease lasts only 30 days, but the air-gapped
//     lease sets the time.
//
// A compromised key is different: remove its key ID at once
// (docs/design/license-keys-and-release-build.md, "Compromised key").
//
// The test key "dev-0" is not here. It is in keys_devkeys.go, and only a
// build with the Go build tag jobvm_devkeys has that file. Anyone can
// sign with dev-0 (its private key comes from a public text), so a
// normal build refuses it. This includes a docker build without build
// arguments.
var productionKeys = map[string]string{
	// k1: the first key of the license server (LEASE_KID "k1"), made on
	// 2026-12-05. The private key is a Worker secret and in escrow.
	"k1": "bK2430fggNqyCuuQjuTaN915PJpsJSVf4V1hd2TGwKk=",
}

// ParseKeys decodes a map of key ID to base64 public key.
func ParseKeys(m map[string]string) (map[string]ed25519.PublicKey, error) {
	out := make(map[string]ed25519.PublicKey, len(m))
	for kid, s := range m {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(b) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("license: key %q is not a base64 Ed25519 public key", kid)
		}
		out[kid] = ed25519.PublicKey(b)
	}
	return out, nil
}

// DefaultVerifier returns the verifier with the embedded public keys.
// Only a build with the tag jobvm_devkeys also has the "dev-" keys
// (devKeys) and accepts them. The version string does not change this.
func DefaultVerifier() Verifier {
	all := maps.Clone(productionKeys)
	maps.Copy(all, devKeys)
	keys, err := ParseKeys(all)
	if err != nil {
		panic(err) // a bad embedded key: the unit test finds it first
	}
	return Verifier{Keys: keys, AllowDevKeys: len(devKeys) > 0}
}
