// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/attest"
)

type cliSigner struct{ k *ecdsa.PrivateKey }

func (s cliSigner) KeyID() string { return "kms-key/1" }
func (s cliSigner) SignDigest(_ context.Context, d []byte) ([]byte, error) {
	return s.k.Sign(rand.Reader, d, crypto.SHA256)
}

func TestAttestVerify(t *testing.T) {
	dir := t.TempDir()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pubFile := filepath.Join(dir, "attest.pub")
	if err := os.WriteFile(pubFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	art := []byte("release bytes")
	artFile := filepath.Join(dir, "app.tar.gz")
	_ = os.WriteFile(artFile, art, 0o600)
	sum := sha256.Sum256(art)
	var gzb bytes.Buffer
	zw := gzip.NewWriter(&gzb)
	_, _ = zw.Write([]byte(`{"host":"github.com","addr":"140.82.112.3","port":443,"result":"ok"}` + "\n"))
	_ = zw.Close()
	files := filepath.Join(dir, "job")
	_ = os.MkdirAll(files, 0o700)
	_ = os.WriteFile(filepath.Join(files, attest.FileExec), gzb.Bytes(), 0o600)
	st, err := attest.Build(attest.Job{Owner: "octo-org", Repo: "app", JobID: 5, RunID: 6, VM: "jobvm-5", Isolation: "strict"},
		attest.Input{Files: map[string][]byte{attest.FileExec: gzb.Bytes(), attest.FileNet: gzb.Bytes(),
			attest.FileSubjects: []byte(hex.EncodeToString(sum[:]) + "  app.tar.gz\n")}})
	if err != nil {
		t.Fatal(err)
	}
	env, err := attest.Sign(context.Background(), cliSigner{key}, st)
	if err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(env)
	envFile := filepath.Join(dir, "5.intoto.jsonl")
	_ = os.WriteFile(envFile, append(line, '\n'), 0o600)

	runOut := func(args ...string) (int, string) {
		var out bytes.Buffer
		code, err := run(context.Background(), append([]string{"attest", "verify"}, args...), &out)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return code, out.String()
	}
	code, out := runOut("--key", pubFile, "--artifact", artFile, "--repo", "octo-org/app", "--isolation", "strict",
		"--files", files, envFile)
	if code != 0 || !strings.Contains(out, "ok   subject app.tar.gz") || !strings.Contains(out, "ok   file exec.jsonl.gz") ||
		!strings.Contains(out, "skip file net.jsonl.gz") || !strings.Contains(out, "github.com") || !strings.Contains(out, "ok   signature\n") {
		t.Errorf("code %d\n%s", code, out)
	}
	// A wrong digest, repository or isolation level fails with exit 1.
	for _, args := range [][]string{
		{"--digest", "sha256:" + strings.Repeat("0", 64)},
		{"--repo", "other/app"},
		{"--isolation", "standard"},
	} {
		if code, out := runOut(append(append([]string{"--key", pubFile}, args...), envFile)...); code != 1 || !strings.Contains(out, "FAIL") {
			t.Errorf("%v: code %d\n%s", args, code, out)
		}
	}
	// A changed file fails.
	_ = os.WriteFile(filepath.Join(files, attest.FileExec), []byte("x"), 0o600)
	if code, out := runOut("--key", pubFile, "--files", files, envFile); code != 1 || !strings.Contains(out, "FAIL file exec.jsonl.gz") {
		t.Errorf("changed file: code %d\n%s", code, out)
	}
	// Another key fails.
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ = x509.MarshalPKIXPublicKey(&other.PublicKey)
	_ = os.WriteFile(pubFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600)
	if code, out := runOut("--key", pubFile, envFile); code != 1 || !strings.Contains(out, "FAIL signature") {
		t.Errorf("other key: code %d\n%s", code, out)
	}
	// Usage errors: exit 2.
	var buf bytes.Buffer
	if code, err := run(context.Background(), []string{"attest", "verify", envFile}, &buf); code != 2 || err == nil {
		t.Errorf("no key: %d %v", code, err)
	}
	if code, err := run(context.Background(), []string{"attest"}, &buf); code != 2 || err == nil {
		t.Errorf("no subcommand: %d %v", code, err)
	}
}
