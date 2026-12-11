// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// SealKeyBytes is the size of a seal key: 32 bytes for AES-256 and 32
// bytes for HMAC-SHA256.
const SealKeyBytes = 64

// ParseSealKey reads a seal key in hex (128 characters).
func ParseSealKey(s string) ([]byte, error) {
	k, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(k) != SealKeyBytes {
		return nil, fmt.Errorf("seal key: want %d bytes in hex", SealKeyBytes)
	}
	return k, nil
}

// SealKeyID returns the key ID of a seal key: the first 8 hex characters
// of the SHA-256 of the key in lower-case hex. The sealed value carries
// the ID, so the container picks the key with no try of each key. The ID
// is 32 bits of a hash of a 512-bit random key; it does not show the key.
// images/cloudrun/unseal.sh computes the same ID with sha256sum.
func SealKeyID(key []byte) string {
	h := sha256.Sum256([]byte(hex.EncodeToString(key)))
	return hex.EncodeToString(h[:4])
}

// ErrSealUnknownKey tells that the sealed value names a key ID that the
// key ring does not have. A container that read the secret before the
// key was in it has an old ring; a new container has the key.
var ErrSealUnknownKey = errors.New("seal: unknown key ID")

// SealRingMax is the number of keys in a ring after a rotation: the next
// key, the seal key and the previous key (docs/cloudrun.md, "Seal key
// rotation").
const SealRingMax = 3

// SealRing is the value of the seal key secret: one or more seal keys,
// the newest first. The text form is the keys in hex, separated by
// commas. One key with no comma is the format from before the rotation.
//
// The rotation adds a new key at the front and keeps 2 older keys. The
// controller seals with the second key (SealKey), not with the newest.
// Thus a key is in the secret for one rotation period before the first
// seal with it, and for one period after the last seal with it. A
// container that read the secret up to one period before or after a
// seal can open the value.
type SealRing [][]byte

// ParseSealRing reads the text form of a ring.
func ParseSealRing(s string) (SealRing, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("seal key: empty")
	}
	parts := strings.Split(s, ",")
	if len(parts) > 8 {
		return nil, errors.New("seal key: too many keys")
	}
	r := make(SealRing, 0, len(parts))
	for i, p := range parts {
		k, err := ParseSealKey(p)
		if err != nil {
			return nil, fmt.Errorf("seal key %d: want %d bytes in hex", i+1, SealKeyBytes)
		}
		r = append(r, k)
	}
	return r, nil
}

// String returns the text form: the keys in lower-case hex, separated by
// commas. It is the secret value: never log it.
func (r SealRing) String() string {
	out := make([]string, len(r))
	for i, k := range r {
		out[i] = hex.EncodeToString(k)
	}
	return strings.Join(out, ",")
}

// SealKey returns the key that the controller seals with: the second key,
// or the only key of a ring with one key.
func (r SealRing) SealKey() []byte {
	switch {
	case len(r) >= 2:
		return r[1]
	case len(r) == 1:
		return r[0]
	}
	return nil
}

// IDs returns the key IDs, the newest first. They are not secret.
func (r SealRing) IDs() []string {
	out := make([]string, len(r))
	for i, k := range r {
		out[i] = SealKeyID(k)
	}
	return out
}

// Rotate returns a new ring: a new random key, then the first
// SealRingMax-1 keys of r. The new seal key is the old newest key.
func (r SealRing) Rotate(rnd io.Reader) (SealRing, error) {
	if rnd == nil {
		rnd = rand.Reader
	}
	k := make([]byte, SealKeyBytes)
	if _, err := io.ReadFull(rnd, k); err != nil {
		return nil, err
	}
	out := SealRing{k}
	for _, old := range r {
		if len(out) == SealRingMax {
			break
		}
		if hmac.Equal(old, k) {
			continue
		}
		out = append(out, old)
	}
	return out, nil
}

// Seal seals plain with the seal key of the ring.
func (r SealRing) Seal(plain string, rnd io.Reader) (string, error) {
	k := r.SealKey()
	if k == nil {
		return "", errors.New("seal: no key")
	}
	return Seal(k, plain, rnd)
}

// Open opens a sealed value with the key of its key ID. A "v1" value has
// no key ID: Open tries each key (the MAC finds the right key). A key ID
// that is not in the ring gives ErrSealUnknownKey.
func (r SealRing) Open(sealed string) (string, error) {
	if kid, ok := sealedKeyID(sealed); ok {
		for _, k := range r {
			if SealKeyID(k) == kid {
				return Open(k, sealed)
			}
		}
		return "", ErrSealUnknownKey
	}
	err := errors.New("seal: no key")
	for _, k := range r {
		var plain string
		if plain, err = Open(k, sealed); err == nil {
			return plain, nil
		}
	}
	return "", err
}

// sealedKeyID returns the key ID of a "v2" value.
func sealedKeyID(sealed string) (string, bool) {
	p := strings.SplitN(sealed, ".", 3)
	if len(p) == 3 && p[0] == "v2" {
		return p[1], true
	}
	return "", false
}

// Seal encrypts a JIT config for a serverless runner. The platform keeps
// the environment overrides of an execution in its API and in its audit
// logs (Cloud Run: the System Event audit log, 400 days). Thus the
// controller sends only the sealed value; the container gets the key from
// the secret store and opens it (images/cloudrun/entrypoint.sh).
//
// Format: "v2." + key ID + "." + base64(iv) + "." + base64(ciphertext) +
// "." + base64(mac). AES-256-CBC with PKCS#7 padding, then HMAC-SHA256
// over iv and ciphertext (encrypt-then-MAC). The container uses the
// openssl CLI, which has no AES-GCM in "openssl enc". The key ID
// (SealKeyID) is not in the MAC: a changed ID selects another key or no
// key, and the open then fails. The format "v1" is the same with no key
// ID; Open still accepts it.
func Seal(key []byte, plain string, rnd io.Reader) (string, error) {
	body, err := sealBody(key, plain, rnd)
	if err != nil {
		return "", err
	}
	return "v2." + SealKeyID(key) + "." + body, nil
}

// SealV1 seals in the format "v1" (no key ID): the format from before
// the key rotation. An older image (unseal.sh and jobvm-serverless that
// accept only "v1" and one key) opens it. The controller uses it while
// the rotation is off.
func SealV1(key []byte, plain string, rnd io.Reader) (string, error) {
	body, err := sealBody(key, plain, rnd)
	if err != nil {
		return "", err
	}
	return "v1." + body, nil
}

// sealBody returns base64(iv) + "." + base64(ciphertext) + "." +
// base64(mac).
func sealBody(key []byte, plain string, rnd io.Reader) (string, error) {
	if len(key) != SealKeyBytes {
		return "", errors.New("seal: bad key size")
	}
	if rnd == nil {
		rnd = rand.Reader
	}
	block, err := aes.NewCipher(key[:32])
	if err != nil {
		return "", err
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := io.ReadFull(rnd, iv); err != nil {
		return "", err
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	buf := append([]byte(plain), make([]byte, pad)...)
	for i := len(plain); i < len(buf); i++ {
		buf[i] = byte(pad)
	}
	ct := make([]byte, len(buf))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, buf)
	m := hmac.New(sha256.New, key[32:])
	m.Write(iv)
	m.Write(ct)
	b := base64.StdEncoding.EncodeToString
	return b(iv) + "." + b(ct) + "." + b(m.Sum(nil)), nil
}

// Open is the reverse of Seal with one key. It accepts "v1" and "v2". A
// "v2" value of another key ID gives ErrSealUnknownKey.
func Open(key []byte, sealed string) (string, error) {
	if len(key) != SealKeyBytes {
		return "", errors.New("seal: bad key size")
	}
	p := strings.Split(sealed, ".")
	switch {
	case len(p) == 4 && p[0] == "v1":
	case len(p) == 5 && p[0] == "v2":
		if p[1] != SealKeyID(key) {
			return "", ErrSealUnknownKey
		}
		p = append(p[:1], p[2:]...)
	default:
		return "", errors.New("seal: bad format")
	}
	var raw [3][]byte
	for i := range raw {
		var err error
		if raw[i], err = base64.StdEncoding.DecodeString(p[i+1]); err != nil {
			return "", errors.New("seal: bad base64")
		}
	}
	iv, ct, mac := raw[0], raw[1], raw[2]
	m := hmac.New(sha256.New, key[32:])
	m.Write(iv)
	m.Write(ct)
	if !hmac.Equal(m.Sum(nil), mac) {
		return "", errors.New("seal: bad mac")
	}
	if len(iv) != aes.BlockSize || len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return "", errors.New("seal: bad size")
	}
	block, err := aes.NewCipher(key[:32])
	if err != nil {
		return "", err
	}
	out := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, ct)
	pad := int(out[len(out)-1])
	if pad == 0 || pad > aes.BlockSize {
		return "", errors.New("seal: bad padding")
	}
	return string(out[:len(out)-pad]), nil
}

// SealKeys holds the seal key ring of the controller. Fetch reads the
// newest value of the secret (GCP: Secret Manager "latest"). Ring calls
// Fetch when the ring is older than TTL. Cloud Run reads an env value
// from a secret only at the instance start, and a controller instance
// can live for days. Thus the controller reads the secret again.
//
// Only one Fetch runs at a time, and it runs without the lock. The
// caller that starts it waits for it. The other callers use the current
// ring and do not wait. Thus a slow read does not stop the other seals.
//
// On a Fetch error, Ring keeps the old ring and tries again after
// RetryAfter. An old ring is good for one rotation period: its seal key
// is in the newest ring as the seal key or the previous key. When the
// reads fail and the ring becomes older than Period, Ring logs a
// warning, at most one in each TTL. The warning has the age and the
// error. It never has a key.
type SealKeys struct {
	Fetch      func(ctx context.Context) (string, error) // nil: the ring never changes
	TTL        time.Duration                             // 0: 10 min
	RetryAfter time.Duration                             // 0: 1 min
	Now        func() time.Time                          // nil: time.Now
	// Period is the rotation period (SealRotation.Every). 0: no warning
	// for an old ring.
	Period time.Duration
	Log    *slog.Logger // nil: slog.Default()
	// V1 seals in the format "v1" with the seal key of the ring (SealV1),
	// as before the key rotation. The controller sets it while the
	// rotation is off, so an older image still opens each value.
	V1 bool

	mu      sync.Mutex
	ring    SealRing
	got     time.Time // the time of the current ring (the start, a Fetch or Set)
	next    time.Time // the time of the next Fetch
	lastErr error
	// busy is not nil while a Fetch runs. It closes when the Fetch ends.
	busy chan struct{}
	// gen counts the Set calls. A Fetch that started before a Set does
	// not replace the ring of the Set.
	gen    uint64
	warned time.Time // the time of the last warning for an old ring
}

// NewSealKeys returns a holder with the first ring (the env value at the
// start). fetch can be nil.
func NewSealKeys(first SealRing, fetch func(ctx context.Context) (string, error)) *SealKeys {
	k := &SealKeys{Fetch: fetch, ring: first}
	k.got = k.now()
	k.next = k.got.Add(k.ttl())
	return k
}

func (k *SealKeys) log() *slog.Logger {
	if k.Log != nil {
		return k.Log
	}
	return slog.Default()
}

func (k *SealKeys) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func (k *SealKeys) ttl() time.Duration {
	if k.TTL > 0 {
		return k.TTL
	}
	return 10 * time.Minute
}

// Ring returns the ring. It reads the secret again when the ring is old.
// It returns an error only when it has no ring at all. A caller with no
// ring waits for a Fetch that runs, or for the end of ctx.
func (k *SealKeys) Ring(ctx context.Context) (SealRing, error) {
	k.mu.Lock()
	if k.Fetch != nil && k.busy == nil && !k.now().Before(k.next) {
		done := make(chan struct{})
		k.busy = done
		gen := k.gen
		k.mu.Unlock()
		k.refresh(ctx, gen, done)
		k.mu.Lock()
	}
	for len(k.ring) == 0 && k.busy != nil {
		done := k.busy
		k.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		k.mu.Lock()
	}
	defer k.mu.Unlock()
	if len(k.ring) == 0 {
		if k.lastErr != nil {
			return nil, k.lastErr
		}
		return nil, errors.New("seal: no key")
	}
	return k.ring, nil
}

// refresh runs one Fetch without k.mu. done is k.busy. gen is k.gen at
// the start of the Fetch.
func (k *SealKeys) refresh(ctx context.Context, gen uint64, done chan struct{}) {
	var (
		r   SealRing
		err = errors.New("seal key read: no result")
	)
	defer func() {
		// Also after a panic of Fetch: the next caller can start a Fetch.
		k.mu.Lock()
		defer k.mu.Unlock()
		k.fetched(gen, r, err)
		k.busy = nil
		close(done)
	}()
	r, err = k.fetch(ctx)
}

// fetched keeps the result of one Fetch. k.mu is held.
func (k *SealKeys) fetched(gen uint64, r SealRing, err error) {
	now := k.now()
	if err == nil {
		// A Set during the Fetch has a newer ring: keep it.
		if gen == k.gen {
			k.ring, k.got = r, now
		}
		k.lastErr = nil
		k.next = now.Add(k.ttl())
		return
	}
	k.lastErr = err
	retry := k.RetryAfter
	if retry <= 0 {
		retry = time.Minute
	}
	k.next = now.Add(retry)
	age := now.Sub(k.got)
	if k.Period <= 0 || len(k.ring) == 0 || age <= k.Period {
		return
	}
	if !k.warned.IsZero() && now.Sub(k.warned) < k.ttl() {
		return
	}
	k.warned = now
	k.log().Warn("seal key: the secret read fails, and the ring is older than one rotation period; "+
		"a serverless job that starts after a rotation can fail to open its JIT config",
		"age", age.Round(time.Second).String(), "period", k.Period.String(), "err", err.Error())
}

// Set replaces the ring. The rotation knows the new ring at once.
func (k *SealKeys) Set(r SealRing) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.ring, k.lastErr = r, nil
	k.gen++
	k.got = k.now()
	k.next = k.got.Add(k.ttl())
}

func (k *SealKeys) fetch(ctx context.Context) (SealRing, error) {
	text, err := k.Fetch(ctx)
	if err != nil {
		return nil, fmt.Errorf("seal key read: %w", err)
	}
	return ParseSealRing(text)
}

// Seal seals plain with the seal key of the ring.
func (k *SealKeys) Seal(ctx context.Context, plain string) (string, error) {
	r, err := k.Ring(ctx)
	if err != nil {
		return "", err
	}
	if k.V1 {
		return SealV1(r.SealKey(), plain, nil)
	}
	return r.Seal(plain, nil)
}
