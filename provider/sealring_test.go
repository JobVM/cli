// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func randKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, SealKeyBytes)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

// sealV1 makes a value in the format from before the key ID.
func sealV1(t *testing.T, key []byte, plain string) string {
	t.Helper()
	s, err := Seal(key, plain, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := strings.Split(s, ".")
	return "v1." + strings.Join(p[2:], ".")
}

func mustSeal(t *testing.T, r SealRing) string {
	t.Helper()
	s, err := r.Seal("jit", nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSealKeyIDInValue(t *testing.T) {
	key := randKey(t)
	s, _ := Seal(key, "x", nil)
	p := strings.Split(s, ".")
	if len(p) != 5 || p[0] != "v2" || p[1] != SealKeyID(key) || len(p[1]) != 8 {
		t.Fatalf("format %q", strings.Join(p[:2], "."))
	}
	// Another key: the ID tells it at once.
	if _, err := Open(randKey(t), s); !errors.Is(err, ErrSealUnknownKey) {
		t.Fatalf("other key: %v", err)
	}
	// A changed key ID with the right key: the open fails.
	bad := "v2.00000000." + strings.Join(p[2:], ".")
	if _, err := Open(key, bad); err == nil {
		t.Fatal("opened with a changed key ID")
	}
	// The format v1 (no key ID) still opens.
	if got, err := Open(key, sealV1(t, key, "old")); err != nil || got != "old" {
		t.Fatalf("v1: %q %v", got, err)
	}
}

func TestSealRingParse(t *testing.T) {
	a, b := randKey(t), randKey(t)
	r, err := ParseSealRing(hex.EncodeToString(a))
	if err != nil || len(r) != 1 || !bytes.Equal(r.SealKey(), a) {
		t.Fatalf("one key: %v", err)
	}
	text := hex.EncodeToString(a) + "," + strings.ToUpper(hex.EncodeToString(b)) + "\n"
	r, err = ParseSealRing(text)
	if err != nil || len(r) != 2 || !bytes.Equal(r.SealKey(), b) {
		t.Fatalf("two keys: %v", err)
	}
	if r.String() != hex.EncodeToString(a)+","+hex.EncodeToString(b) {
		t.Fatal("String is not the lower-case text form")
	}
	for _, bad := range []string{"", ",", "abcd", hex.EncodeToString(a) + ",", hex.EncodeToString(a) + ",xx"} {
		if _, err := ParseSealRing(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// The error text does not repeat the value.
	_, err = ParseSealRing(hex.EncodeToString(a) + ",zz")
	if err == nil || strings.Contains(err.Error(), hex.EncodeToString(a)) {
		t.Fatalf("error %v", err)
	}
}

// TestSealRingRotation runs rotations and checks the transition rule of
// docs/cloudrun.md "Seal key rotation": a value sealed in one period
// opens with the ring of the period before, the same period and the
// period after. Thus a queued job survives a rotation, and a warm
// instance up to one period old opens a new value.
func TestSealRingRotation(t *testing.T) {
	rings := []SealRing{{randKey(t)}} // the Terraform key
	for i := 0; i < 6; i++ {
		next, err := rings[len(rings)-1].Rotate(nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(next) > SealRingMax {
			t.Fatalf("ring %d has %d keys", i+1, len(next))
		}
		// The new seal key is the old newest key: it was in the secret
		// for one period before the first seal with it.
		if !bytes.Equal(next.SealKey(), rings[len(rings)-1][0]) {
			t.Fatalf("ring %d: the seal key is not the old newest key", i+1)
		}
		rings = append(rings, next)
	}
	for n, sealer := range rings {
		sealed := mustSeal(t, sealer)
		for m, opener := range rings {
			got, err := opener.Open(sealed)
			must := m >= n-1 && m <= n+1
			// Rings 0 and 1 both seal with the Terraform key, so ring 2
			// also opens a value of period 0.
			mustNot := m < n-1 || m > n+2 || (m == n+2 && n > 0)
			if must && (err != nil || got != "jit") {
				t.Errorf("sealed in period %d, ring of period %d: %v", n, m, err)
			}
			if mustNot && !errors.Is(err, ErrSealUnknownKey) {
				t.Errorf("sealed in period %d, ring of period %d: %v, want ErrSealUnknownKey", n, m, err)
			}
		}
	}
	// A copied ring opens nothing 2 periods later.
	if _, err := rings[1].Open(mustSeal(t, rings[4])); !errors.Is(err, ErrSealUnknownKey) {
		t.Fatalf("an old ring opened a new value: %v", err)
	}
}

func TestSealRingOpenV1(t *testing.T) {
	a, b := randKey(t), randKey(t)
	r := SealRing{a, b}
	for _, k := range [][]byte{a, b} {
		if got, err := r.Open(sealV1(t, k, "v1")); err != nil || got != "v1" {
			t.Fatalf("v1: %q %v", got, err)
		}
	}
	if _, err := r.Open(sealV1(t, randKey(t), "v1")); err == nil {
		t.Fatal("v1 of another key opened")
	}
}

func TestSealKeysRefresh(t *testing.T) {
	a := SealRing{randKey(t)}
	b, _ := a.Rotate(nil)
	now := time.Unix(1000, 0)
	value, fail := a.String(), error(nil)
	calls := 0
	k := NewSealKeys(a, func(context.Context) (string, error) { calls++; return value, fail })
	k.Now = func() time.Time { return now }
	k.next = now.Add(k.ttl())
	ctx := context.Background()
	if r, _ := k.Ring(ctx); !bytes.Equal(r[0], a[0]) || calls != 0 {
		t.Fatalf("a fresh ring read the secret (%d calls)", calls)
	}
	value = b.String()
	now = now.Add(11 * time.Minute)
	if r, _ := k.Ring(ctx); len(r) != 2 || calls != 1 {
		t.Fatalf("no read after the TTL: %d calls", calls)
	}
	// A read error keeps the ring and waits RetryAfter.
	now = now.Add(11 * time.Minute)
	fail = errors.New("down")
	if r, err := k.Ring(ctx); err != nil || len(r) != 2 || calls != 2 {
		t.Fatalf("error: %v, %d calls", err, calls)
	}
	now = now.Add(30 * time.Second)
	_, _ = k.Ring(ctx)
	if calls != 2 {
		t.Fatalf("read again before RetryAfter: %d calls", calls)
	}
	now = now.Add(time.Minute)
	fail = nil
	_, _ = k.Ring(ctx)
	if calls != 3 {
		t.Fatalf("no read after RetryAfter: %d calls", calls)
	}
	// A bad value is an error too: the ring stays.
	now = now.Add(11 * time.Minute)
	value = "bad"
	if r, err := k.Ring(ctx); err != nil || len(r) != 2 {
		t.Fatalf("bad value: %v", err)
	}
	// Set replaces the ring at once.
	c, _ := b.Rotate(nil)
	k.Set(c)
	s, err := k.Seal(ctx, "jit")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.Open(s); err != nil || got != "jit" || !strings.Contains(s, "."+SealKeyID(c[1])+".") {
		t.Fatalf("seal after Set: %v", err)
	}
	// No ring and no read: an error.
	if _, err := NewSealKeys(nil, nil).Seal(ctx, "x"); err == nil {
		t.Fatal("seal with no key")
	}
}

// The container opens a ring value with images/cloudrun/unseal.sh.
func TestSealRingOpensWithImageScript(t *testing.T) {
	script := "../../images/cloudrun/unseal.sh"
	if _, err := os.Stat(script); err != nil {
		t.Skip("no image script")
	}
	for _, tool := range []string{"openssl", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	run := func(ring, in string) (string, int) {
		cmd := exec.Command("bash", script)
		cmd.Env = append(os.Environ(), "JOBVM_SEAL_KEY="+ring)
		cmd.Stdin = strings.NewReader(in)
		out, err := cmd.Output()
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			return string(out), ee.ExitCode()
		case err != nil:
			t.Fatal(err)
		}
		return string(out), 0
	}
	r0 := SealRing{randKey(t)}
	r1, _ := r0.Rotate(nil)
	r2, _ := r1.Rotate(nil)
	r3, _ := r2.Rotate(nil)
	plain := strings.Repeat("eyJkIjoiSklUIn0=", 50)
	// A value of the period before, with the ring of a new task.
	s1, _ := r1.Seal(plain, nil)
	if got, code := run(r2.String(), s1); code != 0 || got != plain {
		t.Fatalf("ring 2, value 1: code %d", code)
	}
	// Upper-case hex in the ring gives the same key ID.
	if got, code := run(strings.ToUpper(r2.String()), s1); code != 0 || got != plain {
		t.Fatalf("upper-case ring: code %d", code)
	}
	// An old ring: exit code 3.
	s3, _ := r3.Seal(plain, nil)
	if _, code := run(r0.String(), s3); code != 3 {
		t.Fatalf("old ring: code %d, want 3", code)
	}
	// v1 with a ring: the script tries each key.
	if got, code := run(r2.String(), sealV1(t, r2[2], plain)); code != 0 || got != plain {
		t.Fatalf("v1 with a ring: code %d", code)
	}
	// A changed MAC: exit code 1.
	bad := s1[:len(s1)-4] + "AAA="
	if _, code := run(r2.String(), bad); code != 1 {
		t.Fatalf("bad mac: code %d", code)
	}
	// A bad ring: exit code 1.
	if _, code := run(r2.String()+",abc", s1); code != 1 {
		t.Fatalf("bad ring: code %d", code)
	}
	// A key ID that is not 8 hex characters: exit code 1, not 3.
	p := strings.SplitN(s1, ".", 3)
	for _, kid := range []string{"", "$(id)", "ABCDEF01", "0123456789"} {
		if _, code := run(r2.String(), p[0]+"."+kid+"."+p[2]); code != 1 {
			t.Fatalf("key ID %q: code %d", kid, code)
		}
	}
}
