// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package bundlecheck gives the runner VMs the expected SHA-256 of each
// bundle that they download (R-SR-2; docs/security.md, "Bundle hash
// check").
//
// A runner VM downloads the jobvm-cache and jobvm-otelcol bundles from the
// artifacts bucket. A person with write access to the bucket can change a
// bundle there. The VM must then not run it. The controller is the trust
// anchor: its release build has the SHA-256 of the release manifest
// SHA256SUMS (release.ManifestSHA256), and the controller image is signed.
//
// At start, the controller reads the manifest of its own version from the
// release location (release.Source checks the pin). For each bundle path
// of the VM metadata (gs://BUCKET/KIND/VERSION/FILE with {arch}), it finds
// the SHA-256 of the file for each arch. It writes them into the metadata
// of each VM that it creates: KEY-sha256 = "x64=HEX arm64=HEX", where KEY
// is the metadata key of the bundle path. The runner service account
// cannot change the metadata of a VM. The agent (startup.sh, bundle_get)
// downloads the bundle to a file, compares the SHA-256, and unpacks it
// only on a match.
//
// The mode (metadata MetaMode, Terraform bundle_hash_check) tells what
// the agent does with a bundle that has no release hash:
//
//   - enforce: it refuses the bundle.
//   - warn: it logs a warning and uses the bundle.
//   - off: the agent does no check, and the controller writes no hashes.
//
// A mismatch is always a refusal, except with off. "auto" (the default)
// is enforce when the controller can read release hashes (a manifest pin
// and a release location), else warn.
package bundlecheck

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/release"
)

// The modes of the check.
const (
	ModeAuto    = "auto"
	ModeEnforce = "enforce"
	ModeWarn    = "warn"
	ModeOff     = "off"
)

// MetaMode is the metadata key of the mode on each runner VM. Its value
// is enforce, warn or off (never auto).
const MetaMode = "jobvm-bundle-check"

// HashSuffix ends the metadata key of the hashes of a bundle: the key of
// gs://.../jobvm-cache-{arch}.tar.gz in jobvm-cache-bundle has its hashes
// in jobvm-cache-bundle-sha256.
const HashSuffix = "-sha256"

// Arches are the values of {arch} in a bundle path (startup.sh).
var Arches = []string{"x64", "arm64"}

// OptionalArches are more values of {arch} for a bundle folder. A release
// that has the file adds its hash; an older release without the file
// gives no error. windows-x64 is the Windows cache bundle
// (startup-windows.ps1, docs/windows.md).
var OptionalArches = map[string][]string{"jobvm-cache": {"windows-x64"}}

// Kinds are the bundle folders that a release has.
var Kinds = []string{"jobvm-cache", "jobvm-otelcol"}

// HashKey returns the metadata key of the hashes of the bundle key.
func HashKey(bundleKey string) string { return bundleKey + HashSuffix }

// ParseMode reads the setting (JOBVM_BUNDLE_HASH_CHECK). Empty is auto.
func ParseMode(v string) (string, error) {
	switch m := strings.ToLower(strings.TrimSpace(v)); m {
	case "":
		return ModeAuto, nil
	case ModeAuto, ModeEnforce, ModeWarn, ModeOff:
		return m, nil
	}
	return "", fmt.Errorf("bundle hash check %q: want auto, enforce, warn or off", v)
}

// Resolve returns the mode for the VMs. auto is enforce when the
// controller can read release hashes (canHash: a manifest pin and a
// release location), else warn.
func Resolve(mode string, canHash bool) string {
	if mode != ModeAuto {
		return mode
	}
	if canHash {
		return ModeEnforce
	}
	return ModeWarn
}

var hexRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ArchHashes returns the metadata value of one bundle path:
// "x64=HEX arm64=HEX", plus "windows-x64=HEX" for the cache bundle of a
// release that has it (OptionalArches). path is gs://BUCKET/KIND/VERSION/FILE; FILE can
// have {arch}. ver is the version of the manifest. reason tells why there
// is no value.
func ArchHashes(m release.Manifest, ver, path string) (value, reason string) {
	rest, ok := strings.CutPrefix(path, "gs://")
	if !ok {
		return "", "not a gs:// path"
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || !slices.Contains(Kinds, parts[1]) {
		return "", "not a release path (gs://BUCKET/KIND/VERSION/FILE)"
	}
	if parts[2] != ver {
		return "", fmt.Sprintf("version folder %s, the controller release is %s", parts[2], ver)
	}
	var out []string
	for _, a := range Arches {
		file := strings.ReplaceAll(parts[3], "{arch}", a)
		h, ok := m.Lookup(parts[1] + "/" + file)
		if !ok {
			return "", fmt.Sprintf("the release manifest has no %s", file)
		}
		if !hexRE.MatchString(h) {
			return "", fmt.Sprintf("bad SHA-256 for %s", file)
		}
		out = append(out, a+"="+h)
	}
	if strings.Contains(parts[3], "{arch}") {
		for _, a := range OptionalArches[parts[1]] {
			file := strings.ReplaceAll(parts[3], "{arch}", a)
			if h, ok := m.Lookup(parts[1] + "/" + file); ok && hexRE.MatchString(h) {
				out = append(out, a+"="+h)
			}
		}
	}
	return strings.Join(out, " "), ""
}

// Manifests reads the verified manifest of a release (release.Source).
type Manifests interface {
	Manifest(ctx context.Context, ver string) (release.Manifest, error)
}

// DefaultWaits are the waits of Hashes.Run between tries.
var DefaultWaits = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

// DefaultFirstWait is how long Metadata waits for the first manifest read
// after the start. A cold start of the controller often launches a VM at
// once; the VM must get the hashes.
const DefaultFirstWait = 15 * time.Second

// State is the state of the hashes.
const (
	StateOff     = "off"     // mode off: no hashes
	StateNone    = "none"    // the controller cannot read release hashes
	StatePending = "pending" // the first read is not done
	StateLoaded  = "loaded"  // the manifest was read
	StateError   = "error"   // the last read failed
)

// Status is what GET /version reports (bundle_hash_check), for jobvm
// doctor (gcp.bundle-hash).
type Status struct {
	// Mode is the mode of the VMs: enforce, warn or off.
	Mode string `json:"mode"`
	// State is one of the State* values.
	State string `json:"state"`
	// Hashed maps the metadata key of each bundle path to true when the
	// VMs get its release hash.
	Hashed map[string]bool `json:"hashed,omitempty"`
	// Why tells why a bundle has no hash, by metadata key, or why the
	// controller has no hashes ("" key).
	Why map[string]string `json:"why,omitempty"`
	// Error is the last read error.
	Error string `json:"error,omitempty"`
}

// Hashes holds the release hashes of the bundles for the VM metadata.
type Hashes struct {
	// Mode is the resolved mode (enforce, warn or off).
	Mode string
	// Source reads the manifest. Nil: no release hashes (no pin or no
	// release location); NoSource tells why.
	Source   Manifests
	NoSource string
	// Version is the release version of the controller.
	Version string
	// Bundles maps the metadata key of a bundle path to the path. An empty
	// path is ignored.
	Bundles map[string]string
	Log     *slog.Logger
	// Waits are the waits of Run between tries. Nil: DefaultWaits.
	Waits []time.Duration
	// FirstWait: see DefaultFirstWait. Zero: DefaultFirstWait.
	FirstWait time.Duration

	once  sync.Once
	ready chan struct{}
	start time.Time

	mu     sync.Mutex
	md     map[string]string
	status Status
	done   bool
}

func (h *Hashes) init() {
	h.once.Do(func() {
		h.ready = make(chan struct{})
		h.start = time.Now()
		h.status = Status{Mode: h.Mode, State: StatePending}
		b := map[string]string{}
		for k, v := range h.Bundles {
			if v != "" {
				b[k] = v
			}
		}
		h.Bundles = b
		switch {
		case h.Mode == ModeOff:
			h.status.State = StateOff
			h.finish()
		case len(h.Bundles) == 0:
			h.status.State = StateNone
			h.status.Why = map[string]string{"": "the VMs download no bundle"}
			h.finish()
		case h.Source == nil:
			h.status.State = StateNone
			h.status.Why = map[string]string{"": h.NoSource}
			h.status.Hashed = map[string]bool{}
			for k := range h.Bundles {
				h.status.Hashed[k] = false
			}
			h.finish()
		}
	})
}

// finish marks the first try as done. Call it with mu held, or in init.
func (h *Hashes) finish() {
	if !h.done {
		h.done = true
		close(h.ready)
	}
}

// Load reads the manifest one time and sets the hashes. A bundle that
// the manifest does not cover gets no hash, and is no error.
func (h *Hashes) Load(ctx context.Context) error {
	h.init()
	h.mu.Lock()
	skip := h.done && (h.status.State != StateError && h.status.State != StatePending)
	h.mu.Unlock()
	if skip {
		return nil
	}
	m, err := h.Source.Manifest(ctx, h.Version)
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.finish()
	if err != nil {
		h.status.State, h.status.Error = StateError, err.Error()
		return err
	}
	md := map[string]string{}
	st := Status{Mode: h.Mode, State: StateLoaded, Hashed: map[string]bool{}, Why: map[string]string{}}
	for _, k := range slices.Sorted(maps.Keys(h.Bundles)) {
		v, why := ArchHashes(m, h.Version, h.Bundles[k])
		st.Hashed[k] = v != ""
		if v == "" {
			st.Why[k] = why
			h.log().Warn(docsurl.Links("bundle check: no release hash for a bundle; the VMs apply bundle_hash_check="+h.Mode+" to it (docs/security.md, Bundle hash check)"),
				"key", k, "bundle", h.Bundles[k], "why", why)
			continue
		}
		md[HashKey(k)] = v
	}
	if len(st.Why) == 0 {
		st.Why = nil
	}
	h.md, h.status = md, st
	h.log().Info("bundle check: release hashes ready", "mode", h.Mode, "version", h.Version, "bundles", len(md))
	return nil
}

// Run calls Load until it works, with the waits between tries. It returns
// at once when there is nothing to read.
func (h *Hashes) Run(ctx context.Context) {
	h.init()
	h.mu.Lock()
	nothing := h.done && h.status.State != StatePending && h.status.State != StateError
	h.mu.Unlock()
	if nothing {
		return
	}
	waits := h.Waits
	if waits == nil {
		waits = DefaultWaits
	}
	for try := 0; ; try++ {
		err := h.Load(ctx)
		if err == nil {
			return
		}
		mode := h.Mode
		if errors.Is(err, release.ErrNotInRelease) || errors.Is(err, release.ErrChecksum) || errors.Is(err, release.ErrNoPin) || try >= len(waits) {
			h.log().Error("bundle check: cannot read the release manifest; the VMs get no bundle hash (bundle_hash_check="+mode+": enforce refuses the bundles, warn uses them)",
				"err", err, "version", h.Version)
			return
		}
		h.log().Warn("bundle check: cannot read the release manifest; try again", "err", err, "wait", waits[try])
		t := time.NewTimer(waits[try])
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (h *Hashes) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

// Metadata returns the hash keys for a new VM. Before the first read is
// done, it waits for it, but not longer than FirstWait after the start.
func (h *Hashes) Metadata() map[string]string {
	if h == nil {
		return nil
	}
	h.init()
	fw := h.FirstWait
	if fw == 0 {
		fw = DefaultFirstWait
	}
	if left := fw - time.Since(h.start); left > 0 {
		t := time.NewTimer(left)
		select {
		case <-h.ready:
		case <-t.C:
		}
		t.Stop()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.md)
}

// Status returns the state for GET /version.
func (h *Hashes) Status() Status {
	if h == nil {
		return Status{}
	}
	h.init()
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.status
	s.Hashed, s.Why = maps.Clone(s.Hashed), maps.Clone(s.Why)
	return s
}
