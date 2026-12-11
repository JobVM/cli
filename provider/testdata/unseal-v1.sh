#!/bin/bash
# A copy of images/cloudrun/unseal.sh from before the seal key rotation
# (format v1, one key). A test checks that the controller still seals a
# value that this script opens while the rotation is off.
# Open a sealed JIT config (controller/provider/seal.go).
# Input: the sealed value on stdin ("v1.IV.CT.MAC", base64 parts) and the
# key in hex in JOBVM_SEAL_KEY (128 characters: 64 AES-256, 64 HMAC).
# Output: the JIT config on stdout. Exit code 1 on a bad value or key.
set -euo pipefail
key="${JOBVM_SEAL_KEY:-}"
if [ "${#key}" -ne 128 ]; then
  echo "unseal: JOBVM_SEAL_KEY must be 128 hex characters" >&2
  exit 1
fi
IFS=. read -r ver iv ct mac || true  # no newline at the end
if [ "$ver" != v1 ] || [ -z "${mac:-}" ]; then
  echo "unseal: bad format" >&2
  exit 1
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
printf '%s' "$iv" | base64 -d >"$tmp/iv"
printf '%s' "$ct" | base64 -d >"$tmp/ct"
want=$(cat "$tmp/iv" "$tmp/ct" | openssl dgst -sha256 -mac HMAC -macopt "hexkey:${key:64:64}" -binary | base64 -w0)
if [ "$want" != "$mac" ]; then
  echo "unseal: bad mac" >&2
  exit 1
fi
ivhex=$(od -An -tx1 -v "$tmp/iv" | tr -d ' \n')
openssl enc -d -aes-256-cbc -K "${key:0:64}" -iv "$ivhex" -in "$tmp/ct"
