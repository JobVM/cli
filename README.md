# jobvm CLI

`jobvm` is the command-line tool of JobVM. JobVM runs self-hosted GitHub
Actions runners on Google Cloud VMs in your own project.

The CLI writes the Terraform configuration of an install (`jobvm init`),
checks an install (`jobvm doctor`), and shows the logs, the costs, the
usage and the upgrade steps of an install. The controller of JobVM is a
container image. Its source is not in this repository.

## Install

On Linux and macOS, run:

```sh
curl -fsSL https://github.com/jobvm/cli/releases/latest/download/install.sh | sh
```

`install.sh` downloads the archive of your system from the latest
release and compares its SHA-256 with `SHA256SUMS`. When `cosign` is on
your `PATH`, it also verifies the signature of `SHA256SUMS`. It puts
`jobvm` in `~/.local/bin`. Set `JOBVM_INSTALL_DIR` for another folder,
and `JOBVM_VERSION=X.Y.Z` for another release (for example a
pre-release). Set `JOBVM_REQUIRE_COSIGN=1` to stop when `cosign` is not
on your `PATH`. Use it on a production host. Without `cosign`, the
installer prints a warning and checks only the SHA-256. That check finds
a broken download, not a changed release.

On Windows, or to do each step yourself, download the archive for your
system from the
[releases](https://github.com/jobvm/cli/releases) of this repository:

| System | Archive |
| --- | --- |
| Linux x86-64 | `jobvm-linux-amd64.tar.gz` |
| Linux Arm64 | `jobvm-linux-arm64.tar.gz` |
| macOS Intel | `jobvm-darwin-amd64.tar.gz` |
| macOS Apple silicon | `jobvm-darwin-arm64.tar.gz` |
| Windows x86-64 | `jobvm-windows-amd64.zip` |
| Windows Arm64 | `jobvm-windows-arm64.zip` |

Each release also has `SHA256SUMS` and `SHA256SUMS.sigstore.json`.
[Verify the download](#verify-a-download), unpack it, and put `jobvm` in
a folder on your `PATH`.

## First install

You need a Google Cloud project with billing and the role Owner,
`gcloud`, `git`, and Terraform or OpenTofu 1.9 or later. Log in, then
start the install:

```sh
gcloud auth application-default login
jobvm install --project PROJECT --region us-central1 --owner YOUR_ORG
```

`PROJECT` is the project ID, not the project name. `YOUR_ORG` is your
GitHub organization or user. The command shows the plan and asks before
it applies the plan. Then it prints the steps to create the GitHub App.
Each step in detail: [docs/ai/gcp.md](docs/ai/gcp.md). The help of each
command: `jobvm help install`.

## Verify a download

The release workflow signs `SHA256SUMS` with cosign, keyless (GitHub
OIDC and Sigstore). Replace `vX.Y.Z` with the release tag:

```sh
cosign verify-blob \
  --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "https://github.com/JobVM/cli/.github/workflows/release.yml@refs/tags/vX.Y.Z" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
```

## Build from source

You need the Go version of `go.mod`.

```sh
git clone https://github.com/jobvm/cli && cd cli
git checkout vX.Y.Z
CGO_ENABLED=0 go build -trimpath \
  -ldflags "-X github.com/jobvm/cli/internal/version.Version=X.Y.Z" \
  -o jobvm ./cmd/jobvm
go test ./...
```

A build without `-ldflags` reads the version from the Go build info:
`go install github.com/jobvm/cli/cmd/jobvm@vX.Y.Z`, or `go build` in a
clean checkout of the tag `vX.Y.Z`, gives the version `X.Y.Z`. Each other
build is a dev build. A dev build uses other defaults. For example,
`jobvm init` then writes the module source
`git::https://github.com/jobvm/terraform-google-jobvm.git?ref=main` (the
newest release), not a release tag.

Some tests compare the CLI with the Terraform module and the docs of the
JobVM source repository. They skip in this repository.

## Contributions

This repository is a generated mirror: each commit is one JobVM release.
Open an issue for a bug or a request. We copy accepted changes into the
JobVM source by hand, so a pull request here is not merged directly.

## AI agents

`docs/ai/` has the install guides for AI coding agents and a Claude Code
skill (`docs/ai/claude-skill/SKILL.md`). Start with `docs/ai/README.md`.

## License

Apache License 2.0 (`LICENSES/Apache-2.0.txt`), except
`internal/license/`: Elastic License 2.0 (`LICENSES/Elastic-2.0.txt`).
The `jobvm` binary contains code under both licenses (SPDX expression
`Apache-2.0 AND Elastic-2.0`); `LICENSE` says this. `THIRD_PARTY_NOTICES.txt` lists the licenses
of the Go standard library and of the third-party Go modules in the
binary. Each release archive has these files. See `NOTICE`.
