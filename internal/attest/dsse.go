// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package attest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
)

// PayloadType is the DSSE payload type of an in-toto statement.
const PayloadType = "application/vnd.in-toto+json"

// Envelope is a DSSE envelope.
type Envelope struct {
	PayloadType string      `json:"payloadType"`
	Payload     string      `json:"payload"` // base64 (standard)
	Signatures  []Signature `json:"signatures"`
}

// Signature is one DSSE signature.
type Signature struct {
	KeyID string `json:"keyid,omitempty"`
	Sig   string `json:"sig"` // base64 (standard)
}

// PAE is the DSSE pre-authentication encoding of a payload.
func PAE(payloadType string, payload []byte) []byte {
	b := []byte("DSSEv1 " + strconv.Itoa(len(payloadType)) + " " + payloadType + " " + strconv.Itoa(len(payload)) + " ")
	return append(b, payload...)
}

// Signer signs the SHA-256 digest of a DSSE pre-authentication encoding.
type Signer interface {
	// KeyID names the key for the event job.attestation ("" for a dry
	// run). The envelope does not have it: see Sign.
	KeyID() string
	// SignDigest returns the signature of a SHA-256 digest: ASN.1 DER for
	// ECDSA, PKCS #1 v1.5 for RSA. A dry-run signer returns nil.
	SignDigest(ctx context.Context, digest []byte) ([]byte, error)
}

// DryRun is a signer that signs nothing: the envelope has no signature.
type DryRun struct{}

// KeyID implements Signer.
func (DryRun) KeyID() string { return "" }

// SignDigest implements Signer.
func (DryRun) SignDigest(context.Context, []byte) ([]byte, error) { return nil, nil }

// Sign makes the envelope of a statement. A dry-run signer gives an
// envelope with no signature.
//
// The signature has no keyid. A DSSE verifier with a PEM public key
// (cosign verify-blob-attestation --key, go-securesystemslib/dsse) makes
// its own keyid from the key, and it skips a signature with a different
// keyid. A Cloud KMS key version name as the keyid thus stops these
// verifiers (interop_test.go).
func Sign(ctx context.Context, s Signer, st Statement) (Envelope, error) {
	payload, err := json.Marshal(st)
	if err != nil {
		return Envelope{}, err
	}
	env := Envelope{PayloadType: PayloadType, Payload: base64.StdEncoding.EncodeToString(payload), Signatures: []Signature{}}
	d := sha256.Sum256(PAE(PayloadType, payload))
	sig, err := s.SignDigest(ctx, d[:])
	if err != nil {
		return Envelope{}, err
	}
	if sig != nil {
		env.Signatures = append(env.Signatures, Signature{Sig: base64.StdEncoding.EncodeToString(sig)})
	}
	return env, nil
}

// ErrUnsigned is the error of Verify for an envelope without a signature
// (a dry run).
var ErrUnsigned = errors.New("the envelope has no signature (dry run)")

// ErrBadSignature is the error of Verify when no signature is valid.
var ErrBadSignature = errors.New("no valid signature for the key")

// Verify checks the envelope with a public key (ECDSA or RSA PKCS #1
// v1.5, SHA-256) and returns the statement. It checks the payload type,
// the statement type and the predicate type.
func Verify(env Envelope, pub crypto.PublicKey) (Statement, error) {
	if env.PayloadType != PayloadType {
		return Statement{}, fmt.Errorf("payload type %q, want %q", env.PayloadType, PayloadType)
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return Statement{}, fmt.Errorf("payload: %w", err)
	}
	if len(env.Signatures) == 0 {
		return Statement{}, ErrUnsigned
	}
	d := sha256.Sum256(PAE(env.PayloadType, payload))
	ok := false
	for _, s := range env.Signatures {
		sig, err := base64.StdEncoding.DecodeString(s.Sig)
		if err != nil {
			continue
		}
		switch k := pub.(type) {
		case *ecdsa.PublicKey:
			ok = ecdsa.VerifyASN1(k, d[:], sig)
		case *rsa.PublicKey:
			ok = rsa.VerifyPKCS1v15(k, crypto.SHA256, d[:], sig) == nil
		default:
			return Statement{}, fmt.Errorf("key type %T is not supported", pub)
		}
		if ok {
			break
		}
	}
	if !ok {
		return Statement{}, ErrBadSignature
	}
	var st Statement
	if err := json.Unmarshal(payload, &st); err != nil {
		return Statement{}, fmt.Errorf("statement: %w", err)
	}
	if st.Type != StatementType || st.PredicateType != PredicateType {
		return Statement{}, fmt.Errorf("statement type %q, predicate type %q: not a runtime trace", st.Type, st.PredicateType)
	}
	return st, nil
}

// ParsePublicKey reads a PEM public key (PKIX, the format of Cloud KMS
// getPublicKey and of cosign).
func ParsePublicKey(b []byte) (crypto.PublicKey, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("no PEM block")
	}
	pub, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	switch pub.(type) {
	case *ecdsa.PublicKey, *rsa.PublicKey:
		return pub, nil
	}
	return nil, fmt.Errorf("key type %T is not supported", pub)
}
