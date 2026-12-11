// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// The test vector of the proof. docs/telemetry.md ("Proof of the
// license") has the same values; the license server test uses them.
const (
	vecLicense = "lic_test_0123456789abcdef"
	vecInstall = "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	vecProof   = "v1=2d75a5a3c4d40ce2df584eb3cab8a633fe98c74bafce2b9f97c320d8bef62c5c"
	vecNext    = "v1=d61293a4e1378c8b9fbdb1ec94f6532023b3519cb35ed2f26c084556c3326b36"
)

func TestProofVector(t *testing.T) {
	// 2026-12-06 in UTC. The time zone of t does not change the day.
	at := time.Date(2026, 12, 6, 23, 59, 59, 0, time.UTC)
	if got := Proof(vecLicense, vecInstall, at); got != vecProof {
		t.Fatalf("proof %s, want %s", got, vecProof)
	}
	kyiv := time.FixedZone("UTC+2", 2*3600)
	if got := Proof(vecLicense, vecInstall, at.In(kyiv)); got != vecProof {
		t.Fatalf("proof in UTC+2 %s", got)
	}
	if got := Proof(vecLicense, vecInstall, at.Add(time.Second)); got != vecNext {
		t.Fatalf("proof of the next day %s, want %s", got, vecNext)
	}
	for _, c := range [][2]string{{"", vecInstall}, {"bad license!", vecInstall}, {vecLicense, ""}, {vecLicense, "not-a-uuid"}} {
		if got := Proof(c[0], c[1], at); got != "" {
			t.Errorf("Proof(%q, %q) = %q, want no proof", c[0], c[1], got)
		}
	}
}

// headerServer keeps the proof header of each request.
type headerServer struct {
	mu     sync.Mutex
	proofs []string
	has    []bool
}

func (h *headerServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	_, ok := r.Header[http.CanonicalHeaderKey(ProofHeader)]
	h.proofs = append(h.proofs, r.Header.Get(ProofHeader))
	h.has = append(h.has, ok)
	h.mu.Unlock()
	w.WriteHeader(204)
}

// TestSendProofHeader: the daily send has the proof of the send day. The
// license ID of the lease comes first. An install without a license ID
// sends no header.
func TestSendProofHeader(t *testing.T) {
	for _, tc := range []struct {
		name       string
		lease, cfg string
		want       string
	}{
		{"lease license", vecLicense, "", vecNext},
		{"configured license only", "", vecLicense, vecNext},
		{"lease first", vecLicense, "lic_other", vecNext},
		{"no license", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs := &headerServer{}
			srv := httptest.NewServer(hs)
			defer srv.Close()
			now := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
			m, _ := newManager(t, &provider.MemState{}, srv, &now, true)
			m.Facts.LicenseID = tc.cfg
			m.Identity = func(context.Context) (string, string, error) { return vecInstall, tc.lease, nil }
			ctx := context.Background()
			m.Tick(ctx) // the first tick: notice and plan
			now = time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)
			m.Tick(ctx) // the send of 2026-12-06, on 2026-12-07
			hs.mu.Lock()
			defer hs.mu.Unlock()
			if len(hs.proofs) != 1 {
				t.Fatalf("sends %d", len(hs.proofs))
			}
			if hs.proofs[0] != tc.want || hs.has[0] != (tc.want != "") {
				t.Fatalf("header %q (set %v), want %q", hs.proofs[0], hs.has[0], tc.want)
			}
			if strings.Contains(hs.proofs[0], vecLicense) {
				t.Fatal("the license ID is in the header")
			}
		})
	}
}
