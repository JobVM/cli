#!/bin/sh
# install.sh: install the jobvm CLI from a release of github.com/jobvm/cli.
#
# Usage:
#   curl -fsSL https://github.com/jobvm/cli/releases/latest/download/install.sh | sh
#
# Settings (environment variables):
#   JOBVM_VERSION         the release: latest (default), X.Y.Z or vX.Y.Z.
#   JOBVM_INSTALL_DIR     the folder for jobvm (default: $HOME/.local/bin).
#   JOBVM_REQUIRE_COSIGN  1: stop when cosign is not on PATH. Use it on a
#                         production host.
#
# The script:
#   1. Finds the archive of this system: linux or darwin, amd64 or arm64.
#   2. Downloads the archive and SHA256SUMS of the release.
#   3. When cosign is on PATH, verifies the signature of SHA256SUMS
#      (SHA256SUMS.sigstore.json): keyless, from the release workflow of
#      jobvm/cli at the tag of the release. Without cosign, it prints a
#      warning on stderr and continues.
#   4. Compares the SHA-256 of the archive with SHA256SUMS.
#   5. Puts jobvm in the folder and runs "jobvm version".
#
# It needs curl, tar, and sha256sum or shasum. For Windows, download
# jobvm-windows-amd64.zip or jobvm-windows-arm64.zip from the release page.
#
# scripts/cli-release.sh of the JobVM source repository writes this file
# to the mirror jobvm/cli, and the release workflow adds it to each
# release. scripts/cli-release/install-test.sh is its test.
set -eu

repo=jobvm/cli
base="https://github.com/$repo"
issuer=https://token.actions.githubusercontent.com

say() { printf 'jobvm install: %s\n' "$*"; }
die() {
  printf 'jobvm install: error: %s\n' "$*" >&2
  exit 1
}

# main holds all steps. sh runs nothing before it reads the last line,
# so a download that stops in the middle of this file runs no step.
main() {
case "${1:-}" in
  -h | --help)
    sed -n '2,24p' "$0" 2>/dev/null | sed 's/^# \{0,1\}//' || true
    exit 0
    ;;
  "") ;;
  *) die "unknown argument $1; use the environment variables (see --help)" ;;
esac

version=${JOBVM_VERSION:-latest}
if [ -n "${JOBVM_INSTALL_DIR:-}" ]; then
  dir=$JOBVM_INSTALL_DIR
else
  [ -n "${HOME:-}" ] || die "HOME is not set; set JOBVM_INSTALL_DIR"
  dir="$HOME/.local/bin"
fi

for t in curl tar; do
  command -v "$t" >/dev/null 2>&1 || die "$t is not on PATH"
done
if command -v sha256sum >/dev/null 2>&1; then
  sha256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
  die "sha256sum or shasum is not on PATH"
fi

# 1. The system.
kernel=$(uname -s)
case "$kernel" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  MINGW* | MSYS* | CYGWIN* | Windows_NT)
    die "for Windows, download jobvm-windows-amd64.zip or jobvm-windows-arm64.zip from $base/releases, unpack jobvm.exe, and put it in a folder on your PATH"
    ;;
  *) die "the release has no jobvm for the system $kernel" ;;
esac
machine=$(uname -m)
case "$machine" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) die "the release has no jobvm for the CPU $machine" ;;
esac
# A shell under Rosetta 2 says x86_64 on an Apple silicon Mac.
if [ "$os/$arch" = darwin/amd64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then
  arch=arm64
fi
archive="jobvm-$os-$arch.tar.gz"

# The tag. "latest" follows the redirect of /releases/latest. GitHub
# does not mark a pre-release (for example v0.1.0-rc.1) as the latest.
case "$version" in
  latest)
    url=$(curl -fsSLI --proto '=https' --retry 3 -o /dev/null -w '%{url_effective}' "$base/releases/latest") ||
      die "cannot read $base/releases/latest"
    tag=${url##*/releases/tag/}
    [ "$tag" != "$url" ] || die "$repo has no latest release ($base/releases/latest goes to $url); set JOBVM_VERSION"
    ;;
  v*) tag=$version ;;
  *) tag="v$version" ;;
esac
nl='
'
cr=$(printf '\r')
case "$tag" in
  *"$nl"*|*"$cr"*) die "the version $tag is not vMAJOR.MINOR.PATCH[-PRE]" ;;
esac
printf '%s\n' "$tag" | grep -Eqx 'v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?' ||
  die "the version $tag is not vMAJOR.MINOR.PATCH[-PRE]"

tmp=$(mktemp -d 2>/dev/null || mktemp -d -t jobvm-install)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

download() {
  curl -fsSL --proto '=https' --retry 3 -o "$2" "$1" || die "cannot download $1"
}

# 2. The downloads.
rel="$base/releases/download/$tag"
say "release $tag of $repo, archive $archive"
download "$rel/SHA256SUMS" "$tmp/SHA256SUMS"
download "$rel/$archive" "$tmp/$archive"

# 3. The signature of SHA256SUMS.
# The certificate identity has the exact case of the GitHub organization
# name (JobVM). cosign compares it as a string, so "jobvm/cli" fails.
identity="https://github.com/JobVM/cli/.github/workflows/release.yml@refs/tags/$tag"
if command -v cosign >/dev/null 2>&1; then
  download "$rel/SHA256SUMS.sigstore.json" "$tmp/SHA256SUMS.sigstore.json"
  if ! cosign verify-blob --bundle "$tmp/SHA256SUMS.sigstore.json" \
    --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" \
    "$tmp/SHA256SUMS" </dev/null >"$tmp/cosign.log" 2>&1; then
    cat "$tmp/cosign.log" >&2
    die "cosign verify-blob failed: SHA256SUMS of $tag has no valid signature of $identity"
  fi
  say "cosign: SHA256SUMS has a valid signature of $identity"
elif [ "${JOBVM_REQUIRE_COSIGN:-}" = 1 ]; then
  die "cosign is not on PATH, and JOBVM_REQUIRE_COSIGN=1"
else
  # The warning goes to stderr, so that it stays visible when stdout goes
  # to a log (audit finding A-09).
  {
    printf '\n'
    printf 'jobvm install: WARNING: the signature of SHA256SUMS is NOT verified: cosign is not on PATH.\n'
    printf 'jobvm install: WARNING: the SHA-256 check that follows finds a broken download, not a changed release.\n'
    printf 'jobvm install: WARNING: for a production host, install cosign and run this script again with JOBVM_REQUIRE_COSIGN=1.\n'
    printf '\n'
  } >&2
fi

# 4. The SHA-256 of the archive.
want=$(awk -v n="$archive" '$2 == n || $2 == "*" n { print $1; exit }' "$tmp/SHA256SUMS")
[ -n "$want" ] || die "SHA256SUMS of $tag has no line for $archive"
got=$(sha256 "$tmp/$archive")
[ "$got" = "$want" ] || die "the SHA-256 of $archive is $got, SHA256SUMS says $want"
say "SHA-256 of $archive: OK"

# 5. The install. mv replaces an old jobvm in one step.
mkdir -p "$tmp/x"
tar -xzf "$tmp/$archive" -C "$tmp/x" jobvm || die "$archive has no file jobvm"
mkdir -p "$dir" || die "cannot make the folder $dir"
stage_bin="$dir/.jobvm.new.$$"
cp "$tmp/x/jobvm" "$stage_bin" || { rm -f "$stage_bin"; die "cannot write to $dir"; }
chmod 755 "$stage_bin" || { rm -f "$stage_bin"; die "cannot chmod $stage_bin"; }
mv -f "$stage_bin" "$dir/jobvm" || { rm -f "$stage_bin"; die "cannot write $dir/jobvm"; }
say "installed $dir/jobvm"
# </dev/null: with "curl ... | sh", stdin is the rest of this script.
out=$("$dir/jobvm" version </dev/null 2>&1) || die "$dir/jobvm version failed: $out"
say "$out"

case ":$PATH:" in
  *":$dir:"*)
    found=$(command -v jobvm 2>/dev/null || true)
    if [ -n "$found" ] && [ "$found" != "$dir/jobvm" ]; then
      say "note: jobvm on your PATH is $found, not $dir/jobvm"
    fi
    ;;
  *)
    say "$dir is not on your PATH. Add it, for example:"
    # The single quotes are correct: the user's shell expands $PATH.
    # shellcheck disable=SC2016
    printf '  export PATH="%s:$PATH"\n' "$dir"
    ;;
esac
}

main "$@"
