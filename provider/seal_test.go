// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestSealOpen(t *testing.T) {
	key := make([]byte, SealKeyBytes)
	_, _ = rand.Read(key)
	for _, plain := range []string{"x", "0123456789abcdef", strings.Repeat("eyJh", 500)} {
		s, err := Seal(key, plain, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(plain) > 8 && strings.Contains(s, plain) {
			t.Fatal("not sealed")
		}
		got, err := Open(key, s)
		if err != nil || got != plain {
			t.Fatalf("open %q: %q %v", plain, got, err)
		}
		// A changed byte fails the MAC.
		bad := []byte(s)
		bad[len(bad)/2] ^= 1
		if _, err := Open(key, string(bad)); err == nil {
			t.Error("tampered value opened")
		}
	}
	if _, err := ParseSealKey(hex.EncodeToString(key)); err != nil {
		t.Error(err)
	}
	if _, err := ParseSealKey("abcd"); err == nil {
		t.Error("short key accepted")
	}
}

// The container opens the value with images/cloudrun/unseal.sh (openssl).
func TestSealOpensWithImageScript(t *testing.T) {
	script := "../../images/cloudrun/unseal.sh"
	if _, err := os.Stat(script); err != nil {
		t.Skip("no image script")
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("no openssl")
	}
	key := make([]byte, SealKeyBytes)
	_, _ = rand.Read(key)
	plain := strings.Repeat("eyJkIjoiSklUIn0=", 100)
	s, _ := Seal(key, plain, nil)
	run := func(k, in string) (string, error) {
		cmd := exec.Command("bash", script)
		cmd.Env = append(os.Environ(), "JOBVM_SEAL_KEY="+k)
		cmd.Stdin = strings.NewReader(in)
		out, err := cmd.Output()
		return string(out), err
	}
	got, err := run(hex.EncodeToString(key), s)
	if err != nil || got != plain {
		t.Fatalf("unseal.sh: %v, equal %v", err, got == plain)
	}
	other := make([]byte, SealKeyBytes)
	if _, err := run(hex.EncodeToString(other), s); err == nil {
		t.Error("unseal.sh opened the value with a wrong key")
	}
}
