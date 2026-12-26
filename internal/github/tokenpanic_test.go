// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The token read has its own goroutine. A panic in it is the error of all
// callers that wait, and the next call reads the token again. The error
// does not have the panic value.
func TestTokenPanic(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		app := &App{AppID: 7, Key: key, BaseURL: "https://github.test", HTTP: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				time.Sleep(time.Second)
				panic("value-of-a-panic")
			}
			return &http.Response{StatusCode: 201, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"token":"t2","expires_at":"2126-01-01T00:00:00Z"}`))}, nil
		})}}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		errs := make(chan error, 3)
		for range 3 {
			go func() {
				tok, err := app.Token(ctx, 5)
				if tok != "" {
					t.Error("a token after the panic")
				}
				errs <- err
			}()
		}
		for range 3 {
			if err := <-errs; err == nil || ctx.Err() != nil || strings.Contains(err.Error(), "value-of-a-panic") {
				t.Errorf("error %v; want the panic as an error with no value", err)
			}
		}
		if calls.Load() != 1 {
			t.Errorf("%d calls, want 1", calls.Load())
		}
		if tok, err := app.Token(ctx, 5); err != nil || tok != "t2" {
			t.Errorf("the next call: %q, %v", tok, err)
		}
	})
}
