// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlabtest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/provider"
)

// RunnerRace is the race test of the runner lock on a state store st:
// two controller instances (two gitlab.Forge values, each with its own
// key mutex and client) call RunnerCredential at the same time, four
// calls each, for one tag set. They share one fake GitLab, one token
// store in a fake Secret Manager and st. The test checks that GitLab got
// one runner create and no token reset, and that each call got the token
// of that runner. The internal/gitlab tests run it on a MemState, the GCP
// tests on GCSState with a fake GCS.
func RunnerRace(t *testing.T, st provider.StateStore) {
	t.Helper()
	// Each GitLab answer takes some time: the second instance asks while
	// the first one still makes the runner.
	runnerRace(t, st, 20*time.Millisecond, 0)
}

// RunnerRaceSlowHolder is RunnerRace with a holder that is slower than
// the lock TTL: each GitLab answer takes 180 ms, and the TTL is 300 ms.
// The work of the holder (the runner list, the group read and the
// create) takes about 540 ms. The holder renews the lock (each 100 ms),
// so the other instance does not take it (security review 2026-11-28,
// finding 3). Without the renewal, the other instance takes the lock
// after 300 ms and resets the token, or makes a second runner.
//
// A renewal can be 200 ms late. With a TTL of 100 ms, a loaded host
// (go test -race ./... with all packages) lost the lock once in 3 runs.
func RunnerRaceSlowHolder(t *testing.T, st provider.StateStore) {
	t.Helper()
	runnerRace(t, st, 180*time.Millisecond, 300*time.Millisecond)
}

func runnerRace(t *testing.T, st provider.StateStore, delay, ttl time.Duration) {
	t.Helper()
	fake := New()
	defer fake.Close()
	fake.Groups["acme"] = 9
	fake.Delay = delay
	sec := NewSecrets()
	var forges []*gitlab.Forge
	for range 2 {
		forges = append(forges, &gitlab.Forge{
			Client: &gitlab.Client{BaseURL: fake.URL()},
			Tokens: &gitlab.SecretTokens{Store: sec, Prefix: "jobvm_gitlab-runner-"},
			Lock:   &gitlab.StateLock{State: st, Prefix: "items/gitlab-lock/production/", Poll: 5 * time.Millisecond, TTL: ttl},
		})
	}
	req := provider.CredentialRequest{Target: provider.ForgeTarget{Owner: "acme"},
		Name: gitlab.RunnerName("jobvm", "jobvm/cpu=2"), Labels: []string{"jobvm/cpu=2"}}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var tokens []string
	var errs []error
	start := make(chan struct{})
	for _, f := range forges {
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				c, err := f.RunnerCredential(context.Background(), req)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					errs = append(errs, err)
					return
				}
				tokens = append(tokens, c.Secret)
			}()
		}
	}
	close(start)
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("errors: %v", errs)
	}
	if n := fake.Count("POST /user/runners"); n != 1 {
		t.Errorf("runner creates: %d, want 1", n)
	}
	if n := fake.Count("POST /runners/:id/reset_authentication_token"); n != 0 {
		t.Errorf("token resets: %d, want 0", n)
	}
	r := fake.Runner(req.Name)
	if r == nil {
		t.Fatal("no runner")
	}
	if len(tokens) != 8 {
		t.Errorf("%d tokens, want 8", len(tokens))
	}
	for _, tok := range tokens {
		if tok != r.Token {
			t.Error("a call got a token that is not the token of the runner")
		}
	}
	if names := sec.Names(); len(names) != 1 {
		t.Errorf("%d token secrets, want 1", len(names))
	}
}
