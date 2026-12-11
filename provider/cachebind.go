// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

// The cache account binding (docs/cloud-access.md, "Keyless cache").
//
// The keyless cache binds the service account of a VM to the repository
// of its job. Before 2026-11-26, the controller checked the account
// against the current repo_service_accounts map only. A change of the map
// thus refused the cache calls of the VMs that started before the change
// (research E2, defect D2: 47 of 64 jobs lost the cache).
//
// Now the controller also writes a binding to the VM metadata at launch:
// an HMAC of the VM name, the repository and the account that the
// controller gave the VM. The key comes from an install secret, so job
// code cannot make a binding for another repository or account. The
// cache endpoint accepts a VM when the current map accepts it, or when
// the binding of the VM is valid for its name, repository and account.

// MetaCacheBind is the VM metadata key of the binding.
const MetaCacheBind = "jobvm-cache-bind"

// cacheBindVersion is the prefix of a binding value.
const cacheBindVersion = "v1."

// CacheBindKey derives the binding key from an install secret (GCP: the
// webhook secret, JOBVM_WEBHOOK_SECRET). An empty secret gives nil: no
// binding.
func CacheBindKey(secret string) []byte {
	if secret == "" {
		return nil
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("jobvm cache account binding v1"))
	return m.Sum(nil)
}

// CacheBind returns the binding of a VM. account is the service account
// of the launch request: "" is the runner service account (the default
// account of the provider).
func CacheBind(key []byte, name, repo, account string) string {
	return cacheBindVersion + base64.RawURLEncoding.EncodeToString(cacheBindMAC(key, name, repo, account))
}

// CacheBindOK tells if tag is the binding of the VM name, repository and
// account. It is false for an empty key or tag.
func CacheBindOK(key []byte, tag, name, repo, account string) bool {
	if len(key) == 0 || tag == "" {
		return false
	}
	raw, ok := strings.CutPrefix(tag, cacheBindVersion)
	if !ok {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return false
	}
	return hmac.Equal(got, cacheBindMAC(key, name, repo, account))
}

func cacheBindMAC(key []byte, name, repo, account string) []byte {
	m := hmac.New(sha256.New, key)
	// NUL separates the parts: no part can hold a NUL.
	m.Write([]byte(name + "\x00" + repo + "\x00" + account))
	return m.Sum(nil)
}
