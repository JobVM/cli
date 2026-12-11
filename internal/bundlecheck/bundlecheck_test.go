// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package bundlecheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/release"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

var discard = slog.New(slog.DiscardHandler)

func TestParseMode(t *testing.T) {
	for in, want := range map[string]string{"": ModeAuto, "auto": ModeAuto, " Enforce ": ModeEnforce, "warn": ModeWarn, "off": ModeOff} {
		got, err := ParseMode(in)
		if err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseMode("strict"); err == nil {
		t.Error("ParseMode(strict): no error")
	}
}

func TestResolve(t *testing.T) {
	cases := []struct {
		mode    string
		canHash bool
		want    string
	}{
		{ModeAuto, true, ModeEnforce},
		{ModeAuto, false, ModeWarn},
		{ModeEnforce, false, ModeEnforce},
		{ModeWarn, true, ModeWarn},
		{ModeOff, true, ModeOff},
	}
	for _, c := range cases {
		if got := Resolve(c.mode, c.canHash); got != c.want {
			t.Errorf("Resolve(%s, %v) = %s; want %s", c.mode, c.canHash, got, c.want)
		}
	}
}

func manifest() release.Manifest {
	return release.Manifest{
		"jobvm-cache-x64.tar.gz":           sum("cache x64"),
		"jobvm-cache-arm64.tar.gz":         sum("cache arm64"),
		"jobvm-otelcol-x64.tar.gz":         sum("otel x64"),
		"jobvm-otelcol-arm64.tar.gz":       sum("otel arm64"),
		"jobvm-otelcol-datadog-x64.tar.gz": sum("dd x64"),
		"jobvm-linux-amd64.tar.gz":         sum("cli"),
	}
}

func TestArchHashes(t *testing.T) {
	m := manifest()
	v, why := ArchHashes(m, "0.3.0", "gs://b/jobvm-cache/0.3.0/jobvm-cache-{arch}.tar.gz")
	if want := "x64=" + sum("cache x64") + " arm64=" + sum("cache arm64"); v != want || why != "" {
		t.Fatalf("cache: %q %q", v, why)
	}
	// The optional Windows arch: in the value when the release has the file.
	mw := manifest()
	mw["jobvm-cache-windows-x64.tar.gz"] = sum("cache win")
	v, _ = ArchHashes(mw, "0.3.0", "gs://b/jobvm-cache/0.3.0/jobvm-cache-{arch}.tar.gz")
	if want := "x64=" + sum("cache x64") + " arm64=" + sum("cache arm64") + " windows-x64=" + sum("cache win"); v != want {
		t.Fatalf("cache with windows: %q", v)
	}
	// Only the cache folder has it, and a bad hash is left out.
	mw["jobvm-otelcol-windows-x64.tar.gz"] = sum("otel win")
	v, _ = ArchHashes(mw, "0.3.0", "gs://b/jobvm-otelcol/0.3.0/jobvm-otelcol-{arch}.tar.gz")
	if strings.Contains(v, "windows") {
		t.Fatalf("otelcol: %q has a windows hash", v)
	}
	mw["jobvm-cache-windows-x64.tar.gz"] = "nothex"
	v, _ = ArchHashes(mw, "0.3.0", "gs://b/jobvm-cache/0.3.0/jobvm-cache-{arch}.tar.gz")
	if strings.Contains(v, "windows") {
		t.Fatalf("bad windows hash: %q", v)
	}
	// A path with no {arch}: the same file for each arch.
	v, _ = ArchHashes(m, "0.3.0", "gs://b/jobvm-otelcol/0.3.0/jobvm-otelcol-x64.tar.gz")
	if want := "x64=" + sum("otel x64") + " arm64=" + sum("otel x64"); v != want {
		t.Fatalf("no arch: %q", v)
	}
	for path, wantWhy := range map[string]string{
		"https://x/jobvm-cache/0.3.0/jobvm-cache-{arch}.tar.gz":          "not a gs:// path",
		"gs://b/jobvm-cache-{arch}.tar.gz":                               "not a release path",
		"gs://b/other/0.3.0/jobvm-cache-{arch}.tar.gz":                   "not a release path",
		"gs://b/jobvm-cache/0.2.0/jobvm-cache-{arch}.tar.gz":             "version folder 0.2.0",
		"gs://b/jobvm-cache/dev/jobvm-cache-{arch}.tar.gz":               "version folder dev",
		"gs://b/jobvm-otelcol/0.3.0/jobvm-otelcol-datadog-{arch}.tar.gz": "no jobvm-otelcol-datadog-arm64.tar.gz",
	} {
		v, why := ArchHashes(m, "0.3.0", path)
		if v != "" || !strings.Contains(why, wantWhy) {
			t.Errorf("%s: %q %q; want why %q", path, v, why, wantWhy)
		}
	}
}

type fakeManifests struct {
	m     release.Manifest
	errs  []error
	calls atomic.Int64
	block chan struct{}
}

func (f *fakeManifests) Manifest(ctx context.Context, ver string) (release.Manifest, error) {
	n := f.calls.Add(1)
	if f.block != nil {
		<-f.block
	}
	if int(n) <= len(f.errs) {
		return nil, f.errs[n-1]
	}
	return f.m, nil
}

func bundles() map[string]string {
	return map[string]string{
		"jobvm-cache-bundle":   "gs://b/jobvm-cache/0.3.0/jobvm-cache-{arch}.tar.gz",
		"jobvm-otelcol-bundle": "gs://b/jobvm-otelcol/0.2.0/jobvm-otelcol-{arch}.tar.gz",
		"empty":                "",
	}
}

func TestHashesLoad(t *testing.T) {
	h := &Hashes{Mode: ModeEnforce, Source: &fakeManifests{m: manifest()}, Version: "0.3.0", Bundles: bundles(), Log: discard}
	if s := h.Status(); s.State != StatePending {
		t.Fatalf("state before the load: %+v", s)
	}
	if err := h.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	md := h.Metadata()
	if want := "x64=" + sum("cache x64") + " arm64=" + sum("cache arm64"); md["jobvm-cache-bundle-sha256"] != want {
		t.Errorf("cache hashes %q", md["jobvm-cache-bundle-sha256"])
	}
	if _, ok := md["jobvm-otelcol-bundle-sha256"]; ok || len(md) != 1 {
		t.Errorf("metadata %v: the otelcol path of another version must have no hash", md)
	}
	s := h.Status()
	if s.State != StateLoaded || s.Mode != ModeEnforce || !s.Hashed["jobvm-cache-bundle"] || s.Hashed["jobvm-otelcol-bundle"] ||
		!strings.Contains(s.Why["jobvm-otelcol-bundle"], "version folder 0.2.0") {
		t.Errorf("status %+v", s)
	}
	if _, ok := s.Hashed["empty"]; ok {
		t.Error("an empty path is in the status")
	}
	// A change of the returned map does not change the next VM.
	md["jobvm-cache-bundle-sha256"] = "x"
	if h.Metadata()["jobvm-cache-bundle-sha256"] == "x" {
		t.Error("Metadata returns the inner map")
	}
}

func TestHashesNoSource(t *testing.T) {
	h := &Hashes{Mode: ModeWarn, NoSource: "no manifest pin", Version: "dev", Bundles: bundles(), Log: discard}
	h.Run(context.Background()) // returns at once
	if md := h.Metadata(); len(md) != 0 {
		t.Errorf("metadata %v", md)
	}
	s := h.Status()
	if s.State != StateNone || s.Why[""] != "no manifest pin" || s.Hashed["jobvm-cache-bundle"] {
		t.Errorf("status %+v", s)
	}
	off := &Hashes{Mode: ModeOff, Source: &fakeManifests{m: manifest()}, Version: "0.3.0", Bundles: bundles(), Log: discard}
	off.Run(context.Background())
	if md := off.Metadata(); len(md) != 0 || off.Status().State != StateOff {
		t.Errorf("off: %v %+v", md, off.Status())
	}
	if f := off.Source.(*fakeManifests); f.calls.Load() != 0 {
		t.Error("off reads the manifest")
	}
	var nilH *Hashes
	if nilH.Metadata() != nil || nilH.Status().Mode != "" {
		t.Error("nil Hashes")
	}
}

func TestHashesRunRetries(t *testing.T) {
	f := &fakeManifests{m: manifest(), errs: []error{errors.New("connection reset"), errors.New("timeout")}}
	h := &Hashes{Mode: ModeEnforce, Source: f, Version: "0.3.0", Bundles: bundles(), Log: discard, Waits: []time.Duration{time.Millisecond, time.Millisecond}}
	h.Run(context.Background())
	if f.calls.Load() != 3 || h.Status().State != StateLoaded || h.Metadata()["jobvm-cache-bundle-sha256"] == "" {
		t.Errorf("calls %d, status %+v", f.calls.Load(), h.Status())
	}
	// A pin mismatch: no retry.
	f = &fakeManifests{errs: []error{fmt.Errorf("%w: x", release.ErrChecksum)}}
	h = &Hashes{Mode: ModeEnforce, Source: f, Version: "0.3.0", Bundles: bundles(), Log: discard, Waits: []time.Duration{time.Millisecond}}
	h.Run(context.Background())
	if s := h.Status(); f.calls.Load() != 1 || s.State != StateError || !strings.Contains(s.Error, "mismatch") {
		t.Errorf("calls %d, status %+v", f.calls.Load(), s)
	}
}

func TestMetadataWaitsForTheFirstLoad(t *testing.T) {
	f := &fakeManifests{m: manifest(), block: make(chan struct{})}
	// FirstWait is long, so a slow host cannot end the wait before the
	// load.
	h := &Hashes{Mode: ModeEnforce, Source: f, Version: "0.3.0", Bundles: bundles(), Log: discard, FirstWait: time.Hour}
	go h.Run(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); close(f.block) }()
	if h.Metadata()["jobvm-cache-bundle-sha256"] == "" {
		t.Error("Metadata did not wait for the first load")
	}
	// After FirstWait, Metadata does not wait.
	f2 := &fakeManifests{m: manifest(), block: make(chan struct{})}
	defer close(f2.block)
	h2 := &Hashes{Mode: ModeEnforce, Source: f2, Version: "0.3.0", Bundles: bundles(), Log: discard, FirstWait: 30 * time.Millisecond}
	go h2.Run(context.Background())
	// The load waits until the test ends. A Metadata that waits for the
	// load does not return in 30 s, and the test fails. The test does not
	// measure a duration, so a slow host does not make it fail.
	done := make(chan map[string]string, 1)
	go func() { done <- h2.Metadata() }()
	select {
	case md := <-done:
		if len(md) != 0 {
			t.Errorf("metadata %v", md)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Metadata did not return in 30 s after FirstWait; want no wait for the load")
	}
}

// TestWithReleaseSource uses the real release.Source with a pin.
func TestWithReleaseSource(t *testing.T) {
	cache := "cache bundle bytes"
	man := fmt.Sprintf("%s  jobvm-cache-x64.tar.gz\n%s  jobvm-cache-arm64.tar.gz\n", sum(cache), sum(cache+"a"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rel/0.3.0/SHA256SUMS" {
			fmt.Fprint(w, man)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	src := &release.Source{BaseURL: srv.URL + "/rel", Client: srv.Client(), PinSHA256: sum(man)}
	h := &Hashes{Mode: ModeEnforce, Source: src, Version: "0.3.0",
		Bundles: map[string]string{"jobvm-cache-bundle": "gs://b/jobvm-cache/0.3.0/jobvm-cache-{arch}.tar.gz"}, Log: discard}
	if err := h.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := h.Metadata()["jobvm-cache-bundle-sha256"]; got != "x64="+sum(cache)+" arm64="+sum(cache+"a") {
		t.Errorf("hashes %q", got)
	}
	// A changed manifest (not the pin): no hashes.
	src2 := &release.Source{BaseURL: srv.URL + "/rel", Client: srv.Client(), PinSHA256: sum("other")}
	h2 := &Hashes{Mode: ModeEnforce, Source: src2, Version: "0.3.0", Bundles: h.Bundles, Log: discard}
	if err := h2.Load(context.Background()); !errors.Is(err, release.ErrChecksum) || len(h2.Metadata()) != 0 {
		t.Errorf("err %v, metadata %v", err, h2.Metadata())
	}
}
