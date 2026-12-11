// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// ProofHeader is the HTTP header of the telemetry proof
// (docs/telemetry.md, "Proof of the license").
const ProofHeader = "X-JobVM-Proof"

// proofLabel is the message of the key derivation (version 1).
const proofLabel = "jobvm-telemetry-v1"

// Proof returns the value of ProofHeader for a send at time t:
//
//	key   = HMAC-SHA256(key: license_id, message: "jobvm-telemetry-v1")
//	proof = "v1=" + lowercase hex(HMAC-SHA256(key, install_id + "|" + YYYY-MM-DD))
//
// The day is the UTC date of t. The license server knows the license ID
// of a licensed install, so it can calculate the same value. Thus the
// server can tell that the sender knows the license ID, and not only the
// install ID. The license ID itself is never in the request.
//
// Proof returns "" when the license ID or the install ID is not valid
// (for example, an install without a license). Then the request has no
// proof header.
func Proof(licenseID, installID string, t time.Time) string {
	if !ValidLicenseID(licenseID) || !ValidInstallID(installID) {
		return ""
	}
	k := hmac.New(sha256.New, []byte(licenseID))
	k.Write([]byte(proofLabel))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(installID + "|" + t.UTC().Format(time.DateOnly)))
	return "v1=" + hex.EncodeToString(m.Sum(nil))
}

// proofLicenseID returns the license ID for the proof: the license ID of
// the current lease, else the configured license ID. The server links
// the install to the license of its lease, so the lease value comes
// first.
func proofLicenseID(in Input) string {
	if ValidLicenseID(in.LicenseID) {
		return in.LicenseID
	}
	return in.Facts.LicenseID
}
