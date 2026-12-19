// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The keyless cache ports (docs/security.md, "Keyless cache"). The
// controller uses them to authorize each cache operation of a runner VM.
// The runner VM then holds no credential for the cache bucket.

import (
	"context"
	"errors"
	"time"
)

// Errors of a CacheBucket. The core checks them with errors.Is.
var (
	// ErrCacheNotFound tells that the object does not exist.
	ErrCacheNotFound = errors.New("cache: object not found")
	// ErrCacheExists tells that the destination object exists already
	// (a compose with the "must not exist" precondition).
	ErrCacheExists = errors.New("cache: object exists")
)

// CacheObject is the metadata of one cache object.
type CacheObject struct {
	Name string
	Size int64
	// Updated is the time of the write of the data (GCS timeCreated). A
	// metadata patch (CacheToucher) does not change it.
	Updated    time.Time
	Generation int64
	// CustomTime is the last access time (GCS customTime). Zero: not set.
	CustomTime time.Time
}

// CacheToucher is a CacheBucket that can record the last access time of
// an object without a new write of the data (GCS customTime, for the
// lifecycle rule daysSinceCustomTime; docs/cache.md, "Expiry by last
// access").
type CacheToucher interface {
	// Touch sets the access time of one object to t. A missing object
	// gives ErrCacheNotFound.
	Touch(ctx context.Context, name string, t time.Time) error
}

// CacheCustomTimeHeader is the request header of a signed PUT that sets
// the access time of the new object (XML API).
const CacheCustomTimeHeader = "x-goog-custom-time"

// CacheBucket is the cache bucket as the controller sees it. The
// controller has bucket access; the runner VM has none.
type CacheBucket interface {
	// Stat returns the metadata of one object, or ErrCacheNotFound.
	Stat(ctx context.Context, name string) (CacheObject, error)
	// List returns all objects whose names start with prefix.
	List(ctx context.Context, prefix string) ([]CacheObject, error)
	// Compose joins srcs into dst, in order. At most 32 sources. When
	// ifAbsent is true and dst exists, it returns ErrCacheExists.
	Compose(ctx context.Context, dst string, srcs []string, ifAbsent bool) (CacheObject, error)
	// Delete removes one object. A missing object is not an error.
	Delete(ctx context.Context, name string) error
	// SignURL returns a URL that allows one method (GET or PUT) on one
	// object until ttl ends. The caller must send the given headers with
	// the request; they are part of the signature.
	SignURL(ctx context.Context, method, name string, headers map[string]string, ttl time.Duration) (string, error)
}

// VMIdentity is the verified identity of a runner VM.
type VMIdentity struct {
	// Name and Zone identify the machine. ID is the provider's unique
	// ID of the machine (it changes when a machine with the same name is
	// made again).
	Name, Zone, ID string
	// Project is the cloud project or account of the machine.
	Project string
	// Account is the service account (or other principal) of the machine.
	Account string
}

// VMAuth verifies an identity token of a runner VM. The token comes from
// the VM (on GCE: the metadata server, audience = the controller URL).
type VMAuth func(ctx context.Context, token string) (VMIdentity, error)

// MachineIdentity checks the identity tokens of the machines for the
// controller URL. The one-time fetch of the GitLab runner token uses it
// (server/gitlab_fetch.go).
type MachineIdentity struct {
	// Audience is the controller URL: the audience of the identity token.
	Audience string
	VMAuth   VMAuth
	// WarmVMAuth, when it is not nil, loads what VMAuth needs before the
	// first request (internal/warmup).
	WarmVMAuth func(ctx context.Context) error
	// Project is the cloud project of the machines of the install.
	Project string
}

// JITPull is the optional pull of the JIT config by a VM that has no
// private metadata channel (the preview AWS provider). The controller then
// serves POST /agent/v1/jit (internal/server/jitpull.go).
type JITPull struct {
	// VMAuth verifies the identity token of the VM. The identity has the
	// instance ID, the zone and the account; the VM name comes from the
	// request and the controller compares it with the instance.
	VMAuth VMAuth
	// Open opens a sealed JIT config (SealRing.Open).
	Open func(sealed string) (string, error)
}

// CacheKeyless is the optional keyless cache of a provider preset. The
// controller then serves POST /cache/v1/{op} (internal/cachesign).
type CacheKeyless struct {
	Bucket CacheBucket
	VMAuth VMAuth
	// WarmVMAuth, when it is not nil, loads what VMAuth needs (for
	// example the public keys of the identity tokens) before the first
	// request. The startup probe waits for it (internal/warmup).
	WarmVMAuth func(ctx context.Context) error
	// Prefix is the object name prefix, for example "actions-cache".
	Prefix string
	// Project, when it is not empty, must be the project of the VM.
	Project string
	// Accounts, when it is not empty, lists the accounts that a runner VM
	// can have.
	Accounts []string
}
