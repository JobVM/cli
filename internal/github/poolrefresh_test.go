// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/reqwork"
)

// longApp is a GitHub with an App that has many installations: org-1 has the
// ID 1, and so on. Each page of the list takes the time slow.
type longApp struct {
	srv *httptest.Server

	mu     sync.Mutex
	total  int
	slow   time.Duration
	broken int // the page that gives HTTP 502; 0: none
	pages  map[int]int
	used   []string // the installation of each token
}

func newLongApp(t *testing.T, total int, slow time.Duration) (*longApp, *Pool) {
	g := &longApp{total: total, slow: slow, pages: map[int]int{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		total, slow, broken := g.total, g.slow, g.broken
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if r.URL.Path == "/app/installations" {
			g.pages[page]++
		} else if r.Method == http.MethodPost {
			g.used = append(g.used, strings.Split(r.URL.Path, "/")[3])
		}
		g.mu.Unlock()
		switch {
		case r.URL.Path == "/app/installations" && page == broken:
			w.WriteHeader(http.StatusBadGateway)
		case r.URL.Path == "/app/installations":
			time.Sleep(slow)
			l := []map[string]any{}
			for i := (page-1)*100 + 1; i <= min(page*100, total); i++ {
				l = append(l, map[string]any{"id": i, "account": map[string]any{"login": fmt.Sprint("org-", i)}})
			}
			_ = json.NewEncoder(w).Encode(l)
		case r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs", "expires_at": time.Now().Add(time.Hour)})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"runners": []any{}})
		}
	}))
	t.Cleanup(g.srv.Close)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	return g, NewPool(Credential{Name: "jobvm-1", App: &App{AppID: 1, Key: key, BaseURL: g.srv.URL}})
}

func (g *longApp) set(f func()) { g.mu.Lock(); defer g.mu.Unlock(); f() }

// reads returns the number of reads of the list, and an error when a page has
// another number of calls than the first page.
func (g *longApp) reads(pages int) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for p := 1; p <= pages; p++ {
		if g.pages[p] != g.pages[1] {
			return g.pages[1], fmt.Errorf("page %d: %d calls, page 1: %d", p, g.pages[p], g.pages[1])
		}
	}
	return g.pages[1], nil
}

// TestPoolLongListShortCallers: the callers have less time than the read of
// the list. The read goes on, one time for all, and the list is then known.
func TestPoolLongListShortCallers(t *testing.T) {
	g, p := newLongApp(t, 2950, 20*time.Millisecond) // 30 pages: 600 ms or more
	c := &Client{BaseURL: g.srv.URL, Tokens: p}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, err := c.FindRunner(ctx, Target{Owner: "org-2950"}, "x")
			if !errors.Is(err, ErrNoCredential) || time.Since(start) > 400*time.Millisecond {
				t.Errorf("error %v after %s; want ErrNoCredential in the time of the caller", err, time.Since(start))
			}
		})
	}
	wg.Wait()
	if _, err := c.FindRunner(context.Background(), Target{Owner: "org-2950"}, "x"); err != nil {
		t.Errorf("a caller with time: %v", err)
	}
	if n, err := g.reads(30); n != 1 || err != nil {
		t.Errorf("%d reads of the list, %v; want one", n, err)
	}
}

// TestPoolShortCallerKeepsTime: a caller that knows the installation has time
// for its call while the list is read. A known list that is old gives no wait.
func TestPoolShortCallerKeepsTime(t *testing.T) {
	g, p := newLongApp(t, 2950, 50*time.Millisecond)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p.Load([]Credential{p.creds[0].Credential, {Name: "jobvm-2", App: &App{AppID: 2, Key: key, BaseURL: g.srv.URL}}}) // a second App: the pool reads the lists
	c := &Client{BaseURL: g.srv.URL, Tokens: p}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := c.FindRunner(ctx, Target{Owner: "org-2950", InstallationID: 2950}, "x"); err != nil {
		t.Errorf("the webhook gave the installation: %v", err)
	}
	g.set(func() { g.slow = 0 })
	if err := p.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.set(func() { g.slow = 50 * time.Millisecond })
	p.InstallTTL = time.Nanosecond
	start := time.Now()
	if _, err := c.FindRunner(context.Background(), Target{Owner: "org-2950"}, "x"); err != nil || time.Since(start) > time.Second {
		t.Errorf("a known list that is old: %v after %s", err, time.Since(start))
	}
}

// TestPoolRefreshInRequest: a task handler ends after the read that it
// started, so the instance has CPU time for the read.
func TestPoolRefreshInRequest(t *testing.T) {
	g, p := newLongApp(t, 950, 20*time.Millisecond)
	ctx, wait := reqwork.With(context.Background())
	cctx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if err := p.refresh(cctx, false, time.Minute); !errors.Is(err, errInstallsRead) {
		t.Errorf("refresh: %v", err)
	}
	wait()
	if n, err := g.reads(10); n != 1 || err != nil || !p.TokenUsable("jobvm-1", "org-950", 950) || p.TokenUsable("jobvm-1", "org-950", 5) {
		t.Errorf("%d reads, %v; want the whole list", n, err)
	}
}

// TestPoolWebhookIDWins: the last list is only a part and does not have the
// owner. The installation of the webhook is newer than the known one.
func TestPoolWebhookIDWins(t *testing.T) {
	g, p := newLongApp(t, 950, 0)
	c := &Client{BaseURL: g.srv.URL, Tokens: p}
	ctx := context.Background()
	use := func(owner string, inst int64) string {
		t.Helper()
		if _, err := c.FindRunner(ctx, Target{Owner: owner, InstallationID: inst}, "x"); err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.used[len(g.used)-1]
	}
	if err := p.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := use("org-900", 5000); got != "900" {
		t.Errorf("a complete list: installation %s, want 900", got)
	}
	g.set(func() { g.broken = 3 }) // the list ends after 200 owners
	if err := p.Refresh(ctx); err == nil {
		t.Error("no error of the refresh")
	}
	if got := use("ORG-901", 5001); got != "5001" {
		t.Errorf("not in the part: installation %s, want the one of the webhook", got)
	}
	if got := use("org-902", 0); got != "902" {
		t.Errorf("no installation from the webhook: %s, want the known 902", got)
	}
	if got := use("org-150", 5002); got != "150" {
		t.Errorf("in the part: installation %s, want 150", got)
	}
}
