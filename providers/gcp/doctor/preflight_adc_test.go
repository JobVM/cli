// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// pre.gcp.project warns when the checks use a gcloud token (no ADC):
// terraform and tofu need ADC. With ADC (no static token) it passes.
func TestPreflightProjectNoADC(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"projectNumber":"123","projectId":"acme-ci-123","lifecycleState":"ACTIVE"}`)
	}))
	defer srv.Close()
	client := &http.Client{Transport: rewriteTransport{base: srv.URL, rt: http.DefaultTransport}}
	account := func(context.Context) string { return "user@example.com" }
	const secret = "ya29.secret-value"
	for _, tc := range []struct {
		name  string
		token string
		want  provider.Status
	}{
		{"adc", "", provider.Pass},
		{"gcloud token", secret, provider.Warn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Preflight{API: &HTTPAPI{Client: client, Token: tc.token}, Project: "acme-ci-123", Account: account}
			r := p.checkProject(context.Background())
			if r.Status != tc.want {
				t.Fatalf("status %s, want %s: %s", r.Status, tc.want, r.Reason)
			}
			if tc.want == provider.Warn {
				if r.Fix != "gcloud auth application-default login" || !strings.Contains(r.Reason, "no Application Default Credentials") {
					t.Errorf("reason %q fix %q", r.Reason, r.Fix)
				}
			}
			if strings.Contains(r.Reason+r.Fix+strings.Join(r.Details, " "), secret) {
				t.Error("the result has the token")
			}
		})
	}
}
