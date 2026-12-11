// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package attest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"

	ssldsse "github.com/secure-systems-lab/go-securesystemslib/dsse"
	sslsv "github.com/secure-systems-lab/go-securesystemslib/signerverifier"
)

// kmsLikeSigner signs as the KMS signer does: the keyid is the key
// version name.
type kmsLikeSigner struct{ key crypto.Signer }

func (s kmsLikeSigner) KeyID() string {
	return "projects/PROJECT/locations/us-central1/keyRings/jobvm-attest/cryptoKeys/runtime-attestation/cryptoKeyVersions/1"
}

func (s kmsLikeSigner) SignDigest(_ context.Context, d []byte) ([]byte, error) {
	return s.key.Sign(rand.Reader, d, crypto.SHA256)
}

// cosignLikeVerifier is a DSSE verifier with a PEM public key and no
// keyid, as cosign verify-blob-attestation --key makes it
// (sigstore/sigstore pkg/signature/dsse VerifierAdapter). The DSSE library
// then uses the SSH SHA-256 fingerprint of the key as its keyid.
type cosignLikeVerifier struct{ pub crypto.PublicKey }

func (v cosignLikeVerifier) Verify(_ context.Context, data, sig []byte) error {
	d := sha256.Sum256(data)
	switch k := v.pub.(type) {
	case *ecdsa.PublicKey:
		if ecdsa.VerifyASN1(k, d[:], sig) {
			return nil
		}
	case *rsa.PublicKey:
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, d[:], sig)
	}
	return errors.New("bad signature")
}

func (v cosignLikeVerifier) KeyID() (string, error)   { return "", nil }
func (v cosignLikeVerifier) Public() crypto.PublicKey { return v.pub }

// The envelope verifies with the DSSE library that cosign and in-toto use
// (github.com/secure-systems-lab/go-securesystemslib/dsse), with a PEM
// public key: an independent check of the PAE, the base64 and the
// signature format. cosign is not installed on the build host, so this
// test replaces "cosign verify-blob-attestation --key attest.pub".
func TestEnvelopeVerifiesWithSecureSystemsLibDSSE(t *testing.T) {
	st, err := Build(testJob(), Input{Files: map[string][]byte{FileExec: gz(t, "{}\n")}})
	if err != nil {
		t.Fatal(err)
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	ctx := context.Background()
	for name, key := range map[string]crypto.Signer{"ecdsa-p256": ec, "rsa-pkcs1": rk} {
		t.Run(name, func(t *testing.T) {
			env, err := Sign(ctx, kmsLikeSigner{key}, st)
			if err != nil {
				t.Fatal(err)
			}
			// The bytes of the .intoto.jsonl object, read by the library.
			line, err := json.Marshal(env)
			if err != nil {
				t.Fatal(err)
			}
			var e ssldsse.Envelope
			if err := json.Unmarshal(line, &e); err != nil {
				t.Fatal(err)
			}
			pemKey := pubPEM(t, key.Public())
			verifiers := map[string]ssldsse.Verifier{"cosign-like": cosignLikeVerifier{key.Public()}}
			if name == "ecdsa-p256" {
				// The ECDSA verifier of the library itself, from the PEM.
				k, err := sslsv.LoadKey(pemKey)
				if err != nil {
					t.Fatal(err)
				}
				sv, err := sslsv.NewECDSASignerVerifierFromSSLibKey(k)
				if err != nil {
					t.Fatal(err)
				}
				verifiers["sslib-ecdsa"] = sv
			}
			for vn, v := range verifiers {
				ev, err := ssldsse.NewEnvelopeVerifier(v)
				if err != nil {
					t.Fatal(err)
				}
				_, body, err := ev.VerifyAndDecode(ctx, &e)
				if err != nil {
					t.Fatalf("%s: %v", vn, err)
				}
				var got Statement
				if err := json.Unmarshal(body, &got); err != nil || got.PredicateType != PredicateType {
					t.Fatalf("%s: %v %q", vn, err, got.PredicateType)
				}
				// A changed payload does not verify.
				bad := e
				bad.PayloadType = "text/plain"
				if _, err := ev.Verify(ctx, &bad); err == nil {
					t.Errorf("%s: a changed payload type verifies", vn)
				}
			}
			// Another key does not verify.
			other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			ev, _ := ssldsse.NewEnvelopeVerifier(cosignLikeVerifier{&other.PublicKey})
			if _, err := ev.Verify(ctx, &e); err == nil {
				t.Error("another key verifies")
			}
			// The reason for no keyid in the envelope: with the key
			// version name as the keyid, the library skips the signature.
			withID := e
			withID.Signatures = []ssldsse.Signature{{KeyID: kmsLikeSigner{}.KeyID(), Sig: e.Signatures[0].Sig}}
			ev, _ = ssldsse.NewEnvelopeVerifier(cosignLikeVerifier{key.Public()})
			if _, err := ev.Verify(ctx, &withID); err == nil {
				t.Error("a keyid of the key version name verifies: the keyid can go back into the envelope")
			}
		})
	}
}
