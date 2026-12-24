// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	scrubpkg "github.com/jobvm/cli/internal/scrub"
)

// The diagnostic archive (jobvm logs --full) must never hold a secret.
// Three layers protect it:
//
//  1. VM metadata: an allow list of keys. Each other key is dropped, and
//     only its name stays in the archive.
//  2. All text: scrub replaces values that look like secrets (tokens
//     with a known form, private keys, bearer tokens, JWTs, signed URL parts,
//     passwords in URLs, long base64 blobs, key=value pairs whose key
//     names a secret). It scrubs each string before the JSON encoding.
//  3. The check (leak) of each file before the write. It has its own rules
//     and its own decoder, so it can find what scrub misses. The command
//     removes the text that it finds (archive.removeLeaks).
//
// A secret with another form can still stay. The user must read the
// archive before the send.

// metadataAllow are the VM metadata keys whose values go into the
// archive. They hold settings, names and paths, never secrets. A key
// that names a secret (secret, token, jit, password, key) is not here.
var metadataAllow = map[string]bool{
	"jobvm-version": true, "jobvm-job-id": true, "jobvm-run-id": true, "jobvm-attempt": true,
	"jobvm-owner": true, "jobvm-repo": true, "jobvm-workflow": true, "jobvm-labels": true,
	"jobvm-extras": true, "jobvm-isolation": true, "jobvm-runner-version": true, "jobvm-pool": true,
	"jobvm-github-host": true, "jobvm-github-web": true, "jobvm-runner-download-url": true,
	"jobvm-installation-id": true, "jobvm-retry": true, "jobvm-fail-reason": true, "jobvm-debug": true,
	"jobvm-debug-pause": true, "jobvm-debug-max": true, "jobvm-debug-notice": true, "jobvm-debug-hold": true, "jobvm-debug-until": true, "jobvm-debug-job-secs": true,
	"jobvm-ssh": true, "jobvm-gpu": true, "jobvm-zram": true, "jobvm-sticky": true,
	"jobvm-sticky-disk": true, "jobvm-sticky-ref": true, "jobvm-sticky-save": true, "jobvm-sticky-source": true, "jobvm-sticky-saving": true,
	"jobvm-traceparent": true, "jobvm-insert-start": true,
	"jobvm-egress-race": true, "jobvm-strict-egress": true, "jobvm-strict-egress-allow": true, "jobvm-install-docker": true, "jobvm-no-proxy": true,
	"jobvm-cache-backend": true, "jobvm-cache-bucket": true, "jobvm-cache-bundle": true,
	"jobvm-cache-prefix": true, "jobvm-cache-repo": true, "jobvm-cache-fs-root": true,
	"jobvm-cache-s3-endpoint": true, "jobvm-cache-s3-region": true, "jobvm-cache-s3-path-style": true,
	"jobvm-cache-write-ref": true, "jobvm-cache-default-ref": true, "jobvm-cache-job": true, "jobvm-config-ref": true, "jobvm-scripts-ref": true,
	"jobvm-build-caches": true, "jobvm-git-cache": true, "jobvm-git-restore-check": true, "jobvm-git-restore-max-mib": true, "jobvm-docker-cache": true, "jobvm-archive-ram": true, "jobvm-archive-ram-min-mib": true,
	"jobvm-docker-cache-repo": true, "jobvm-docker-cache-gate": true, "jobvm-docker-cache-backend": true, "jobvm-cache-repo-id": true, "jobvm-runner-id": true, "jobvm-registry-mirrors": true, "jobvm-ebpf": true, "jobvm-ebpf-args": true,
	"jobvm-ebpf-parts": true, "jobvm-ebpf-upload-url": true, "jobvm-ebpf-file-limits": true, "jobvm-launch-at": true, "jobvm-swap-at": true,
	"jobvm-ebpf-security": true, "jobvm-ebpf-summary-url": true,
	"jobvm-ebpf-profile-export": true, "jobvm-ebpf-profile-endpoint": true,
	"jobvm-otel": true, "jobvm-otel-endpoint": true, "jobvm-otelcol": true, "jobvm-otelcol-bundle": true,
	"jobvm-bundle-check": true, "jobvm-cache-bundle-sha256": true, "jobvm-otelcol-bundle-sha256": true,
	"jobvm-otel-logs": true, "jobvm-otel-logs-severity": true, "jobvm-otel-logs-max-bytes": true,
	"jobvm-otel-datadog-site": true, "jobvm-job-otlp": true, "jobvm-job-otlp-max-bytes": true,
	"jobvm-arch": true, "jobvm-image": true, "jobvm-image-name": true, "jobvm-os": true, "jobvm-family": true, "jobvm-vcpu": true, "jobvm-region": true, "jobvm-scope": true,
	"jobvm-spot-strategy": true, "jobvm-disk-gb": true, "jobvm-disk-gb-hour": true, "jobvm-price-hour": true,
	"jobvm-overflow-from": true, "jobvm-cache-region": true, "jobvm-region-reason": true, "jobvm-preset": true, "jobvm-fleet": true, "jobvm-deadline": true,
	"enable-oslogin": true, "google-logging-enable": true, "serial-port-logging-enable": true,
	// A GitLab job VM (internal/gitlab/vm.go). Not jobvm-runner-token and
	// not the fetch nonce jobvm-runner-token-fetch.
	"jobvm-forge": true, "jobvm-forge-url": true, "jobvm-gitlab-wait-timeout": true, "jobvm-gitlab-cache-bucket": true,
	"jobvm-gitlab-project-id": true, "jobvm-gitlab-job-id": true, "jobvm-gitlab-tag": true,
}

// metadataScripts are allowed keys whose values are scripts. The archive
// has their size and SHA-256, not the text (the text is in the JobVM
// source of the same version).
var metadataScripts = map[string]bool{
	"startup-script": true, "windows-startup-script-ps1": true, "jobvm-otel-lib": true, "jobvm-registry-proxy": true,
	"jobvm-egress-proxy": true, "jobvm-agent-gz": true,
}

// secretName tells if a key name names a secret. An allowed key with such
// a name is dropped too (a second guard for the allow list).
func secretName(k string) bool {
	k = strings.ToLower(k)
	for _, w := range []string{"secret", "token", "jit", "password", "passwd", "credential", "private", "-key", "_key", "apikey", "auth"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

// filterMetadata returns the allowed metadata, the script digests, and
// the names of the dropped keys.
func filterMetadata(items map[string]string) (kept map[string]string, scripts map[string]string, dropped []string) {
	kept, scripts = map[string]string{}, map[string]string{}
	for k, v := range items {
		switch {
		case metadataScripts[k]:
			sum := sha256.Sum256([]byte(v))
			scripts[k] = fmt.Sprintf("%d bytes, sha256 %s", len(v), hex.EncodeToString(sum[:]))
		case metadataAllow[k] && !secretName(k):
			kept[k] = scrub(v)
		default:
			dropped = append(dropped, k)
		}
	}
	sort.Strings(dropped)
	return kept, scripts, dropped
}

const redacted = scrubpkg.Redacted

// scrub replaces values that look like secrets (internal/scrub).
func scrub(s string) string { return scrubpkg.Text(s) }

// leak returns the name of the first secret form in s, or "".
func leak(s string) string { return scrubpkg.Leak(s) }
