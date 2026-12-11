// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

// Outbound hosts (docs/telemetry.md, schema v1.1 of the server). The
// controller has no source of outbound bytes yet, so no payload has the
// egress field. With the opt-in, the payload has "share_hosts": true.
//
// Operator decision (2026-11-23): the payload never has a raw outbound
// host name. It has bytes and request counts for each host of the fixed
// list EcosystemHosts, and exactly three buckets for all other
// destinations. Only the opt-in setting telemetry_share_hosts = true
// (design partners) sends the full host list.

// EcosystemHosts are the public package and image hosts that the payload
// can name. The list is in the code and in docs/telemetry.md. A change of
// the list is a change of the disclosure.
var EcosystemHosts = []string{
	// npm and Yarn
	"registry.npmjs.org", "registry.yarnpkg.com",
	// PyPI
	"pypi.org", "files.pythonhosted.org",
	// Go modules
	"proxy.golang.org", "sum.golang.org",
	// Maven Central and Gradle
	"repo1.maven.org", "repo.maven.apache.org", "plugins.gradle.org", "services.gradle.org",
	// Rust crates
	"crates.io", "static.crates.io", "index.crates.io",
	// RubyGems
	"rubygems.org",
	// Docker Hub (the registry, the token service and the blob CDN)
	"registry-1.docker.io", "auth.docker.io", "production.cloudflare.docker.com",
	// GitHub Container Registry and GitHub downloads
	"ghcr.io", "pkg-containers.githubusercontent.com", "github.com", "codeload.github.com",
	"objects.githubusercontent.com", "release-assets.githubusercontent.com",
	// Ubuntu packages
	"archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com",
	// Tool downloads
	"dl.google.com", "nodejs.org",
}

// The buckets for all destinations that are not in EcosystemHosts.
const (
	HostOtherPublic   = "other-public"
	HostPrivate       = "private-address"
	HostCloudProvider = "cloud-provider-api"
)

// cloudSuffixes are the API domains of cloud providers. The eBPF host
// group (ebpf/internal/hostgroup) uses them; TestEBPFHostGroupsMatch
// keeps the two lists the same.
var cloudSuffixes = []string{
	".googleapis.com", ".amazonaws.com", ".azure.com", ".windows.net", ".azure.net",
	".microsoft.com", ".cloud.google.com", ".oraclecloud.com", ".digitaloceanspaces.com",
	".cloudflarestorage.com",
}

// internalSuffixes are DNS names that never resolve on the internet. The
// eBPF host group uses them too.
var internalSuffixes = []string{
	".internal", ".local", ".localdomain", ".lan", ".home.arpa", ".corp", ".intranet", ".private",
}

var ecosystem = func() map[string]bool {
	m := make(map[string]bool, len(EcosystemHosts))
	for _, h := range EcosystemHosts {
		m[h] = true
	}
	return m
}()

// ValidHostClass tells if g is a host group that the eBPF plugin can
// report (ebpf/internal/hostgroup): a host of EcosystemHosts or one of
// the three buckets. The job end uses it for the host groups of the eBPF
// health report (internal/jobend).
func ValidHostClass(g string) bool {
	return ecosystem[g] || g == HostOtherPublic || g == HostPrivate || g == HostCloudProvider
}
