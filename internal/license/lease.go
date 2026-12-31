// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

// Package license checks the rolling license leases of an install
// (docs/license.md, and the lease format v1 in the design notes).
//
// A lease is a small token that our license server signs with Ed25519:
//
//	jvl1.<base64url(payload JSON)>.<base64url(Ed25519 signature of the payload bytes)>
//
// The controller keeps the current lease in the state store, asks for a
// new lease once a day, and checks the lease locally. No network call is
// on the job path.
//
// Rules:
//   - The license never refuses a job. Without a valid lease the install
//     runs in degraded mode: at most DegradedRunners runners at the
//     same time (VMs, warm pool VMs, worker pool jobs and serverless
//     tasks together), a line in the job summary and warnings.
//   - Never log a lease token or a key. Log the lease_id only.
//   - An error of the license server never changes the state.
package license

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Prefix starts each lease token of format version 1.
const Prefix = "jvl1."

// FormatVersion is the value of the payload field v.
const FormatVersion = 1

// DegradedRunners is the largest number of runners at the same time in
// degraded mode (the free tier level), for all runtimes together.
const DegradedRunners = 2

// MaxLeaseDays is the longest lease that the license server issues: an
// air-gapped lease of at most 400 days. A daily lease is much shorter.
const MaxLeaseDays = 400

// MaxLeaseDuration is the longest time from issued_at to expires_at that
// the controller accepts: MaxLeaseDays and one day of margin. A longer
// lease is not valid, also with a good signature. Thus a signing mistake
// or a leaked signing request cannot make a lease that lasts for years.
const MaxLeaseDuration = (MaxLeaseDays + 1) * 24 * time.Hour

// Tiers are the valid values of the payload field tier.
var Tiers = []string{"free", "starter", "growth", "scale", "unlimited"}

// Lease is the payload of a lease token.
type Lease struct {
	V         int    `json:"v"`
	LeaseID   string `json:"lease_id"`
	Prev      string `json:"prev"`
	InstallID string `json:"install_id"`
	LicenseID string `json:"license_id"`
	Tier      string `json:"tier"`
	// Orgs is in the format for compatibility. It is always empty in v1,
	// and the controller ignores it: a license covers all organizations
	// of the legal entity.
	Orgs      []int64   `json:"orgs"`
	JobLimit  int64     `json:"job_limit"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Kid       string    `json:"kid"`
	// ProjectHash is optional (format v1 still): Hash(license_id, the
	// cloud project ID), or of the install ID on a home lab. The server
	// copies it from the refresh request. When it is set, the lease is
	// valid only for an install with the same value (ProjectMatches).
	// Empty: an older lease, or an air-gap lease without a project.
	ProjectHash string `json:"project_hash,omitempty"`
}

// ProjectMatches tells if the lease is for this cloud project (GCP: the
// project ID) or, with project empty, for this install ID (home lab).
// A lease without project_hash matches each project.
func (l Lease) ProjectMatches(project, installID string) bool {
	if l.ProjectHash == "" {
		return true
	}
	return l.ProjectHash == Hash(l.LicenseID, ProjectValue(project, installID))
}

// ProjectValue is the value of project_hash: the cloud project ID, or
// the install ID when the project is empty (home lab).
func ProjectValue(project, installID string) string {
	if project != "" {
		return project
	}
	return installID
}

// Verification errors.
var (
	ErrFormat     = errors.New("license: the lease is not a jvl1 token")
	ErrUnknownKey = errors.New("license: the lease has an unknown key ID")
	ErrSignature  = errors.New("license: the lease signature is not valid")
	ErrPayload    = errors.New("license: the lease payload is not valid")
)

// Verifier checks lease tokens with a set of public keys by key ID.
type Verifier struct {
	// Keys maps a key ID (kid) to an Ed25519 public key.
	Keys map[string]ed25519.PublicKey
	// AllowDevKeys accepts the key IDs that start with "dev-". Only a
	// build with the tag jobvm_devkeys does this (DefaultVerifier).
	AllowDevKeys bool
}

// b64 decodes base64url without padding (the contract: a padded token
// is not valid).
func b64(s string) ([]byte, error) {
	return base64.RawURLEncoding.Strict().DecodeString(s)
}

// Verify parses a token, checks the key ID and the signature, and checks
// the payload fields. It does not check the time: Evaluate does that.
func (v Verifier) Verify(token string) (Lease, error) {
	token = strings.TrimSpace(token)
	rest, ok := strings.CutPrefix(token, Prefix)
	if !ok {
		return Lease{}, ErrFormat
	}
	p64, s64, ok := strings.Cut(rest, ".")
	if !ok || strings.Contains(s64, ".") {
		return Lease{}, ErrFormat
	}
	payload, err := b64(p64)
	if err != nil {
		return Lease{}, fmt.Errorf("%w: payload: %v", ErrFormat, err)
	}
	sig, err := b64(s64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return Lease{}, fmt.Errorf("%w: signature encoding", ErrFormat)
	}
	var l Lease
	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&l); err != nil {
		return Lease{}, fmt.Errorf("%w: %v", ErrPayload, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Lease{}, fmt.Errorf("%w: trailing data", ErrPayload)
	}
	if l.Kid == "" {
		return Lease{}, fmt.Errorf("%w: no kid", ErrUnknownKey)
	}
	key, ok := v.Keys[l.Kid]
	if !ok || len(key) != ed25519.PublicKeySize || (strings.HasPrefix(l.Kid, "dev-") && !v.AllowDevKeys) {
		return Lease{}, fmt.Errorf("%w: %q", ErrUnknownKey, l.Kid)
	}
	if !ed25519.Verify(key, payload, sig) {
		return Lease{}, ErrSignature
	}
	if err := l.check(); err != nil {
		return Lease{}, err
	}
	return l, nil
}

// peekIDs reads the lease_id and the license_id of a token without a
// check of the key or the signature. Use it only to find the IDs that the
// refresh sends for a lease whose key ID the controller does not know
// (ErrUnknownKey, a key that the release removed). The server checks the
// IDs itself, so a wrong value gets an error and no lease. Never use the
// result for the license state. ok is false when the token has no valid
// lease_id or no license_id.
func peekIDs(token string) (leaseID, licenseID string, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(token), Prefix)
	if !found {
		return "", "", false
	}
	p64, _, found := strings.Cut(rest, ".")
	if !found {
		return "", "", false
	}
	payload, err := b64(p64)
	if err != nil {
		return "", "", false
	}
	var l struct {
		LeaseID   string `json:"lease_id"`
		LicenseID string `json:"license_id"`
	}
	if json.Unmarshal(payload, &l) != nil || !validID(l.LeaseID) || l.LicenseID == "" {
		return "", "", false
	}
	return l.LeaseID, l.LicenseID, true
}

func validID(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 16 && s == strings.ToLower(s)
}

// validHash tells if s is a lowercase hex SHA-256.
func validHash(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && s == strings.ToLower(s)
}

// check checks the payload fields of a signed lease.
func (l Lease) check() error {
	bad := func(f string, a ...any) error { return fmt.Errorf("%w: "+f, append([]any{ErrPayload}, a...)...) }
	switch {
	case l.V != FormatVersion:
		return bad("v is %d, want %d", l.V, FormatVersion)
	case !validID(l.LeaseID):
		return bad("lease_id is not 128-bit hex")
	case l.Prev != "" && !validID(l.Prev):
		return bad("prev is not 128-bit hex")
	case l.InstallID == "":
		return bad("no install_id")
	case !slices.Contains(Tiers, l.Tier):
		return bad("unknown tier %q", l.Tier)
	case l.JobLimit < 0:
		return bad("job_limit is negative")
	case l.IssuedAt.IsZero() || l.ExpiresAt.IsZero():
		return bad("no issued_at or expires_at")
	case !l.ExpiresAt.After(l.IssuedAt):
		return bad("expires_at is not after issued_at")
	case l.ExpiresAt.Sub(l.IssuedAt) > MaxLeaseDuration:
		return bad("the lease lasts more than %d days", MaxLeaseDays+1)
	case l.ProjectHash != "" && !validHash(l.ProjectHash):
		return bad("project_hash is not hex SHA-256")
	}
	return nil
}
