// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

// Forge adapts the GitLab client to the neutral forge port
// (provider.Forge). A GitLab credential has the scope "labelset": one
// runner authentication token (glrt-) serves all jobs of one tag set, on
// many VMs (design section 5). Each VM gets its own system ID from the
// runner, so the token is not bound to one machine.
//
// The runner of a tag set has the JobVM runner name as its description.
// RunnerCredential returns the stored token of that runner. With no
// stored token, it makes the runner, or resets the token of a runner that
// exists. Cleanup deletes the runner of that name and its stored token.
// The name of a VM is not the name of a tag set runner, so the cleanup of
// a VM finds no runner and deletes nothing (design section 9, Janitor).
//
// The token store key of a runner is its name and its target (StoreKey):
// one tag set can have a runner in each group and in each project outside
// the groups. With Lock, the steps that make or reset a runner hold a lock
// across the controller instances (lock.go). The holder checks the lock
// (Lease.Check, the fencing token) before each GitLab write and before
// the token store write. In one process, a mutex for each store key
// keeps one create or reset of a runner at a time; the calls for other
// runners do not wait (security review 2026-11-28, finding 6).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/provider"
)

// The metadata keys of the GitLab agent block (phase 3 of the design).
//
// MetaRunnerToken is the key of the runner token in the releases before
// the one-time fetch (TM-1 of the threat model). The
// controller does not write it any more, and VMMetadata removes it from
// the base metadata. The agent fetches the token from the controller
// with MetaTokenFetch and MetaTokenURL (vm.go).
const (
	MetaRunnerToken = "jobvm-runner-token"
	MetaForgeURL    = "jobvm-forge-url"
	MetaForge       = "jobvm-forge"
)

// TokenStore keeps the runner authentication token of each tag set
// runner. GitLab shows a token once, so JobVM must store it. MemTokens is
// for tests and one process; SecretTokens (tokens.go) is the store in
// Secret Manager. The key is a StoreKey.
type TokenStore interface {
	// Get returns the runner ID and the token of a store key. ok is false
	// when the store has none.
	Get(ctx context.Context, key string) (runnerID int64, token string, ok bool, err error)
	Put(ctx context.Context, key string, runnerID int64, token string) error
	Delete(ctx context.Context, key string) error
}

// MemTokens is a TokenStore in memory (tests, one process).
type MemTokens struct {
	mu sync.Mutex
	m  map[string]memToken
}

type memToken struct {
	id    int64
	token string
}

// Get implements TokenStore.
func (s *MemTokens) Get(_ context.Context, name string) (int64, string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.m[name]
	return t.id, t.token, ok, nil
}

// Put implements TokenStore.
func (s *MemTokens) Put(_ context.Context, name string, id int64, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]memToken{}
	}
	s.m[name] = memToken{id, token}
	return nil
}

// Delete implements TokenStore.
func (s *MemTokens) Delete(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, name)
	return nil
}

// Forge implements provider.Forge for GitLab.
type Forge struct {
	Client *Client
	// Tokens keeps the runner tokens. Nil: a MemTokens of this Forge.
	Tokens TokenStore
	// Lock is the runner lock across the controller instances. Nil: no
	// lock (one controller process).
	Lock Locker
	// Unprotected makes new runners with access_level not_protected
	// (Terraform gitlab.unprotected_runners). Default: ref_protected, and
	// a runner that exists gets it too (protect).
	Unprotected bool
	// Now is the clock of the signature check. Nil: time.Now.
	Now func() time.Time
	// Tolerance is the replay window of the signature check. 0:
	// DefaultTolerance.
	Tolerance time.Duration
	// Index keeps the store keys of the token writes (index.go). The
	// runner janitor and the token rotation read it. Nil: no index. An
	// index error does not stop a token write; the janitor then does not
	// see that key.
	Index TokenIndex

	// Earlier returns the earlier name of the runner of a RunnerCredential
	// request, or "" (Config.EarlierRunnerOf; review 2026-11-28
	// afternoon, finding 9). Nil: no earlier name.
	Earlier func(name string, tags []string) string

	protMu    sync.Mutex
	protected map[int64]bool // the runners that protect checked

	keys keyLocks // one runner create or reset at a time for each store key
	mem  MemTokens
}

// keyLocks is a mutex for each key. A key with no holder and no waiter
// has no entry, so the map does not grow with old keys.
type keyLocks struct {
	mu sync.Mutex
	m  map[string]*keyLock
}

type keyLock struct {
	ch chan struct{} // one slot: the holder
	n  int           // the holder and the waiters
}

// lock waits for the mutex of key, or for the end of ctx.
func (k *keyLocks) lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*keyLock{}
	}
	e := k.m[key]
	if e == nil {
		e = &keyLock{ch: make(chan struct{}, 1)}
		k.m[key] = e
	}
	e.n++
	k.mu.Unlock()
	leave := func() {
		k.mu.Lock()
		if e.n--; e.n == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
	select {
	case e.ch <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
	return func() {
		<-e.ch
		leave()
	}, nil
}

// size returns the number of keys with a holder or a waiter (tests).
func (k *keyLocks) size() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.m)
}

var _ provider.Forge = (*Forge)(nil)

func (f *Forge) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *Forge) tokens() TokenStore {
	if f.Tokens != nil {
		return f.Tokens
	}
	return &f.mem
}

// SplitPath splits a project path into the namespace and the project
// name: "group/sub/name" gives "group/sub" and "name".
func SplitPath(p string) (owner, repo string) {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return "", p
	}
	return p[:i], p[i+1:]
}

// ParseWebhook implements provider.DemandSource for the Job Hook. The
// event has no labels: the Job Hook has no tags of the job. Read them
// with Client.Job (tag_list).
func (f *Forge) ParseWebhook(h http.Header, body, secret []byte) (*provider.JobEvent, error) {
	if !VerifySignature(secret, h, body, f.now(), f.Tolerance) {
		return nil, provider.ErrBadSignature
	}
	if e := h.Get(HeaderEvent); e != EventJob {
		return nil, fmt.Errorf("%w: %s", provider.ErrNotJobEvent, e)
	}
	j, err := ParseJobHook(body)
	if err != nil {
		return nil, fmt.Errorf("gitlab: webhook json: %w", err)
	}
	if j.ObjectKind != "build" || j.BuildID == 0 {
		return nil, fmt.Errorf("%w: object_kind %s", provider.ErrNotJobEvent, j.ObjectKind)
	}
	owner, repo := SplitPath(j.Path())
	ev := &provider.JobEvent{
		Action: Action(j.BuildStatus), JobID: j.BuildID, RunID: j.PipelineID, RunAttempt: j.RetriesCount + 1,
		Owner: owner, Repo: repo, ProjectID: j.ProjectID, Workflow: j.BuildStage, Conclusion: j.BuildStatus,
		Created: parseTime(j.CreatedAt), Started: parseTime(j.StartedAt), Completed: parseTime(j.FinishedAt),
	}
	if j.Project.WebURL != "" {
		ev.URL = fmt.Sprintf("%s/-/jobs/%d", strings.TrimRight(j.Project.WebURL, "/"), j.BuildID)
	}
	if j.Runner != nil {
		ev.RunnerName = j.Runner.Description
	}
	return ev, nil
}

// runnerTarget returns the runner type and the path of a target: a
// project runner for Owner/Repo, a group runner for Owner alone.
func runnerTarget(t provider.ForgeTarget) (RunnerType, string, error) {
	switch {
	case t.Owner == "":
		return "", "", errors.New("gitlab: the target has no group or project")
	case t.Repo == "":
		return GroupRunner, t.Owner, nil
	}
	return ProjectRunner, t.Owner + "/" + t.Repo, nil
}

// find returns the runner IDs with this description in the target.
func (f *Forge) find(ctx context.Context, typ RunnerType, ref, name string) ([]int64, error) {
	list, err := f.Client.Runners(ctx, typ, ref)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, r := range list {
		if r.Description == name {
			ids = append(ids, r.ID)
		}
	}
	return ids, nil
}

// The results of EnsureRunner.
const (
	// RunnerOK: the runner exists and its token is in the store.
	RunnerOK = "ok"
	// RunnerCreated: a new runner; its token is in the store.
	RunnerCreated = "created"
	// RunnerReset: the runner existed with no stored token; a new token
	// is in the store. The VMs with the old token stop to get jobs.
	RunnerReset = "reset"
)

// RunnerCredential implements provider.Forge. r.Name is the runner name
// of the tag set; r.Labels are its tags. r.JobID is not used (scope
// labelset). A stored token is used with no GitLab call.
//
// With Earlier, the launch asks for the current runner name. While the
// current runner has no stored token, a stored token of the earlier name
// is used: the runner of an earlier release keeps its jobs until jobvm
// setup gitlab makes the current runner. This fallback is for one
// release.
func (f *Forge) RunnerCredential(ctx context.Context, r provider.CredentialRequest) (*provider.RunnerCredential, error) {
	if f.Earlier != nil {
		if c := f.earlierCredential(ctx, r, f.Earlier(r.Name, r.Labels)); c != nil {
			if err := f.protect(ctx, c.RunnerID); err != nil {
				return nil, err
			}
			return c, nil
		}
	}
	c, _, err := f.ensure(ctx, r, modeGet)
	if err != nil {
		return nil, err
	}
	if err := f.protect(ctx, c.RunnerID); err != nil {
		return nil, err
	}
	return c, nil
}

// protect makes sure that the runner id is protected, unless Unprotected
// is on. A runner from a time with Unprotected on stays not_protected in
// GitLab, and it takes the jobs of fork merge requests. protect reads each
// runner once in a process. An error gives no credential (fail closed). A
// runner that GitLab does not have takes no job: no error.
func (f *Forge) protect(ctx context.Context, id int64) error {
	if f.Unprotected {
		return nil
	}
	f.protMu.Lock()
	ok := f.protected[id]
	f.protMu.Unlock()
	if ok {
		return nil
	}
	d, err := f.Client.Runner(ctx, id)
	if IsNotFound(err) {
		return nil
	}
	if err == nil && d.AccessLevel != accessProtected {
		err = f.Client.ProtectRunner(ctx, id)
	}
	if err != nil {
		return fmt.Errorf("gitlab: the protection of runner %d is not known: %w", id, err)
	}
	f.setProtected(id)
	return nil
}

func (f *Forge) setProtected(id int64) {
	f.protMu.Lock()
	defer f.protMu.Unlock()
	if f.protected == nil {
		f.protected = map[int64]bool{}
	}
	f.protected[id] = true
}

// earlierCredential returns the stored credential of the earlier runner
// name when the current name of r has no stored token; nil otherwise. A
// store error gives nil: ensure then reads the store again.
func (f *Forge) earlierCredential(ctx context.Context, r provider.CredentialRequest, earlier string) *provider.RunnerCredential {
	if earlier == "" || earlier == r.Name {
		return nil
	}
	typ, ref, err := runnerTarget(r.Target)
	if err != nil {
		return nil
	}
	st := f.tokens()
	if _, tok, ok, err := st.Get(ctx, StoreKey(r.Name, typ, ref)); err != nil || (ok && tok != "") {
		return nil
	}
	id, tok, ok, err := st.Get(ctx, StoreKey(earlier, typ, ref))
	if err != nil || !ok || tok == "" {
		return nil
	}
	return &provider.RunnerCredential{Scope: provider.ScopeLabelSet, RunnerID: id, Name: earlier, Secret: tok}
}

// The modes of ensure.
const (
	modeGet    = iota // RunnerCredential: a stored token needs no GitLab call
	modeVerify        // EnsureRunner: check that GitLab has the runner of the stored token
	modeRotate        // RotateToken: always a new token
)

// EnsureRunner makes sure that the runner of r exists in GitLab and that
// its token is in the store (jobvm setup gitlab). It returns RunnerOK,
// RunnerCreated or RunnerReset. A stored token of a runner that GitLab
// does not have any more is replaced.
func (f *Forge) EnsureRunner(ctx context.Context, r provider.CredentialRequest) (string, error) {
	return f.ensureProtected(ctx, r, modeVerify)
}

// RotateToken gives the runner of r a new token (POST
// /runners/:id/reset_authentication_token) and stores it, with the lock
// and the fencing of the token store (jobvm setup gitlab --rotate and the
// rotation schedule). With no runner in GitLab, it makes the runner. It
// returns RunnerReset or RunnerCreated.
//
// GitLab replaces the token at once
// (app/services/ci/runners/reset_authentication_token_service.rb at
// v19.7.0-ee). A VM keeps the token that it got at the launch until it
// ends. A runner that waits for a job with the old token gets 403 and no
// job. After one 403, gitlab-runner sleeps 5 minutes before it looks at
// its wait time again (commands/single.go at v19.5.3), so the VM powers
// off up to 5 minutes late. A job that runs goes on: GitLab checks the
// job token, not the runner token, for the job updates and the job log
// (lib/api/ci/helpers/runner.rb, authenticate_job!).
func (f *Forge) RotateToken(ctx context.Context, r provider.CredentialRequest) (string, error) {
	return f.ensureProtected(ctx, r, modeRotate)
}

// ensureProtected is ensure and protect. After an error of protect, the
// token store already has the new token.
func (f *Forge) ensureProtected(ctx context.Context, r provider.CredentialRequest, mode int) (string, error) {
	c, act, err := f.ensure(ctx, r, mode)
	if err != nil {
		return "", err
	}
	return act, f.protect(ctx, c.RunnerID)
}

// indexPut records a token write in the index (best effort).
func (f *Forge) indexPut(ctx context.Context, key string) {
	if f.Index != nil {
		_ = f.Index.Put(ctx, key, f.now())
	}
}

// indexRemove removes a key from the index (best effort).
func (f *Forge) indexRemove(ctx context.Context, key string) {
	if f.Index != nil {
		_ = f.Index.Remove(ctx, key)
	}
}

// noLease is the lease of a Forge with no Lock (one process: the key
// mutex is enough).
type noLease struct{}

func (noLease) Check(context.Context) error { return nil }
func (noLease) Unlock()                     {}

// lock takes the mutex of key in this process, then the lock of key
// across the controller instances.
func (f *Forge) lock(ctx context.Context, key string) (Lease, func(), error) {
	unkey, err := f.keys.lock(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if f.Lock == nil {
		return noLease{}, unkey, nil
	}
	l, err := f.Lock.Lock(ctx, key)
	if err != nil {
		unkey()
		return nil, nil, err
	}
	return l, func() { l.Unlock(); unkey() }, nil
}

// fenced returns an error when the lease is lost: the write must not run.
func fenced(ctx context.Context, l Lease, name, what string) error {
	if err := l.Check(ctx); err != nil {
		return fmt.Errorf("gitlab: runner %s: no %s: %w", name, what, err)
	}
	return nil
}

// ensure is RunnerCredential (modeGet), EnsureRunner (modeVerify) and
// RotateToken (modeRotate). The steps after a store miss hold the lock of the store key, and
// they read the store again: another instance can have made the runner
// while this one waited for the lock.
func (f *Forge) ensure(ctx context.Context, r provider.CredentialRequest, mode int) (*provider.RunnerCredential, string, error) {
	if r.Name == "" || len(r.Labels) == 0 {
		return nil, "", errors.New("gitlab: a runner credential needs a name and tags")
	}
	typ, ref, err := runnerTarget(r.Target)
	if err != nil {
		return nil, "", err
	}
	key := StoreKey(r.Name, typ, ref)
	cred := func(id int64, tok string) *provider.RunnerCredential {
		return &provider.RunnerCredential{Scope: provider.ScopeLabelSet, RunnerID: id, Name: r.Name, Secret: tok}
	}
	st := f.tokens()
	// The fast path: a stored token needs no lock.
	if mode == modeGet {
		if id, tok, ok, err := st.Get(ctx, key); err != nil {
			return nil, "", fmt.Errorf("gitlab: read the token of %s: %w", r.Name, err)
		} else if ok && tok != "" {
			return cred(id, tok), RunnerOK, nil
		}
	}
	lease, unlock, err := f.lock(ctx, key)
	if err != nil {
		return nil, "", fmt.Errorf("gitlab: runner %s: %w", r.Name, err)
	}
	defer unlock()
	id, tok, ok, err := st.Get(ctx, key)
	if err != nil {
		return nil, "", fmt.Errorf("gitlab: read the token of %s: %w", r.Name, err)
	}
	ok = ok && tok != ""
	if ok && mode == modeGet {
		return cred(id, tok), RunnerOK, nil // made by another instance
	}
	ids, err := f.find(ctx, typ, ref, r.Name)
	if err != nil {
		return nil, "", err
	}
	known := ok && slices.Contains(ids, id)
	if known && mode != modeRotate {
		return cred(id, tok), RunnerOK, nil
	}
	act := RunnerReset
	if len(ids) > 0 {
		// The runner exists, but its token is not in the store (or a
		// rotation): a new token. The VMs with the old token stop to get
		// jobs.
		if !known {
			id = ids[0]
		}
		if err := fenced(ctx, lease, r.Name, "token reset"); err != nil {
			return nil, "", err
		}
		if tok, err = f.Client.ResetRunnerToken(ctx, id); err != nil {
			return nil, "", err
		}
	} else {
		act = RunnerCreated
		spec := RunnerSpec{Type: typ, Description: r.Name, Tags: r.Labels, Unprotected: f.Unprotected}
		if typ == ProjectRunner {
			p, err := f.Client.Project(ctx, ref)
			if err != nil {
				return nil, "", err
			}
			spec.ProjectID = p.ID
		} else {
			g, err := f.Client.Group(ctx, ref)
			if err != nil {
				return nil, "", err
			}
			spec.GroupID = g.ID
		}
		if err := fenced(ctx, lease, r.Name, "runner create"); err != nil {
			return nil, "", err
		}
		nr, err := f.Client.CreateRunner(ctx, spec)
		if err != nil {
			return nil, "", err
		}
		id, tok = nr.ID, nr.Token
		if !f.Unprotected {
			f.setProtected(id) // CreateRunner made it with ref_protected
		}
	}
	// A late write of a lost lease must not replace the token of the new
	// holder.
	if err := fenced(ctx, lease, r.Name, "token store write"); err != nil {
		return nil, "", err
	}
	if err := st.Put(ctx, key, id, tok); err != nil {
		if ok {
			// The stored token is not valid any more (a reset). With no
			// stored token, the next credential call resets the token
			// again; a stored old token gives each VM a token that gets
			// no job. Best effort.
			_ = st.Delete(ctx, key)
		}
		return nil, "", fmt.Errorf("gitlab: store the token of %s: %w", r.Name, err)
	}
	f.indexPut(ctx, key)
	return cred(id, tok), act, nil
}

// AgentConfig implements provider.Forge: the GitLab agent block reads
// jobvm-forge and jobvm-forge-url (phase 3). The metadata has no token:
// the agent fetches the token once from the controller (the one-time
// fetch, VMMetadata). So a principal that can read the VM metadata does
// not get the token (TM-1 of the threat model).
func (f *Forge) AgentConfig(provider.RunnerCredential) map[string]string {
	return map[string]string{MetaForgeURL: f.Client.Web(), MetaForge: "gitlab"}
}

// Cleanup implements provider.Forge. It deletes the runners with this
// description and the stored token. A missing runner is not an error.
func (f *Forge) Cleanup(ctx context.Context, t provider.ForgeTarget, runnerName string) error {
	typ, ref, err := runnerTarget(t)
	if err != nil {
		return err
	}
	key := StoreKey(runnerName, typ, ref)
	lease, unlock, err := f.lock(ctx, key)
	if err != nil {
		return fmt.Errorf("gitlab: runner %s: %w", runnerName, err)
	}
	defer unlock()
	ids, err := f.find(ctx, typ, ref, runnerName)
	if IsNotFound(err) {
		if err := fenced(ctx, lease, runnerName, "token delete"); err != nil {
			return err
		}
		return f.deleteToken(ctx, key)
	}
	if err != nil {
		return err
	}
	if err := fenced(ctx, lease, runnerName, "runner delete"); err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		errs = append(errs, f.Client.DeleteRunner(ctx, id))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if err := fenced(ctx, lease, runnerName, "token delete"); err != nil {
		return err
	}
	return f.deleteToken(ctx, key)
}

// Runner implements provider.Forge. It returns the first runner of the
// target with this description, or nil. The GitLab runner list has no
// status and no busy flag: Status is empty and Busy is false.
func (f *Forge) Runner(ctx context.Context, t provider.ForgeTarget, name string) (*provider.RunnerInfo, error) {
	typ, ref, err := runnerTarget(t)
	if err != nil {
		return nil, err
	}
	list, err := f.Client.Runners(ctx, typ, ref)
	if err != nil {
		return nil, err
	}
	for _, r := range list {
		if r.Description == name {
			return &provider.RunnerInfo{ID: r.ID, Name: r.Description}, nil
		}
	}
	return nil, nil
}

// RemoveRunner implements provider.Forge. It deletes the runner with this
// ID. A missing runner is not an error. It keeps the stored token: use
// Cleanup to remove both.
func (f *Forge) RemoveRunner(ctx context.Context, _ provider.ForgeTarget, id int64) error {
	return f.Client.DeleteRunner(ctx, id)
}

// deleteToken deletes the stored token of key and its index entry.
func (f *Forge) deleteToken(ctx context.Context, key string) error {
	if err := f.tokens().Delete(ctx, key); err != nil {
		return err
	}
	f.indexRemove(ctx, key)
	return nil
}

// ErrNotPruned tells that a runner is not deleted: a check under the
// lock found that it changed after the plan.
var ErrNotPruned = errors.New("gitlab: the runner changed after the plan; not deleted")

// PruneRunner deletes the runner id (its name is runnerName, its place
// is t) and the stored token of that place, with the lock of the store
// key and the fencing (the runner janitor). check runs under the lock
// before the delete; an error of check stops the delete (ErrNotPruned
// for a runner that changed). Other runners of the same name are not
// touched.
func (f *Forge) PruneRunner(ctx context.Context, t provider.ForgeTarget, runnerName string, id int64, check func(context.Context) error) error {
	typ, ref, err := runnerTarget(t)
	if err != nil {
		return err
	}
	key := StoreKey(runnerName, typ, ref)
	lease, unlock, err := f.lock(ctx, key)
	if err != nil {
		return fmt.Errorf("gitlab: runner %s: %w", runnerName, err)
	}
	defer unlock()
	if check != nil {
		if err := check(ctx); err != nil {
			return err
		}
	}
	if err := fenced(ctx, lease, runnerName, "runner delete"); err != nil {
		return err
	}
	if err := f.Client.DeleteRunner(ctx, id); err != nil {
		return err
	}
	if err := fenced(ctx, lease, runnerName, "token delete"); err != nil {
		return err
	}
	return f.deleteToken(ctx, key)
}

// The results of DeleteStaleToken.
const (
	// TokenDeleted: GitLab has no runner of the name in the place; the
	// stored token is deleted.
	TokenDeleted = "deleted"
	// TokenRunnerBack: GitLab has the runner again; nothing is deleted.
	TokenRunnerBack = "runner_back"
)

// DeleteStaleToken deletes the stored token of the runner name in the
// target t when GitLab has no runner of that name there (the runner
// janitor). It holds the lock of the store key and reads the runner
// list again: another instance can have made the runner. A place that
// GitLab does not know (404) has no runner.
func (f *Forge) DeleteStaleToken(ctx context.Context, t provider.ForgeTarget, runnerName string) (string, error) {
	typ, ref, err := runnerTarget(t)
	if err != nil {
		return "", err
	}
	key := StoreKey(runnerName, typ, ref)
	lease, unlock, err := f.lock(ctx, key)
	if err != nil {
		return "", fmt.Errorf("gitlab: runner %s: %w", runnerName, err)
	}
	defer unlock()
	ids, err := f.find(ctx, typ, ref, runnerName)
	switch {
	case IsNotFound(err):
	case err != nil:
		return "", err
	case len(ids) > 0:
		return TokenRunnerBack, nil
	}
	if err := fenced(ctx, lease, runnerName, "token delete"); err != nil {
		return "", err
	}
	if err := f.deleteToken(ctx, key); err != nil {
		return "", err
	}
	return TokenDeleted, nil
}
