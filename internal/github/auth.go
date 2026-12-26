// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/reqwork"
)

// TokenSource gives a token for the GitHub REST API.
// The installation ID is 0 for a static personal token.
type TokenSource interface {
	Token(ctx context.Context, installationID int64) (string, error)
}

// StaticToken is a personal access token. Use it only for development.
type StaticToken string

// Token returns the static token.
func (t StaticToken) Token(context.Context, int64) (string, error) {
	if t == "" {
		return "", errors.New("github: empty token")
	}
	return string(t), nil
}

// App gives installation tokens for a GitHub App.
type App struct {
	AppID   int64
	Key     *rsa.PrivateKey
	BaseURL string // https://api.github.com when empty
	HTTP    *http.Client
	Now     func() time.Time

	mu       sync.Mutex
	cache    map[int64]cachedToken
	inflight map[int64]*tokenCall
	// observe gets the result of each call that the App makes with its JWT.
	// The credential pool sets it.
	observe observeFunc
}

type cachedToken struct {
	token   string
	expires time.Time
	perms   map[string]string // the permissions of the token (= of the installation)
}

type tokenCall struct {
	done    chan struct{}
	token   string
	err     error
	waiters int
	cancel  context.CancelFunc
}

// ParsePrivateKey reads a PEM RSA key (PKCS#1 or PKCS#8), as GitHub gives it.
func ParsePrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("github: private key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("github: parse private key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("github: private key is not RSA")
	}
	return rk, nil
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// JWT returns a signed app JWT (RS256), valid for 9 minutes.
func (a *App) JWT() (string, error) {
	now := a.now()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(), // GitHub recommends 60 s back for clock drift
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": strconv.FormatInt(a.AppID, 10),
	})
	payload := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(payload))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// Token returns an installation token. It keeps the token until 5 minutes before expiry.
// Concurrent misses for the same installation share one token request.
func (a *App) Token(ctx context.Context, installationID int64) (string, error) {
	if installationID == 0 {
		return "", errors.New("github: app auth needs an installation id")
	}
	a.mu.Lock()
	if c, ok := a.cache[installationID]; ok && a.now().Before(c.expires.Add(-5*time.Minute)) {
		a.mu.Unlock()
		return c.token, nil
	}
	if err := ctx.Err(); err != nil {
		a.mu.Unlock()
		return "", err
	}
	call := a.inflight[installationID]
	if call == nil {
		if a.inflight == nil {
			a.inflight = map[int64]*tokenCall{}
		}
		fctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		call = &tokenCall{done: make(chan struct{}), waiters: 1, cancel: cancel}
		a.inflight[installationID] = call
		go a.fetchToken(fctx, installationID, call)
	} else {
		call.waiters++
	}
	a.mu.Unlock()

	select {
	case <-call.done:
		return call.token, call.err
	case <-ctx.Done():
		a.mu.Lock()
		call.waiters--
		if call.waiters == 0 {
			if a.inflight[installationID] == call {
				delete(a.inflight, installationID)
			}
			call.cancel()
		}
		a.mu.Unlock()
		return "", ctx.Err()
	}
}

func (a *App) fetchToken(ctx context.Context, installationID int64, call *tokenCall) {
	defer func() {
		call.cancel()
		a.mu.Lock()
		if a.inflight[installationID] == call {
			delete(a.inflight, installationID)
		}
		a.mu.Unlock()
		close(call.done)
	}()
	// A panic is the error of all callers that wait. Without the catch, it
	// stops the controller.
	var token string
	err := reqwork.Catch("the read of a GitHub token", func() (err error) {
		token, err = a.readToken(ctx, installationID)
		return err
	})
	call.token, call.err = token, err
}

// readToken makes the token call and puts the answer in the cache.
func (a *App) readToken(ctx context.Context, installationID int64) (string, error) {
	jwt, err := a.JWT()
	if err != nil {
		return "", err
	}
	c := a.jwtClient(jwt)
	var out struct {
		Token       string            `json:"token"`
		ExpiresAt   time.Time         `json:"expires_at"`
		Permissions map[string]string `json:"permissions"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installationID)
	if err := c.do(ctx, 0, http.MethodPost, path, nil, &out); err != nil {
		return "", err
	}
	a.mu.Lock()
	if a.cache == nil {
		a.cache = map[int64]cachedToken{}
	}
	a.cache[installationID] = cachedToken{out.Token, out.ExpiresAt, out.Permissions}
	a.mu.Unlock()
	return out.Token, nil
}

// ErrPermissionsUnknown tells that the credential has no installation
// permissions to read (a token, or no credential yet).
var ErrPermissionsUnknown = errors.New("github: the installation permissions are not known")

// Permissions returns the permissions of an installation, for example
// {"checks": "write"}. They come from the installation token answer, so
// they are the permissions that the calls of the controller have. A
// permission that an owner accepts shows here with the next token (at
// most 1 h later). The caller gets a copy.
func (a *App) Permissions(ctx context.Context, installationID int64) (map[string]string, error) {
	if _, err := a.Token(ctx, installationID); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]string{}
	for k, v := range a.cache[installationID].perms {
		out[k] = v
	}
	return out, nil
}

// InstallationPermissions returns the permissions of an installation of
// the App behind the client. For a credential pool it uses the App that
// owns the installation, else the primary App. A token credential gives
// ErrPermissionsUnknown.
func (c *Client) InstallationPermissions(ctx context.Context, installationID int64) (map[string]string, error) {
	var a *App
	switch t := c.Tokens.(type) {
	case *App:
		a = t
	case *Pool:
		a = t.appFor(installationID)
	case *Swappable:
		switch s := t.Source().(type) {
		case *App:
			a = s
		case *Pool:
			a = s.appFor(installationID)
		}
	}
	if a == nil {
		return nil, ErrPermissionsUnknown
	}
	return a.Permissions(ctx, installationID)
}

// forget removes a cached installation token (after a 401 answer). When
// tok is not empty, it removes the entry only when the cache still holds
// that token, so a late 401 does not remove a newer token.
func (a *App) forget(installationID int64, tok string) {
	a.mu.Lock()
	if c, ok := a.cache[installationID]; ok && (tok == "" || c.token == tok) {
		delete(a.cache, installationID)
	}
	a.mu.Unlock()
}

// jwtClient returns a client that authenticates with the App JWT.
func (a *App) jwtClient(jwt string) *Client {
	a.mu.Lock()
	obs := a.observe
	a.mu.Unlock()
	return &Client{BaseURL: a.BaseURL, HTTP: a.HTTP, Tokens: StaticToken(jwt), Now: a.Now, observe: obs, jwtApp: a.AppID}
}

// Swappable is a TokenSource that the setup flow can replace at run time.
type Swappable struct {
	mu  sync.RWMutex
	src TokenSource
}

// Set replaces the token source.
func (s *Swappable) Set(src TokenSource) {
	s.mu.Lock()
	s.src = src
	s.mu.Unlock()
}

// Ready tells if a token source is set.
func (s *Swappable) Ready() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.src != nil
}

// Token implements TokenSource.
func (s *Swappable) Token(ctx context.Context, inst int64) (string, error) {
	s.mu.RLock()
	src := s.src
	s.mu.RUnlock()
	if src == nil {
		return "", errors.New("github: no credentials; finish the setup at /setup")
	}
	return src.Token(ctx, inst)
}

// App returns the GitHub App when the current source is one. For a
// credential pool it returns the primary App (the App with the webhook).
func (s *Swappable) App() *App {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if p, ok := s.src.(*Pool); ok {
		return p.App()
	}
	a, _ := s.src.(*App)
	return a
}

// Source returns the current token source (nil before the setup).
func (s *Swappable) Source() TokenSource {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.src
}
