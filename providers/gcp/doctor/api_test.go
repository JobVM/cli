// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// noServiceUse is the answer of Cloud Storage to a call with a quota
// project that the caller may not use (2026-12-24, with neutral names).
const noServiceUse = `jobvm-controller@p1.iam.gserviceaccount.com does not have serviceusage.services.use access to the Google Cloud project. Permission &#39;serviceusage.services.use&#39; denied on resource (or it may not exist).`

// errorServer answers each API call with status and message.
func errorServer(t *testing.T, status int, msg string) *HTTPAPI {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg}})
	}))
	t.Cleanup(srv.Close)
	return &HTTPAPI{Client: &http.Client{Transport: rewriteTransport{base: srv.URL, rt: http.DefaultTransport}}, Token: "tok"}
}

func TestErrorText(t *testing.T) {
	ctx := context.Background()
	err := errorServer(t, 403, noServiceUse).Get(ctx, storageAPI+"b/x", nil)
	var he *HTTPError
	if !errors.As(err, &he) || he.Permission != "serviceusage.services.use" || strings.Contains(he.Msg, "&#39;") ||
		!strings.Contains(he.Msg, "Permission 'serviceusage.services.use' denied on resource (or it may not exist).") {
		t.Errorf("error %+v", he)
	}
	err = errorServer(t, 500, strings.Repeat("a long wörd ", 60)).Get(ctx, storageAPI+"b/x", nil)
	if !errors.As(err, &he) || !strings.HasSuffix(he.Msg, "...") || he.Permission != "" {
		t.Errorf("error %+v", he)
	}
	if last := strings.Fields(strings.TrimSuffix(he.Msg, "...")); last[len(last)-1] != "a" && last[len(last)-1] != "long" && last[len(last)-1] != "wörd" {
		t.Errorf("the cut is in a word: %q", he.Msg)
	}
	for msg, want := range map[string]string{
		"Required 'compute.images.get' permission for 'projects/imgs/global/images/x'":                              "compute.images.get",
		`The principal lacks IAM permission "cloudtasks.queues.get" for the resource "projects/p1" (or it may not)`: "cloudtasks.queues.get",
		"Access Denied: Dataset p1:d: Permission bigquery.datasets.get denied on dataset p1:d":                      "bigquery.datasets.get",
		"See https://console.developers.google.com/apis for x@p1.iam.gserviceaccount.com and run.googleapis.com ":   "",
		"The caller does not have permission": "",
	} {
		if got := deniedPermission(msg); got != want {
			t.Errorf("deniedPermission(%q) = %q, want %q", msg, got, want)
		}
	}
}

// TestControllerAPIHasNoQuotaProject: the controller has a service account
// without serviceusage.services.use, so its calls must not name a quota
// project. The CLI must: user credentials need it.
func TestControllerAPIHasNoQuotaProject(t *testing.T) {
	var header []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"x","token_type":"Bearer","expires_in":3600}`)
			return
		}
		header = r.Header.Values("X-Goog-User-Project")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	use := func(creds map[string]string) {
		b, _ := json.Marshal(creds)
		p := filepath.Join(t.TempDir(), "adc.json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", p)
	}
	ctx := context.Background()
	use(map[string]string{"type": "service_account", "client_email": "jobvm-controller@p1.iam.gserviceaccount.com", "private_key_id": "k",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "token_uri": srv.URL + "/token"})
	for _, x := range []struct {
		name string
		make func(context.Context, string) (*HTTPAPI, error)
		want string
	}{{"controller", NewControllerAPI, ""}, {"CLI", NewHTTPAPI, "p1"}} {
		api, err := x.make(ctx, "p1")
		if err != nil {
			t.Fatal(err)
		}
		if err := api.Get(ctx, srv.URL+"/read", nil); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(header, ","); got != x.want {
			t.Errorf("%s: quota project %q, want %q", x.name, got, x.want)
		}
	}
	// A local run of the controller with the credentials of a user.
	use(map[string]string{"type": "authorized_user", "client_id": "i", "client_secret": "s", "refresh_token": "r"})
	if api, err := NewControllerAPI(ctx, "p1"); err != nil || api.QuotaProject != "p1" {
		t.Errorf("user credentials: %+v, %v", api, err)
	}
}
