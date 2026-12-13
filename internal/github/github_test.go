// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestVerifySignature(t *testing.T) {
	secret, body := []byte("s3cret"), []byte(`{"a":1}`)
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	good := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !VerifySignature(secret, body, good) {
		t.Error("good signature rejected")
	}
	for _, h := range []string{"", "sha1=" + good[7:], "sha256=zz", good[:len(good)-2] + "00"} {
		if VerifySignature(secret, body, h) {
			t.Errorf("bad signature %q accepted", h)
		}
	}
	if VerifySignature(nil, body, good) {
		t.Error("empty secret must reject")
	}
}

func TestAppTokenAndJIT(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	tokenCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case r.Method == "POST" && r.URL.Path == "/app/installations/42/access_tokens":
			tokenCalls++
			parts := strings.Split(auth, ".")
			if len(parts) != 3 {
				t.Fatalf("not a JWT: %q", auth)
			}
			sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
			sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
				t.Fatalf("bad JWT signature: %v", err)
			}
			claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
			if !strings.Contains(string(claims), `"iss":"7"`) {
				t.Errorf("claims %s", claims)
			}
			json.NewEncoder(w).Encode(map[string]any{"token": "ghs_inst", "expires_at": time.Now().Add(time.Hour)})
		case r.Method == "POST" && r.URL.Path == "/repos/acme/web/actions/runners/generate-jitconfig":
			if auth != "ghs_inst" {
				t.Errorf("auth %q", auth)
			}
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			if in["name"] != "jobvm-1" || in["runner_group_id"].(float64) != 1 {
				t.Errorf("body %v", in)
			}
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"runner": map[string]any{"id": 9, "name": "jobvm-1"}, "encoded_jit_config": "abc"})
		case r.Method == "GET" && r.URL.Path == "/orgs/acme/actions/runners":
			json.NewEncoder(w).Encode(map[string]any{"runners": []map[string]any{{"id": 3, "name": "jobvm-2", "busy": true}}})
		case r.Method == "DELETE":
			w.WriteHeader(404)
			w.Write([]byte(`{"message":"Not Found"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()

	app := &App{AppID: 7, Key: key, BaseURL: srv.URL}
	c := &Client{BaseURL: srv.URL, Tokens: app}
	ctx := context.Background()
	repo := Target{Owner: "acme", Repo: "web", InstallationID: 42}
	for range 2 {
		cfg, err := c.GenerateJITConfig(ctx, repo, "jobvm-1", []string{"jobvm"})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.EncodedJITConfig != "abc" || cfg.Runner.ID != 9 {
			t.Errorf("cfg %+v", cfg)
		}
	}
	if tokenCalls != 1 {
		t.Errorf("token calls = %d, want 1 (cache)", tokenCalls)
	}
	org := Target{Owner: "acme", InstallationID: 42}
	r, err := c.FindRunner(ctx, org, "jobvm-2")
	if err != nil || r == nil || !r.Busy {
		t.Fatalf("FindRunner = %+v, %v", r, err)
	}
	if r, _ := c.FindRunner(ctx, org, "nope"); r != nil {
		t.Error("want nil")
	}
	if err := c.DeleteRunner(ctx, org, 3); err != nil {
		t.Errorf("404 delete must be nil, got %v", err)
	}
}

func TestParsePrivateKey(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p1 := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	b8, _ := x509.MarshalPKCS8PrivateKey(key)
	p8 := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b8})
	for _, p := range [][]byte{p1, p8} {
		if _, err := ParsePrivateKey(p); err != nil {
			t.Error(err)
		}
	}
	if _, err := ParsePrivateKey([]byte("nope")); err == nil {
		t.Error("want error")
	}
}

func TestFailedToRetry(t *testing.T) {
	t0 := time.Now()
	ds := []Delivery{
		{ID: 1, GUID: "a", Event: "workflow_job", StatusCode: 502, DeliveredAt: t0},
		{ID: 2, GUID: "a", Event: "workflow_job", StatusCode: 202, DeliveredAt: t0.Add(time.Minute), Redelivery: true},
		{ID: 3, GUID: "b", Event: "workflow_job", StatusCode: 0, DeliveredAt: t0},
		{ID: 4, GUID: "b", Event: "workflow_job", StatusCode: 503, DeliveredAt: t0.Add(time.Minute)},
		{ID: 5, GUID: "c", Event: "workflow_job", StatusCode: 500, DeliveredAt: t0},
		{ID: 6, GUID: "c", Event: "workflow_job", StatusCode: 500, DeliveredAt: t0.Add(1)},
		{ID: 7, GUID: "c", Event: "workflow_job", StatusCode: 500, DeliveredAt: t0.Add(2)},
		{ID: 8, GUID: "d", Event: "ping", StatusCode: 500, DeliveredAt: t0},
		// A policy refusal and bad JSON get the same answer again: no try.
		{ID: 9, GUID: "e", Event: "workflow_job", StatusCode: 403, DeliveredAt: t0},
		{ID: 10, GUID: "f", Event: "workflow_job", StatusCode: 400, DeliveredAt: t0},
		// A 429 and a 401 (the secret can change) get a try.
		{ID: 11, GUID: "g", Event: "workflow_job", StatusCode: 429, DeliveredAt: t0},
		{ID: 12, GUID: "h", Event: "workflow_job", StatusCode: 401, DeliveredAt: t0},
		// The newest delivery decides: a 503, then a 403.
		{ID: 13, GUID: "i", Event: "workflow_job", StatusCode: 503, DeliveredAt: t0},
		{ID: 14, GUID: "i", Event: "workflow_job", StatusCode: 403, DeliveredAt: t0.Add(time.Minute)},
	}
	got := FailedToRetry(ds, 3)
	if !slices.Equal(got, []int64{4, 11, 12}) {
		t.Errorf("got %v, want [4 11 12]", got)
	}
}

func TestRetryable(t *testing.T) {
	for code, want := range map[int]bool{0: true, 200: false, 400: false, 401: true, 403: false, 404: false,
		408: true, 422: false, 429: true, 500: true, 502: true, 503: true, 504: true} {
		if got := Retryable(code); got != want {
			t.Errorf("Retryable(%d) = %v, want %v", code, got, want)
		}
	}
}

func TestDeliveriesPaging(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	now := time.Now().UTC()
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/hook/deliveries" && r.URL.Query().Get("cursor") == "":
			w.Header().Set("Link", "<"+srvURL+"/app/hook/deliveries?per_page=100&cursor=p2>; rel=\"next\"")
			json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "guid": "a", "event": "workflow_job", "status_code": 500, "delivered_at": now}})
		case r.URL.Path == "/app/hook/deliveries" && r.URL.Query().Get("cursor") == "p2":
			json.NewEncoder(w).Encode([]map[string]any{
				{"id": 2, "guid": "b", "event": "workflow_job", "status_code": 500, "delivered_at": now.Add(-time.Minute)},
				{"id": 3, "guid": "c", "event": "workflow_job", "status_code": 500, "delivered_at": now.Add(-5 * time.Hour)},
			})
		case r.Method == "POST" && r.URL.Path == "/app/hook/deliveries/2/attempts":
			w.WriteHeader(202)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	app := &App{AppID: 1, Key: key, BaseURL: srv.URL}
	ds, err := app.Deliveries(context.Background(), now.Add(-2*time.Hour))
	if err != nil || len(ds) != 2 {
		t.Fatalf("deliveries %v %v", ds, err)
	}
	if err := app.Redeliver(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	// A page limit of 1 cuts the read; the cursor continues it.
	r, err := app.ReadDeliveries(context.Background(), "", now.Add(-2*time.Hour), 1)
	if err != nil || len(r.Deliveries) != 1 || r.Next != "p2" || r.Pages != 1 {
		t.Fatalf("cut read %+v %v, want 1 delivery and the cursor p2", r, err)
	}
	r, err = app.ReadDeliveries(context.Background(), r.Next, now.Add(-2*time.Hour), 1)
	if err != nil || len(r.Deliveries) != 1 || r.Deliveries[0].ID != 2 || r.Next != "" {
		t.Fatalf("continued read %+v %v, want delivery 2 and no cursor", r, err)
	}
}

func TestAppTokenSingleflightAndForget(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	var calls atomic.Int64
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"token":      "ghs_tok_" + string(rune('0'+n)),
			"expires_at": time.Now().Add(time.Hour),
		})
	}))
	defer srv.Close()

	app := &App{AppID: 7, Key: key, BaseURL: srv.URL}
	// Cancel one waiter while others stay: the shared fetch must finish.
	cctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	toks := make(chan string, 10)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := app.Token(cctx, 42)
		if err == nil {
			errs <- context.Canceled
		}
	}()
	<-started
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := app.Token(context.Background(), 42)
			if err != nil {
				errs <- err
				return
			}
			toks <- tok
		}()
	}
	// Wait briefly until waiters join, then cancel the first caller and release the server.
	for i := 0; i < 100; i++ {
		app.mu.Lock()
		n := 0
		if call := app.inflight[42]; call != nil {
			n = call.waiters
		}
		app.mu.Unlock()
		if n == 9 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	close(gate)
	wg.Wait()
	close(errs)
	close(toks)
	for err := range errs {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("access_tokens calls = %d, want 1", calls.Load())
	}
	got := 0
	for tok := range toks {
		if tok != "ghs_tok_1" {
			t.Errorf("got token %q, want ghs_tok_1", tok)
		}
		got++
	}
	if got != 8 {
		t.Fatalf("got %d tokens, want 8", got)
	}

	// A stale 401 forget for an older token must not evict ghs_tok_1.
	app.forget(42, "ghs_old")
	tok, err := app.Token(context.Background(), 42)
	if err != nil || tok != "ghs_tok_1" || calls.Load() != 1 {
		t.Fatalf("after stale forget: tok=%q err=%v calls=%d", tok, err, calls.Load())
	}
	// A matching forget evicts ghs_tok_1 and fetches ghs_tok_2.
	app.forget(42, "ghs_tok_1")
	tok, err = app.Token(context.Background(), 42)
	if err != nil || tok != "ghs_tok_2" || calls.Load() != 2 {
		t.Fatalf("after matching forget: tok=%q err=%v calls=%d", tok, err, calls.Load())
	}
}

func TestRedeliverPings(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	now := time.Now().UTC()
	var posts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/app/hook/deliveries":
			json.NewEncoder(w).Encode([]map[string]any{
				// The failed ping of the new App: send it again.
				{"id": 1, "guid": "p", "event": "ping", "status_code": 401, "delivered_at": now},
				// A failed job webhook: the App janitor sends it, not this call.
				{"id": 2, "guid": "j", "event": "workflow_job", "status_code": 401, "delivered_at": now},
				// A ping that passed.
				{"id": 3, "guid": "q", "event": "ping", "status_code": 200, "delivered_at": now},
			})
		case r.Method == "POST":
			posts = append(posts, r.URL.Path)
			w.WriteHeader(202)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	defer srv.Close()
	app := &App{AppID: 1, Key: key, BaseURL: srv.URL}
	n, err := app.RedeliverPings(context.Background(), now.Add(-10*time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("n %d err %v, want 1 redelivery", n, err)
	}
	if !slices.Equal(posts, []string{"/app/hook/deliveries/1/attempts"}) {
		t.Errorf("posts %v", posts)
	}
}
