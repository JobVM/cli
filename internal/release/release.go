// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package release reads the files of a JobVM release from the public
// release location (the release process notes).
//
// A release has the file SHA256SUMS (the manifest, in the format of
// sha256sum) and the files that the manifest names. The names are flat
// (for example jobvm-cache-x64.tar.gz), as GitHub release assets are. A
// caller asks for a bundle path such as jobvm-cache/jobvm-cache-x64.tar.gz;
// the Source uses its last part. Two locations exist:
//
//   - A GitHub release: the BaseURL ends with /releases/download, for
//     example https://github.com/jobvm/terraform-google-jobvm/releases/download.
//     A file is BASE/vVERSION/NAME. This is the default.
//   - A folder: any other BaseURL, for example a copy of the release
//     assets on a server of the customer. A file is BASE/VERSION/NAME.
//
// Fetch downloads a file and returns it only when its SHA-256 is the
// value in the manifest.
//
// The manifest comes from the same location as the files. Thus the
// manifest check finds a broken or changed download, but not a changed
// release. ManifestSHA256 closes that gap: the release build puts the
// SHA-256 of the manifest into the controller binary. The controller image
// has a cosign keyless signature (scripts/release.sh --sign), so the pin is
// signed with the image. A controller with a pin accepts only that
// manifest. A Source with no pin refuses each manifest (ErrNoPin), unless
// AllowUnpinned is set: without a pin, the manifest proves nothing. The
// release also has SHA256SUMS.sigstore.json, a cosign signature of the
// manifest for customers who verify by hand. The controller does not need
// it: the pin covers the same bytes.
package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"

	"github.com/jobvm/cli/internal/version"
)

// ManifestName is the file name of the manifest in a release folder.
const ManifestName = "SHA256SUMS"

// ManifestSHA256 is the SHA-256 (hex) of the manifest of the release of
// this binary. scripts/release.sh sets it with -ldflags -X. Empty: the
// binary has no pin (a development build).
var ManifestSHA256 = ""

// DefaultMaxBytes is the default limit of one file (Source.MaxBytes). A
// bundle has about 12 MB (the release process notes).
const DefaultMaxBytes = 128 << 20

// ErrChecksum tells that a file or the manifest has an unexpected SHA-256.
var ErrChecksum = errors.New("release: SHA-256 mismatch")

// ErrNoPin tells that the Source has no manifest pin. The Source then
// accepts no manifest (F-03 of the security review of 2026-11-27).
var ErrNoPin = errors.New("release: this controller has no manifest pin (a build without JOBVM_RELEASE_MANIFEST_SHA256); it does not copy from the release")

// ErrNotInRelease tells that the release or the file does not exist.
var ErrNotInRelease = errors.New("release: not in the release")

// Manifest maps a path in the release folder to its SHA-256 (hex).
type Manifest map[string]string

// ParseManifest reads the output of "sha256sum PATH...": one line for each
// file, "HEX  PATH" or "HEX *PATH". Each path must be relative and stay in
// the release folder.
func ParseManifest(b []byte) (Manifest, error) {
	m := Manifest{}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		h, p, ok := strings.Cut(line, " ")
		p = strings.TrimPrefix(strings.TrimLeft(p, " "), "*")
		if !ok || p == "" {
			return nil, fmt.Errorf("release manifest line %d: want \"SHA256  PATH\"", i+1)
		}
		if _, err := hex.DecodeString(h); err != nil || len(h) != 64 {
			return nil, fmt.Errorf("release manifest line %d: bad SHA-256 %q", i+1, h)
		}
		if err := checkPath(p); err != nil {
			return nil, fmt.Errorf("release manifest line %d: %w", i+1, err)
		}
		if _, dup := m[p]; dup {
			return nil, fmt.Errorf("release manifest line %d: %s two times", i+1, p)
		}
		m[p] = strings.ToLower(h)
	}
	if len(m) == 0 {
		return nil, errors.New("release manifest: no files")
	}
	return m, nil
}

// Lookup returns the SHA-256 of the file p. The manifest names the file
// flat (jobvm-cache-x64.tar.gz) or with its folder
// (jobvm-cache/jobvm-cache-x64.tar.gz).
func (m Manifest) Lookup(p string) (string, bool) {
	if h, ok := m[p]; ok {
		return h, true
	}
	h, ok := m[path.Base(p)]
	return h, ok
}

func checkPath(p string) error {
	if p == "" || p == "." || strings.HasPrefix(p, "/") || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsAny(p, "?#\\ \t\r\n") {
		return fmt.Errorf("bad path %q", p)
	}
	return nil
}

// Source reads release files from BaseURL/VERSION/PATH.
type Source struct {
	// BaseURL is the release location, for example
	// https://github.com/jobvm/terraform-google-jobvm/releases/download
	// (a GitHub release) or https://mirror.example.com/jobvm (a folder).
	BaseURL string
	// Client sends the requests. Nil means http.DefaultClient.
	Client *http.Client
	// PinSHA256 is the SHA-256 (hex) that the manifest must have. Empty:
	// Manifest and Fetch give ErrNoPin, unless AllowUnpinned is true.
	PinSHA256 string
	// AllowUnpinned lets a Source with no pin accept any manifest that
	// parses. Use it only for tests, or when a different check covers the
	// files. The controller never sets it.
	AllowUnpinned bool
	// MaxBytes is the size limit of one file. Zero means DefaultMaxBytes.
	MaxBytes int64

	mu    sync.Mutex
	cache map[string]Manifest // version -> manifest
}

// GitHubSuffix ends the BaseURL of a GitHub release.
const GitHubSuffix = "/releases/download"

// GitHub tells if the BaseURL is a GitHub release (flat asset names under
// the tag vVERSION).
func (s *Source) GitHub() bool {
	return strings.HasSuffix(strings.TrimSuffix(s.BaseURL, "/"), GitHubSuffix)
}

// URL returns the URL of a file of a release. Only the last part of p
// counts (flat names).
func (s *Source) URL(ver, p string) string {
	base := strings.TrimSuffix(s.BaseURL, "/")
	if s.GitHub() {
		return base + "/v" + ver + "/" + path.Base(p)
	}
	return base + "/" + ver + "/" + path.Base(p)
}

// client returns Client, or a client with no timeout. When the client has
// no CheckRedirect of its own, it gets CheckRedirect.
func (s *Source) client() *http.Client {
	c := &http.Client{}
	if s.Client != nil {
		cp := *s.Client
		c = &cp
	}
	if c.CheckRedirect == nil {
		c.CheckRedirect = CheckRedirect
	}
	return c
}

// CheckRedirect follows at most 5 redirects, only on the host of the
// first request and never from https to http (F-11 of
// the security review of 2026-11-27). One exception: GitHub
// sends a release asset download from github.com to a host under
// githubusercontent.com (for example release-assets.githubusercontent.com).
// The manifest pin and the SHA-256 check cover the bytes from that host.
func CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("release: more than 5 redirects")
	}
	first := via[0].URL
	if req.URL.Host != first.Host && !githubAssetRedirect(first.Host, req.URL) {
		return fmt.Errorf("release: a redirect to another host (%s)", req.URL.Host)
	}
	if first.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("release: a redirect from https to " + req.URL.Scheme)
	}
	return nil
}

// githubAssetRedirect tells if a redirect from the host first to u is the
// GitHub release asset redirect: from github.com, over https, to a host
// under githubusercontent.com.
func githubAssetRedirect(first string, u *url.URL) bool {
	return first == "github.com" && u.Scheme == "https" && u.Port() == "" &&
		strings.HasSuffix(u.Hostname(), ".githubusercontent.com")
}

func (s *Source) max() int64 {
	if s.MaxBytes > 0 {
		return s.MaxBytes
	}
	return DefaultMaxBytes
}

func validPre(pre string) bool {
	if pre == "" {
		return true
	}
	if strings.Contains(pre, "..") {
		return false
	}
	for i := range len(pre) {
		c := pre[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// checkVersion accepts only a release version: a "dev" folder has no
// public release.
func checkVersion(v string) error {
	sv, err := version.Parse(v)
	if err != nil || v != strings.TrimSpace(v) || strings.HasPrefix(v, "v") || strings.ContainsAny(v, "/+") || !validPre(sv.Pre) {
		return fmt.Errorf("release: %q is not a release version (MAJOR.MINOR.PATCH)", v)
	}
	return nil
}

func (s *Source) get(ctx context.Context, u string) ([]byte, error) {
	return s.getMax(ctx, u, s.max())
}

func (s *Source) getMax(ctx context.Context, u string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("%w: %s: HTTP 404", ErrNotInRelease, u)
	case resp.StatusCode/100 != 2:
		return nil, fmt.Errorf("release: %s: HTTP %d", u, resp.StatusCode)
	}
	readCap := limit
	if limit < math.MaxInt64 {
		readCap = limit + 1
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, readCap))
	if err != nil {
		return nil, fmt.Errorf("release: %s: %w", u, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("release: %s: more than %d bytes", u, limit)
	}
	return b, nil
}

const maxManifestBytes = 1 << 20

// Manifest returns the verified manifest of a release. It keeps the
// manifest of each version after the first download.
func (s *Source) Manifest(ctx context.Context, ver string) (Manifest, error) {
	if err := checkVersion(ver); err != nil {
		return nil, err
	}
	s.mu.Lock()
	m, ok := s.cache[ver]
	s.mu.Unlock()
	if ok {
		return maps.Clone(m), nil
	}
	if s.PinSHA256 == "" && !s.AllowUnpinned {
		return nil, ErrNoPin
	}
	b, err := s.getMax(ctx, s.URL(ver, ManifestName), min(s.max(), maxManifestBytes))
	if err != nil {
		return nil, err
	}
	if s.PinSHA256 != "" && !strings.EqualFold(hexSum(b), s.PinSHA256) {
		return nil, fmt.Errorf("%w: %s has SHA-256 %s, this controller expects %s", ErrChecksum, s.URL(ver, ManifestName), hexSum(b), s.PinSHA256)
	}
	if m, err = ParseManifest(b); err != nil {
		return nil, err
	}
	if err := flatNames(m); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.cache == nil {
		s.cache = map[string]Manifest{}
	}
	s.cache[ver] = m
	s.mu.Unlock()
	return maps.Clone(m), nil
}

// Fetch downloads one file of a release and checks it with the manifest.
func (s *Source) Fetch(ctx context.Context, ver, p string) ([]byte, error) {
	if err := checkVersion(ver); err != nil {
		return nil, err
	}
	if err := checkPath(p); err != nil {
		return nil, fmt.Errorf("release: %w", err)
	}
	m, err := s.Manifest(ctx, ver)
	if err != nil {
		return nil, err
	}
	want, ok := m.Lookup(p)
	if !ok {
		return nil, fmt.Errorf("%w: the manifest of %s has no %s", ErrNotInRelease, ver, p)
	}
	b, err := s.get(ctx, s.URL(ver, p))
	if err != nil {
		return nil, err
	}
	if got := hexSum(b); got != want {
		return nil, fmt.Errorf("%w: %s has SHA-256 %s, the manifest says %s", ErrChecksum, s.URL(ver, p), got, want)
	}
	return b, nil
}

// Head tells if the release folder of ver has the file p. It sends one
// HTTP HEAD with the Client of the Source and no credentials. It does not
// read the manifest and does not check the SHA-256. A nil error means an
// HTTP 2xx. HTTP 404 gives ErrNotInRelease.
func (s *Source) Head(ctx context.Context, ver, p string) error {
	if err := checkVersion(ver); err != nil {
		return err
	}
	if err := checkPath(p); err != nil {
		return fmt.Errorf("release: %w", err)
	}
	u := s.URL(ver, p)
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s: HTTP 404", ErrNotInRelease, u)
	case resp.StatusCode/100 != 2:
		return fmt.Errorf("release: %s: HTTP %d", u, resp.StatusCode)
	}
	return nil
}

// flatNames checks that each manifest path has a different last part:
// the release files have flat names.
func flatNames(m Manifest) error {
	seen := map[string]string{}
	for p := range m {
		b := path.Base(p)
		if o, dup := seen[b]; dup {
			return fmt.Errorf("release manifest: %s and %s have the same asset name %s", o, p, b)
		}
		seen[b] = p
	}
	return nil
}

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
