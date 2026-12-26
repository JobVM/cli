// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// The credential pool ("credentials" component kind). It holds several
// GitHub Apps (and, for development, tokens). For each call it picks a
// healthy credential that is installed on the owner of the call and that
// has the most rate-limit budget left. When GitHub answers with a rate
// limit, the pool marks that installation as exhausted until the reset time
// and tries the call one more time with the next credential.
//
// Runner registrations belong to the organization or the repository, not
// to the App that made them, so a runner that one App registered can be
// found and deleted with another App. See docs/github-apps.md.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/reqwork"
)

// Health is the state of a credential or of one installation.
type Health string

// The health values.
const (
	HealthOK        Health = "ok"        // usable
	HealthDegraded  Health = "degraded"  // usable; recent 5xx answers or network errors
	HealthExhausted Health = "exhausted" // rate limited until a time
	HealthBroken    Health = "broken"    // 401 (bad key or app id) or not installed
)

// Credential kinds.
const (
	KindApp   = "app"
	KindToken = "token"
)

// ErrNoCredential means that no credential of the pool is installed on the owner.
var ErrNoCredential = errors.New("github: no credential is installed on this owner")

// Credential is one GitHub identity: a GitHub App, or a token (development).
type Credential struct {
	Name  string      // unique in the pool, for example jobvm-1; set from the App ID when empty
	Slug  string      // the App slug, for links
	App   *App        // nil for a token
	Token StaticToken // used when App is nil
}

// Observer gets the pool events for metrics. *telemetry.Telemetry implements it.
type Observer interface {
	// GitHubRequest counts one HTTP call. Status is 0 for a network error.
	GitHubRequest(ctx context.Context, credential, method, path string, status int)
	// GitHubRateLimit records the remaining budget of one bucket:
	// one resource and one sequence (SequenceRead, SequenceWrite) of one
	// credential and installation.
	GitHubRateLimit(ctx context.Context, credential, owner string, installation int64, resource, sequence string, remaining int64)
	// GitHubCredentialHealth records the health of a credential.
	GitHubCredentialHealth(ctx context.Context, credential string, health string)
}

// Call is one HTTP call in the history of a credential.
type Call struct {
	At           time.Time `json:"at"`
	Method       string    `json:"method"`
	Path         string    `json:"path"`
	Installation int64     `json:"installation,omitempty"` // 0: App JWT or token
	Status       int       `json:"status"`                 // 0: network error
	Error        string    `json:"error,omitempty"`
}

type instState struct {
	owner  string
	seqs   map[string]*Sequences // resource -> the read and the write sequence
	until  time.Time             // rate limited until this time
	reason string
	gone   bool // 404: the App is not installed any more
}

type credState struct {
	Credential
	primary     bool
	installs    map[string]int64 // lower-case owner login -> installation ID
	checked     time.Time        // last installation list
	older       map[string]bool  // the owners of installs that the last list, a part, did not have
	refreshing  *installRead     // nil: no read of the list runs
	listErr     string
	inst        map[int64]*instState // 0: the App JWT, or the token
	brokenUntil time.Time
	broken      string
	calls       []Call
	requests    int64
}

// Pool is a set of credentials. It implements TokenSource, and Client.do
// uses it to pick a credential per call. The zero value is not usable;
// use NewPool.
type Pool struct {
	Observer    Observer         // optional
	Now         func() time.Time // time.Now when nil
	InstallTTL  time.Duration    // how long an installation list is good; 10 min when 0
	BrokenRetry time.Duration    // a broken credential gets a new try after this; 5 min when 0
	History     int              // calls kept per credential; 20 when 0

	mu    sync.Mutex
	creds []*credState
}

// NewPool makes a pool with the credentials. The first App is the primary
// App: it has the webhook, and Pool.App returns it.
func NewPool(creds ...Credential) *Pool {
	p := &Pool{}
	p.Load(creds)
	return p
}

func (p *Pool) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Load replaces the credentials. A credential with the same name and the
// same identity keeps its state (rate limits, history). The setup flow
// calls it when it adds an App, so no restart is necessary.
func (p *Pool) Load(creds []Credential) {
	p.mu.Lock()
	defer p.mu.Unlock()
	old := map[string]*credState{}
	for _, cs := range p.creds {
		old[cs.Name] = cs
	}
	var next []*credState
	primary := false
	for _, c := range creds {
		if c.Name == "" {
			if c.App != nil {
				c.Name = "app-" + strconv.FormatInt(c.App.AppID, 10)
			} else {
				c.Name = "token"
			}
		}
		cs := old[c.Name]
		if cs == nil || !sameIdentity(cs.Credential, c) {
			cs = &credState{installs: map[string]int64{}, inst: map[int64]*instState{}}
		}
		delete(old, c.Name)
		cs.Credential = c
		cs.primary = false
		if c.App != nil && !primary {
			cs.primary, primary = true, true
		}
		if c.App != nil {
			c.App.mu.Lock()
			c.App.observe = p.observer(cs)
			c.App.mu.Unlock()
		}
		next = append(next, cs)
	}
	if !primary && len(next) > 0 {
		next[0].primary = true
	}
	p.creds = next
}

func sameIdentity(a, b Credential) bool {
	if a.App != nil && b.App != nil {
		return a.App.AppID == b.App.AppID
	}
	return a.App == nil && b.App == nil && a.Token == b.Token
}

// Ready tells if the pool has a credential.
func (p *Pool) Ready() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.creds) > 0
}

// App returns the primary App (the App that gets the webhooks), or nil.
func (p *Pool) App() *App {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, cs := range p.creds {
		if cs.primary {
			return cs.App
		}
	}
	return nil
}

// Token implements TokenSource. It uses the credential that owns the
// installation, else the primary credential. It does no selection and no
// retry; Client calls use the pool directly.
func (p *Pool) Token(ctx context.Context, inst int64) (string, error) {
	p.mu.Lock()
	var use *credState
	for _, cs := range p.creds {
		if cs.ownsInst(inst) {
			use = cs
			break
		}
	}
	if use == nil {
		for _, cs := range p.creds {
			if cs.primary {
				use = cs
			}
		}
	}
	var app *App
	var tok StaticToken
	have := use != nil
	if have {
		app, tok = use.App, use.Credential.Token
	}
	p.mu.Unlock()
	if !have {
		return "", errors.New("github: no credentials; finish the setup at /setup")
	}
	if app != nil {
		return app.Token(ctx, inst)
	}
	return tok.Token(ctx, inst)
}

// appFor returns the App that owns the installation, else the primary
// App. It is nil when the pool has no App.
func (p *Pool) appFor(inst int64) *App {
	p.mu.Lock()
	defer p.mu.Unlock()
	var primary *App
	for _, cs := range p.creds {
		if cs.ownsInst(inst) {
			return cs.App
		}
		if cs.primary && cs.App != nil {
			primary = cs.App
		}
	}
	return primary
}

func (cs *credState) ownsInst(id int64) bool {
	if id == 0 || cs.App == nil {
		return false
	}
	for _, v := range cs.installs {
		if v == id {
			return true
		}
	}
	return false
}

func (c Credential) token(ctx context.Context, inst int64) (string, error) {
	if c.App != nil {
		return c.App.Token(ctx, inst)
	}
	return c.Token.Token(ctx, inst)
}

// poolOf returns the pool behind a token source, or nil.
func poolOf(ts TokenSource) *Pool {
	switch t := ts.(type) {
	case *Pool:
		return t
	case *Swappable:
		p, _ := t.Source().(*Pool)
		return p
	}
	return nil
}

// ownerOf returns the account in /repos/OWNER/..., /orgs/OWNER/... or /users/OWNER/....
// A GraphQL path names the owner in its fragment: /graphql#owner=OWNER.
func ownerOf(path string) string {
	if _, frag, ok := strings.Cut(path, "#owner="); ok {
		o, _ := url.PathUnescape(frag)
		return o
	}
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(path, "/")
	if len(parts) < 3 || parts[0] != "" {
		return ""
	}
	switch parts[1] {
	case "repos", "orgs", "users":
		o, err := url.PathUnescape(parts[2])
		if err != nil {
			return ""
		}
		return o
	}
	return ""
}

type pickedCred struct {
	cs   *credState
	cred Credential
	id   int64
}

// do runs one API call with the best credential. On a rate-limit answer
// it tries once more with the next credential.
func (p *Pool) do(ctx context.Context, c *Client, inst int64, method, path string, body []byte, out any) error {
	owner := ownerOf(path)
	tried := map[*credState]bool{}
	var last error
	for try := 0; try < 2; try++ {
		picked, err := p.pick(ctx, method, owner, inst, tried)
		if err != nil {
			if last != nil {
				return earliestRateLimit(last, err)
			}
			return err
		}
		cs, cred, id := picked.cs, picked.cred, picked.id
		tried[cs] = true
		tok, err := cred.token(ctx, id)
		if err != nil {
			// The App could not get an installation token: rate limit,
			// bad key (401) or no installation (404). Try the next one.
			last = earliestRateLimit(err, last)
			if IsRateLimited(err) || IsStatus(err, http.StatusUnauthorized) || IsStatus(err, http.StatusNotFound) {
				continue
			}
			return err
		}
		err = c.send(withToken(ctx, cred.Name, id), tok, id, method, path, body, out, p.observer(cs))
		if err == nil {
			return nil
		}
		last = earliestRateLimit(err, last)
		if IsStatus(err, http.StatusUnauthorized) && cred.App != nil {
			cred.App.forget(id, tok) // a revoked installation token: get a new one next time
		}
		if !IsRateLimited(err) {
			return err
		}
	}
	return last
}

// earliestRateLimit returns a, with RetryAt lowered to b's RetryAt when
// both are rate-limit errors and b resets sooner.
func earliestRateLimit(a, b error) error {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	var ea, eb *APIError
	if errors.As(a, &ea) && errors.As(b, &eb) && ea.RateLimited && eb.RateLimited &&
		!ea.RetryAt.IsZero() && !eb.RetryAt.IsZero() && eb.RetryAt.Before(ea.RetryAt) {
		cp := *ea
		cp.RetryAt = eb.RetryAt
		return &cp
	}
	return a
}

// pick returns the credential and the installation ID for a call.
func (p *Pool) pick(ctx context.Context, method, owner string, inst int64, tried map[*credState]bool) (pickedCred, error) {
	p.refresh(ctx, false, 0)
	picked, err := p.pickOnce(method, owner, inst, tried)
	if errors.Is(err, ErrNoCredential) && owner != "" {
		// The call has no installation ID (for example a task from a
		// repository webhook), or an App was installed after the last read.
		// Read the installation lists again, at most once a minute.
		if p.refresh(ctx, false, time.Minute) == nil {
			return p.pickOnce(method, owner, inst, tried)
		}
	}
	return picked, err
}

func (p *Pool) pickOnce(method, owner string, inst int64, tried map[*credState]bool) (pickedCred, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	type cand struct {
		cs       *credState
		id       int64
		rem      int64
		degraded bool
	}
	var best, lastResort *cand
	var soonest time.Time
	for _, cs := range p.creds {
		if tried[cs] {
			continue
		}
		id := cs.installFor(owner, inst)
		if cs.App != nil && id == 0 {
			continue
		}
		st := cs.inst[id]
		if st != nil && st.gone {
			continue
		}
		exhaustedUntil := time.Time{}
		if st != nil && st.until.After(now) {
			exhaustedUntil = st.until
		}
		if method == http.MethodGet && st != nil && st.seqs["core"] != nil {
			if b, ok := st.seqs["core"].Read(); ok && b.Remaining <= 0 && b.Reset.After(now) && b.Reset.After(exhaustedUntil) {
				exhaustedUntil = b.Reset // 0 calls left in the core read sequence until reset
			}
		}
		if jwt := cs.inst[0]; cs.App != nil && jwt != nil && jwt.until.After(now) && jwt.until.After(exhaustedUntil) {
			exhaustedUntil = jwt.until // the App cannot get new installation tokens
		}
		if !exhaustedUntil.IsZero() {
			if soonest.IsZero() || exhaustedUntil.Before(soonest) {
				soonest = exhaustedUntil
			}
			continue
		}
		c := &cand{cs: cs, id: id, rem: st.remaining(now)}
		if cs.brokenUntil.After(now) {
			if lastResort == nil {
				lastResort = c
			}
			continue
		}
		h, _, _ := cs.health(now)
		c.degraded = h == HealthDegraded
		if best == nil || c.rem > best.rem || (c.rem == best.rem && best.degraded && !c.degraded) {
			best = c
		}
	}
	if best == nil && soonest.IsZero() {
		best = lastResort // a broken credential is better than nothing
	}
	if best != nil {
		return pickedCred{cs: best.cs, cred: best.cs.Credential, id: best.id}, nil
	}
	if !soonest.IsZero() {
		return pickedCred{}, &APIError{Status: http.StatusTooManyRequests, RateLimited: true, RetryAt: soonest,
			Message: fmt.Sprintf("github: all credentials for %q are rate limited until %s", owner, soonest.UTC().Format(time.RFC3339))}
	}
	return pickedCred{}, fmt.Errorf("%w: %q", ErrNoCredential, owner)
}

// installFor returns the installation ID of the credential for the owner.
// inst is the ID that the caller has (from the webhook of the primary App).
func (cs *credState) installFor(owner string, inst int64) int64 {
	if cs.App == nil {
		return 0
	}
	if owner != "" {
		o := strings.ToLower(owner)
		if id, ok := cs.installs[o]; ok {
			// The last list was not complete and did not have this owner: the
			// App can have a new installation there. The webhook names it.
			if st := cs.inst[inst]; inst != 0 && cs.primary && cs.older[o] && (st == nil || !st.gone) {
				return inst
			}
			return id
		}
	}
	if inst != 0 && (cs.primary || cs.ownsInst(inst)) {
		return inst
	}
	return 0
}

// remaining is the budget for ranking: the read sequence of the core
// resource (Sequences), or a full bucket when the reset time has passed
// or nothing is known.
func (st *instState) remaining(now time.Time) int64 {
	const unknown = 5000 // the minimum installation limit
	if st == nil || st.seqs["core"] == nil {
		return unknown
	}
	b, ok := st.seqs["core"].Read()
	if !ok {
		return unknown
	}
	if !b.Reset.IsZero() && !b.Reset.After(now) {
		if b.Limit > 0 {
			return b.Limit
		}
		return unknown
	}
	return b.Remaining
}

// seq returns the sequences of one resource. The caller holds p.mu.
func (st *instState) seq(resource string) *Sequences {
	s := st.seqs[resource]
	if s == nil {
		s = &Sequences{}
		st.seqs[resource] = s
	}
	return s
}

// buckets returns the last answer of each known sequence, sorted by the
// resource and the sequence. The caller holds p.mu.
func (st *instState) buckets() []Bucket {
	out := []Bucket{}
	for _, s := range st.seqs {
		if b, ok := s.Read(); ok {
			out = append(out, b)
		}
		if b, ok := s.Write(); ok {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Resource != out[j].Resource {
			return out[i].Resource < out[j].Resource
		}
		return out[i].Sequence < out[j].Sequence
	})
	return out
}

// refreshLimit is the time limit of one read of an installation list: at most
// maxInstallPages calls. It is not the limit of the caller: a caller with 5
// seconds must not stop the read of a long list, because the next caller then
// starts again at page 1, and the list is never known.
const refreshLimit = time.Minute

// installRead is a read of the installation list of one App. err is ready when
// done is closed.
type installRead struct {
	done chan struct{}
	err  error
}

// errInstallsRead tells that a caller did not wait for the end of a read.
var errInstallsRead = errors.New("github: the read of the installation list goes on")

// refresh reads the installation lists. force reads all lists now. A
// minAge above 0 reads each list that is older than minAge, also with one
// App. Else it reads the lists older than InstallTTL when there are 2 or
// more Apps: with one App the installation ID of the webhook is enough.
//
// Each App has at most one read at a time, with its own time limit. The caller
// does not wait for a new read of a list that it knows, only with force or
// minAge. Without force, it waits for at most half of the time that it has: it
// then still has time for its call with what the pool knows.
func (p *Pool) refresh(ctx context.Context, force bool, minAge time.Duration) error {
	ttl := p.InstallTTL
	if ttl == 0 {
		ttl = 10 * time.Minute
	}
	p.mu.Lock()
	now := p.now()
	apps := 0
	for _, cs := range p.creds {
		if cs.App != nil {
			apps++
		}
	}
	var wait []*installRead
	for _, cs := range p.creds {
		if cs.App == nil {
			continue
		}
		need := force || (minAge > 0 && now.Sub(cs.checked) > minAge) || (minAge == 0 && apps >= 2 && now.Sub(cs.checked) > ttl)
		if !need {
			continue
		}
		if cs.refreshing == nil {
			r, app := &installRead{done: make(chan struct{})}, cs.App
			cs.refreshing = r
			work := func(ctx context.Context) { p.readInstalls(ctx, cs, app, r) }
			// A task handler waits for the read before its answer (reqwork):
			// the instance then has CPU time for it.
			if !reqwork.Go(ctx, work) {
				go work(context.WithoutCancel(ctx))
			}
		}
		if cs.checked.IsZero() || force || minAge > 0 {
			wait = append(wait, cs.refreshing)
		}
	}
	p.mu.Unlock()
	var half <-chan time.Time
	if end, ok := ctx.Deadline(); ok && !force && len(wait) > 0 {
		t := time.NewTimer(time.Until(end) / 2)
		defer t.Stop()
		half = t.C
	}
	var errs []error
	for _, r := range wait {
		select {
		case <-r.done:
			errs = append(errs, r.err)
		case <-half:
			return errors.Join(append(errs, errInstallsRead)...)
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		}
	}
	return errors.Join(errs...)
}

// readInstalls reads the installation list of cs for r.
func (p *Pool) readInstalls(ctx context.Context, cs *credState, app *App, r *installRead) {
	ctx, cancel := context.WithTimeout(ctx, refreshLimit)
	defer cancel()
	var list []Installation
	err := reqwork.Catch("the read of the installation list", func() (err error) {
		list, err = app.Installations(ctx)
		return err
	})
	p.mu.Lock()
	name := cs.Name
	cs.checked = p.now()
	cs.listErr = ""
	if err != nil {
		// An owner that is not in the list is unknown, not removed
		// (TokenUsable, the console).
		cs.listErr = err.Error()
	}
	if err == nil {
		cs.installs, cs.older = map[string]int64{}, nil
	} else if len(list) > 0 {
		cs.older = map[string]bool{}
		for o := range cs.installs {
			cs.older[o] = true
		}
	}
	for _, in := range list {
		o := strings.ToLower(in.Account.Login)
		delete(cs.older, o)
		if in.SuspendedAt != nil || o == "" {
			delete(cs.installs, o)
			continue
		}
		cs.installs[o] = in.ID
		st := cs.state(in.ID)
		st.owner = in.Account.Login
		st.gone = false
	}
	if err != nil && !errors.Is(err, pages.ErrIncomplete) { // a part of the list is no error of the refresh
		r.err = fmt.Errorf("%s: %w", name, err)
	}
	cs.refreshing = nil
	close(r.done)
	p.mu.Unlock()
	if err != nil && len(list) > 0 {
		slog.Warn("github: the installation list of the App is not complete; the pool keeps the owners that it knows",
			"credential", name, "installations", len(list), "err", err)
	}
	p.emitHealth(cs)
}

// Refresh reads the installation list of each App now.
func (p *Pool) Refresh(ctx context.Context) error { return p.refresh(ctx, true, 0) }

// TokenUsable reports whether credential cred is still in the pool and
// usable for owner and installation inst (not broken, not removed, and
// still installed on owner when the installation list is known).
// Reserve.Usable uses it so a removed or dead token does not hide a low
// budget from the budget guard or the rate-limit reserve.
func (p *Pool) TokenUsable(cred, owner string, inst int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for _, cs := range p.creds {
		if cs.Name != cred {
			continue
		}
		if cs.brokenUntil.After(now) {
			return false
		}
		if cs.App == nil {
			return true
		}
		if st := cs.inst[inst]; st != nil && st.gone {
			return false
		}
		if !cs.checked.IsZero() && cs.listErr == "" && owner != "" {
			id, ok := cs.installs[strings.ToLower(owner)]
			return ok && id == inst
		}
		return true
	}
	return false
}

func (cs *credState) state(id int64) *instState {
	st := cs.inst[id]
	if st == nil {
		st = &instState{seqs: map[string]*Sequences{}}
		for o, v := range cs.installs {
			if v == id {
				st.owner = o
			}
		}
		cs.inst[id] = st
	}
	return st
}

// observer returns the function that records the calls of one credential.
func (p *Pool) observer(cs *credState) observeFunc {
	return func(inst int64, method, path string, status int, h http.Header, err error) {
		p.record(cs, inst, method, path, status, h, err)
	}
}

func (p *Pool) record(cs *credState, inst int64, method, path string, status int, h http.Header, err error) {
	retry := p.BrokenRetry
	if retry == 0 {
		retry = 5 * time.Minute
	}
	keep := p.History
	if keep == 0 {
		keep = 20
	}
	p.mu.Lock()
	now := p.now()
	cs.requests++
	call := Call{At: now, Method: method, Path: path, Installation: inst, Status: status}
	if err != nil {
		call.Error = err.Error()
	}
	cs.calls = append(cs.calls, call)
	if len(cs.calls) > keep {
		cs.calls = cs.calls[len(cs.calls)-keep:]
	}
	st := cs.state(inst)
	if inst != 0 && st.owner == "" {
		st.owner = ownerOf(path)
	}
	b, haveBucket := parseBucket(method, path, h, now)
	if haveBucket {
		// The read and the write sequence of this credential and
		// installation (bucket.go). A write, and a GET in the write
		// sequence, do not move the read sequence of the rank.
		b.Sequence = st.seq(b.Resource).Add(method, b)
	}
	var ae *APIError
	errors.As(err, &ae)
	jwtCall := inst == 0 // App JWT call, or a token
	switch {
	case ae != nil && ae.RateLimited:
		if ae.RetryAt.After(st.until) {
			st.until = ae.RetryAt
			st.reason = fmt.Sprintf("HTTP %d rate limit", status)
			if h != nil && h.Get("Retry-After") != "" {
				st.reason = fmt.Sprintf("HTTP %d secondary rate limit (Retry-After %s s)", status, h.Get("Retry-After"))
			}
		}
	case status == http.StatusUnauthorized && jwtCall:
		cs.brokenUntil = now.Add(retry)
		if cs.App != nil {
			cs.broken = "HTTP 401: GitHub does not accept the App JWT; check the App ID and the private key"
		} else {
			cs.broken = "HTTP 401: GitHub does not accept the token"
		}
	case status == http.StatusNotFound && method == http.MethodPost && strings.HasSuffix(path, "/access_tokens"):
		// POST /app/installations/{id}/access_tokens: the installation is gone.
		if id := installationInPath(path); id != 0 {
			gone := cs.state(id)
			gone.gone = true
			gone.reason = "HTTP 404: the App is not installed (the installation was removed)"
			for o, v := range cs.installs {
				if v == id {
					delete(cs.installs, o)
				}
			}
		}
	case status/100 == 2:
		if jwtCall {
			cs.brokenUntil, cs.broken = time.Time{}, ""
		}
		if !st.until.After(now) {
			st.reason = ""
		}
	}
	name := cs.Name
	owner := st.owner
	obs := p.Observer
	p.mu.Unlock()
	if obs != nil {
		ctx := context.Background()
		obs.GitHubRequest(ctx, name, method, path, status)
		if haveBucket {
			obs.GitHubRateLimit(ctx, name, owner, inst, b.Resource, b.Sequence, b.Remaining)
		}
	}
	p.emitHealth(cs)
}

func installationInPath(path string) int64 {
	rest, ok := strings.CutPrefix(path, "/app/installations/")
	if !ok {
		return 0
	}
	id, _ := strconv.ParseInt(strings.TrimSuffix(rest, "/access_tokens"), 10, 64)
	return id
}

func (p *Pool) emitHealth(cs *credState) {
	p.mu.Lock()
	obs := p.Observer
	if obs == nil {
		p.mu.Unlock()
		return
	}
	name := cs.Name
	h, _, _ := cs.health(p.now())
	p.mu.Unlock()
	obs.GitHubCredentialHealth(context.Background(), name, string(h))
}

// health computes the health of a credential. The caller holds p.mu.
func (cs *credState) health(now time.Time) (Health, time.Time, string) {
	if cs.brokenUntil.After(now) {
		return HealthBroken, cs.brokenUntil, cs.broken
	}
	if cs.App != nil && !cs.checked.IsZero() && cs.listErr == "" && len(cs.installs) == 0 {
		return HealthBroken, time.Time{}, "HTTP 404: the App is not installed on any account; open the install link"
	}
	if jwt := cs.inst[0]; jwt != nil && jwt.until.After(now) {
		return HealthExhausted, jwt.until, jwt.reason
	}
	var ids []int64
	if cs.App != nil {
		for _, id := range cs.installs {
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			for id, st := range cs.inst {
				if id != 0 && !st.gone {
					ids = append(ids, id)
				}
			}
		}
	}
	if len(ids) > 0 {
		var soonest time.Time
		reason := ""
		all := true
		for _, id := range ids {
			st := cs.inst[id]
			if st == nil || !st.until.After(now) {
				all = false
				break
			}
			if soonest.IsZero() || st.until.Before(soonest) {
				soonest, reason = st.until, st.reason
			}
		}
		if all {
			return HealthExhausted, soonest, reason
		}
	}
	for i := len(cs.calls) - 1; i >= 0; i-- {
		c := cs.calls[i]
		if now.Sub(c.At) > 5*time.Minute {
			break
		}
		if c.Status == 0 || c.Status >= 500 {
			return HealthDegraded, time.Time{}, fmt.Sprintf("recent error: %s %s: status %d %s", c.Method, c.Path, c.Status, c.Error)
		}
	}
	return HealthOK, time.Time{}, ""
}
