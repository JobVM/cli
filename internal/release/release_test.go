// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync/atomic"
	"testing"
)

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// fakeRelease serves BASE/VERSION/PATH from files, like the public bucket.
type fakeRelease struct {
	files map[string][]byte // "0.1.0/jobvm-cache/jobvm-cache-x64.tar.gz"
	hits  atomic.Int64
}

func (f *fakeRelease) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.hits.Add(1)
	b, ok := f.files[strings.TrimPrefix(r.URL.Path, "/rel/")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Write(b)
}

func newRelease(t *testing.T, version string, files map[string][]byte) (*fakeRelease, *Source, []byte) {
	t.Helper()
	f := &fakeRelease{files: map[string][]byte{}}
	var m strings.Builder
	for p, b := range files {
		f.files[version+"/"+path.Base(p)] = b
		fmt.Fprintf(&m, "%s  %s\n", sum(b), p)
	}
	f.files[version+"/"+ManifestName] = []byte(m.String())
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, &Source{BaseURL: srv.URL + "/rel/", Client: srv.Client(), AllowUnpinned: true}, []byte(m.String())
}

func TestParseManifest(t *testing.T) {
	good := sum([]byte("a"))
	m, err := ParseManifest([]byte(good + "  jobvm-cache/jobvm-cache-x64.tar.gz\n" + good + " *cli/jobvm-linux-amd64.tar.gz\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m["jobvm-cache/jobvm-cache-x64.tar.gz"] != good || m["cli/jobvm-linux-amd64.tar.gz"] != good {
		t.Fatalf("manifest %v", m)
	}
	for _, bad := range []string{
		"",                              // empty
		"xyz  a.tar.gz\n",               // not hex
		good + "\n",                     // no path
		good + "  ../a.tar.gz\n",        // path out of the folder
		good + "  /abs.tar.gz\n",        // absolute path
		good + "  a\n" + good + "  a\n", // duplicate
	} {
		if _, err := ParseManifest([]byte(bad)); err == nil {
			t.Errorf("ParseManifest(%q): no error", bad)
		}
	}
}

func TestFetchVerifies(t *testing.T) {
	bundle := []byte("bundle bytes")
	_, src, _ := newRelease(t, "0.1.0", map[string][]byte{"jobvm-cache/jobvm-cache-x64.tar.gz": bundle})
	got, err := src.Fetch(context.Background(), "0.1.0", "jobvm-cache/jobvm-cache-x64.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(bundle) {
		t.Fatalf("got %q", got)
	}
}

func TestFetchRejectsBadChecksum(t *testing.T) {
	f, src, _ := newRelease(t, "0.1.0", map[string][]byte{"jobvm-cache/jobvm-cache-x64.tar.gz": []byte("good")})
	f.files["0.1.0/jobvm-cache-x64.tar.gz"] = []byte("evil") // the release has other bytes
	_, err := src.Fetch(context.Background(), "0.1.0", "jobvm-cache/jobvm-cache-x64.tar.gz")
	if !errors.Is(err, ErrChecksum) {
		t.Fatalf("err %v, want ErrChecksum", err)
	}
}

func TestFetchNotInManifest(t *testing.T) {
	_, src, _ := newRelease(t, "0.1.0", map[string][]byte{"a.tar.gz": []byte("a")})
	_, err := src.Fetch(context.Background(), "0.1.0", "jobvm-cache/jobvm-cache-x64.tar.gz")
	if !errors.Is(err, ErrNotInRelease) {
		t.Fatalf("err %v, want ErrNotInRelease", err)
	}
}

func TestFetchNoRelease(t *testing.T) {
	_, src, _ := newRelease(t, "0.1.0", map[string][]byte{"a.tar.gz": []byte("a")})
	_, err := src.Fetch(context.Background(), "0.2.0", "a.tar.gz")
	if !errors.Is(err, ErrNotInRelease) {
		t.Fatalf("err %v, want ErrNotInRelease", err)
	}
}

func TestPinnedManifest(t *testing.T) {
	_, src, m := newRelease(t, "0.1.0", map[string][]byte{"a.tar.gz": []byte("a")})
	src.PinSHA256 = sum(m)
	if _, err := src.Fetch(context.Background(), "0.1.0", "a.tar.gz"); err != nil {
		t.Fatalf("pinned to the right manifest: %v", err)
	}
	other := &Source{BaseURL: src.BaseURL, Client: src.Client, PinSHA256: sum([]byte("other manifest"))}
	if _, err := other.Fetch(context.Background(), "0.1.0", "a.tar.gz"); !errors.Is(err, ErrChecksum) {
		t.Fatalf("pinned to another manifest: err %v, want ErrChecksum", err)
	}
}

// F-03 (docs/research/security-review-2026-11-27.md): a Source with no
// pin refuses each manifest, unless AllowUnpinned is set.
func TestUnpinnedManifestRefused(t *testing.T) {
	f, src, _ := newRelease(t, "0.1.0", map[string][]byte{"a.tar.gz": []byte("a")})
	src.AllowUnpinned = false
	_, err := src.Fetch(context.Background(), "0.1.0", "a.tar.gz")
	if !errors.Is(err, ErrNoPin) {
		t.Fatalf("err %v, want ErrNoPin", err)
	}
	if n := f.hits.Load(); n != 0 {
		t.Fatalf("%d requests without a pin, want 0", n)
	}
}

func TestManifestCached(t *testing.T) {
	f, src, _ := newRelease(t, "0.1.0", map[string][]byte{"a": []byte("a"), "b": []byte("b")})
	for _, p := range []string{"a", "b"} {
		if _, err := src.Fetch(context.Background(), "0.1.0", p); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.hits.Load(); n != 3 {
		t.Fatalf("%d requests, want 3 (one manifest, two files)", n)
	}
}

func TestFetchSizeLimit(t *testing.T) {
	_, src, _ := newRelease(t, "0.1.0", map[string][]byte{"big": []byte(strings.Repeat("x", 100))})
	src.MaxBytes = 10
	if _, err := src.Fetch(context.Background(), "0.1.0", "big"); err == nil {
		t.Fatal("no error for a file over MaxBytes")
	}
}

func TestFetchServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	src := &Source{BaseURL: srv.URL, Client: srv.Client()}
	_, err := src.Fetch(context.Background(), "0.1.0", "a")
	if err == nil || errors.Is(err, ErrNotInRelease) {
		t.Fatalf("err %v, want a transient error", err)
	}
}

func TestFetchRefusesDevAndBadPaths(t *testing.T) {
	_, src, _ := newRelease(t, "0.1.0", map[string][]byte{"a": []byte("a")})
	for _, c := range []struct{ version, path string }{
		{"dev", "a"}, {"", "a"}, {"0.1", "a"}, {"0.1.0/../x", "a"},
		{"0.1.0", "../a"}, {"0.1.0", "/a"}, {"0.1.0", ""},
	} {
		if _, err := src.Fetch(context.Background(), c.version, c.path); err == nil {
			t.Errorf("Fetch(%q, %q): no error", c.version, c.path)
		}
	}
}

func TestURL(t *testing.T) {
	s := &Source{BaseURL: "https://mirror.example.com/jobvm/"}
	if got := s.URL("0.1.0", "jobvm-cache/jobvm-cache-x64.tar.gz"); got != "https://mirror.example.com/jobvm/0.1.0/jobvm-cache-x64.tar.gz" {
		t.Fatal(got)
	}
	if s.GitHub() {
		t.Error("a folder is not a GitHub release")
	}
	g := &Source{BaseURL: "https://github.com/jobvm/terraform-google-jobvm/releases/download/"}
	if !g.GitHub() {
		t.Fatal("GitHub() false for a GitHub release")
	}
	if got := g.URL("0.1.0", "jobvm-cache/jobvm-cache-x64.tar.gz"); got != "https://github.com/jobvm/terraform-google-jobvm/releases/download/v0.1.0/jobvm-cache-x64.tar.gz" {
		t.Fatal(got)
	}
	if got := g.URL("0.1.0", ManifestName); got != "https://github.com/jobvm/terraform-google-jobvm/releases/download/v0.1.0/SHA256SUMS" {
		t.Fatal(got)
	}
}

// githubRelease serves a GitHub-like release: BASE/vVERSION/NAME answers
// with a redirect to the asset host, like github.com does.
func githubRelease(t *testing.T, version string, files map[string][]byte) (*httptest.Server, string) {
	t.Helper()
	var m strings.Builder
	assets := map[string][]byte{}
	for p, b := range files {
		fmt.Fprintf(&m, "%s  %s\n", sum(b), p)
		assets[p[strings.LastIndex(p, "/")+1:]] = b
	}
	assets[ManifestName] = []byte(m.String())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name, ok := strings.CutPrefix(r.URL.Path, "/asset/"); ok {
			if b, ok := assets[name]; ok {
				w.Write(b)
				return
			}
		}
		if name, ok := strings.CutPrefix(r.URL.Path, "/o/r/releases/download/v"+version+"/"); ok {
			http.Redirect(w, r, "/asset/"+name, http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, sum([]byte(m.String()))
}

func TestGitHubRelease(t *testing.T) {
	files := map[string][]byte{
		"jobvm-cache/jobvm-cache-x64.tar.gz":     []byte("cache"),
		"jobvm-otelcol/jobvm-otelcol-x64.tar.gz": []byte("otel"),
	}
	srv, pin := githubRelease(t, "0.3.0", files)
	src := &Source{BaseURL: srv.URL + "/o/r/releases/download", Client: srv.Client(), PinSHA256: pin}
	for p, want := range files {
		b, err := src.Fetch(context.Background(), "0.3.0", p)
		if err != nil || string(b) != string(want) {
			t.Errorf("Fetch %s: %q %v", p, b, err)
		}
	}
	if _, err := src.Fetch(context.Background(), "0.3.0", "jobvm-cache/jobvm-cache-arm64.tar.gz"); !errors.Is(err, ErrNotInRelease) {
		t.Errorf("a file that the manifest does not name: %v", err)
	}
}

// A GitHub release has flat names: two manifest paths with the same last
// part cannot both be assets.
func TestGitHubReleaseFlatNames(t *testing.T) {
	files := map[string][]byte{"a/x.tar.gz": []byte("1"), "b/x.tar.gz": []byte("2")}
	srv, pin := githubRelease(t, "0.3.0", files)
	src := &Source{BaseURL: srv.URL + "/o/r/releases/download", Client: srv.Client(), PinSHA256: pin}
	if _, err := src.Manifest(context.Background(), "0.3.0"); err == nil || !strings.Contains(err.Error(), "same asset name") {
		t.Errorf("err %v, want the same asset name", err)
	}
}

// The GitHub asset redirect: from github.com to a githubusercontent.com
// host over https only.
func TestGitHubAssetRedirect(t *testing.T) {
	via := func(u string) []*http.Request {
		r, _ := http.NewRequest(http.MethodGet, u, nil)
		return []*http.Request{r}
	}
	req := func(u string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, u, nil)
		return r
	}
	gh := via("https://github.com/jobvm/terraform-google-jobvm/releases/download/v0.1.0/SHA256SUMS")
	for _, c := range []struct {
		to string
		ok bool
	}{
		{"https://release-assets.githubusercontent.com/github-production-release-asset/1/2?sig=x", true},
		{"https://objects.githubusercontent.com/x", true},
		{"http://objects.githubusercontent.com/x", false},
		{"https://objects.githubusercontent.com:8443/x", false},
		{"https://githubusercontent.com.example.com/x", false},
		{"https://example.com/x", false},
	} {
		err := CheckRedirect(req(c.to), gh)
		if (err == nil) != c.ok {
			t.Errorf("redirect to %s: err %v, want ok %v", c.to, err, c.ok)
		}
	}
	if err := CheckRedirect(req("https://objects.githubusercontent.com/x"), via("https://example.com/rel/0.1.0/a")); err == nil {
		t.Error("a redirect to githubusercontent.com from a host that is not github.com")
	}
}

// Head sends one HEAD without credentials and reads no manifest.
func TestHead(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "" {
			t.Errorf("the HEAD has credentials")
		}
		switch r.URL.Path {
		case "/rel/0.2.0/jobvm-cache-x64.tar.gz":
			w.WriteHeader(http.StatusOK)
		case "/rel/0.2.0/jobvm-cache-arm64.tar.gz":
			w.WriteHeader(http.StatusForbidden) // a private bucket
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	src := &Source{BaseURL: srv.URL + "/rel", Client: srv.Client()}
	ctx := context.Background()
	if err := src.Head(ctx, "0.2.0", "jobvm-cache/jobvm-cache-x64.tar.gz"); err != nil {
		t.Errorf("x64: %v", err)
	}
	if err := src.Head(ctx, "0.2.0", "jobvm-otelcol/jobvm-otelcol-x64.tar.gz"); !errors.Is(err, ErrNotInRelease) {
		t.Errorf("404: %v, want ErrNotInRelease", err)
	}
	err := src.Head(ctx, "0.2.0", "jobvm-cache/jobvm-cache-arm64.tar.gz")
	if err == nil || errors.Is(err, ErrNotInRelease) || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("403: %v", err)
	}
	if len(methods) != 3 {
		t.Fatalf("requests %v, want 3", methods)
	}
	for _, m := range methods {
		if !strings.HasPrefix(m, "HEAD ") || strings.Contains(m, ManifestName) {
			t.Errorf("request %q: want a HEAD of the file only", m)
		}
	}
	for _, bad := range [][2]string{{"dev", "jobvm-cache/a"}, {"0.2.0", "../a"}} {
		if err := src.Head(ctx, bad[0], bad[1]); err == nil {
			t.Errorf("Head(%q, %q): no error", bad[0], bad[1])
		}
	}
	if len(methods) != 3 {
		t.Errorf("a refused Head sent a request: %v", methods)
	}
}

// F-11 (docs/research/security-review-2026-11-27.md): the release client
// follows a redirect only on the same host, and the size limit is
// 128 MiB.
func TestRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("other")) }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rel/0.1.0/far":
			http.Redirect(w, r, other.URL+"/x", http.StatusFound)
		case "/rel/0.1.0/near":
			http.Redirect(w, r, "/rel/0.1.0/a.tar.gz", http.StatusFound)
		case "/rel/0.1.0/a.tar.gz":
			w.Write([]byte("a"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	src := &Source{BaseURL: srv.URL + "/rel", Client: srv.Client(), AllowUnpinned: true}
	if _, err := src.get(context.Background(), src.URL("0.1.0", "far")); err == nil || !strings.Contains(err.Error(), "another host") {
		t.Errorf("a redirect to another host: err %v", err)
	}
	if err := src.Head(context.Background(), "0.1.0", "far"); err == nil {
		t.Error("Head followed a redirect to another host")
	}
	if b, err := src.get(context.Background(), src.URL("0.1.0", "near")); err != nil || string(b) != "a" {
		t.Errorf("a redirect on the same host: %q %v", b, err)
	}
	if DefaultMaxBytes != 128<<20 {
		t.Errorf("DefaultMaxBytes %d", DefaultMaxBytes)
	}
}
