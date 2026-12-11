// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/vendortel"
	"github.com/jobvm/cli/provider"
)

// TickEvery is the time between two ticks of Run.
const TickEvery = 5 * time.Minute

// StoreTimeout limits one state store step of a tick.
const StoreTimeout = 5 * time.Second

// claimFor is how long an instance holds the refresh after it claims it.
const claimFor = 15 * time.Minute

// maxPlanAhead is the longest time from now to a NextRefresh that the
// controller writes (nextDay: less than 48 h). A NextRefresh later than
// now plus maxPlanAhead comes from a clock that was ahead, or from a bad
// state. The controller then refreshes at once. Before, such a value
// stopped all refreshes until that time, and the lease expired.
const maxPlanAhead = 48*time.Hour + claimFor

// notYet tells if the planned refresh next is still in the future and
// not too far in the future (maxPlanAhead).
func notYet(now, next time.Time) bool {
	return !next.IsZero() && now.Before(next) && next.Sub(now) <= maxPlanAhead
}

// warnEvery is the shortest time between two repeated warnings of one kind.
const warnEvery = 24 * time.Hour

// FailOpenFor is the time after the start of the controller in which a
// state store that cannot be read keeps the license check open (no
// degraded mode). After it, with no successful load, the state is
// expired (degraded mode). A state that does not decode is expired at
// once (ErrBadState).
const FailOpenFor = 15 * time.Minute

// Manager keeps the license state of the controller. The job path only
// reads memory (ForJob, Status). Tick reads the state store and, when it
// is time, sends the refresh. Tick never runs on the job path.
type Manager struct {
	Store provider.StateStore
	Env   string // the controller environment (JOBVM_ENV)
	// Verifier checks the leases. Zero: DefaultVerifier.
	Verifier *Verifier
	// Client sends the refresh. Nil: the refresh is off.
	Client *Client
	// LicenseID is the license ID of the settings (JOBVM_LICENSE_ID).
	// Empty: the license ID of the current lease.
	LicenseID string
	Version   string
	// JobsMonth returns the job count of this UTC month (the usage
	// meter). Nil or an error: 0 is sent.
	JobsMonth func(ctx context.Context) (int64, error)
	Events    *events.Emitter
	Log       *slog.Logger
	Now       func() time.Time
	// Project is the cloud project ID (GCP) for project_hash. Empty: the
	// install ID (home lab).
	Project string
	// Jitter returns a random duration in [0, d). Nil: math/rand.
	Jitter func(d time.Duration) time.Duration
	// Enforce tells if the controller applies degraded mode
	// (JOBVM_LICENSE_ENFORCE). Status copies it to Status.Enforce, so the
	// logs and the console tell if the runner cap applies. Nil: not known.
	Enforce *bool

	mu        sync.Mutex
	started   time.Time // the first Load
	status    Status
	lastState string
	warned    map[string]time.Time
	// seen is the last job time of each GitHub account since the last
	// tick (ForJob). Tick moves it to Stored.Orgs.
	seen map[int64]time.Time
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	if m.Jitter != nil {
		return m.Jitter(d)
	}
	return rand.N(d)
}

func (m *Manager) verifier() Verifier {
	if m.Verifier != nil {
		return *m.Verifier
	}
	return DefaultVerifier()
}

func (m *Manager) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (m *Manager) key() string { return StateKey(m.Env) }

// Status returns the last evaluated state from memory. Before the first
// load it has an empty State (see FailOpenFor).
func (m *Manager) Status() Status {
	if m == nil {
		return Status{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.status
	s.Enforce = m.Enforce
	return s
}

// JobView is the license view of one job.
type JobView struct {
	// Degraded tells that the degraded cap applies to the job.
	Degraded bool
	// Reason is the license.state reason: expired or none.
	Reason events.Reason
	// Notice is the line for the job summary. Empty: no line.
	Notice string
}

// The reasons of the event license.state (internal/events).
const (
	ReasonValid          = events.LicenseValid
	ReasonExpired        = events.Expired
	ReasonNone           = events.LicenseNone
	ReasonRefreshed      = events.Refreshed
	ReasonRefreshError   = events.RefreshError
	ReasonCloneSuspected = events.CloneSuspected
)

// ForJob returns the license view of a job of the GitHub account (an
// organization or a user) with this numeric ID; 0: unknown. It reads and
// writes memory only. A license covers all organizations of the legal
// entity: the account never degrades a job. ForJob only notes the
// account for the org_hashes of the refresh. Before the first load it
// does not degrade (fail open, at most FailOpenFor). In the first-install
// grace it does not degrade. It never refuses a job.
func (m *Manager) ForJob(ctx context.Context, org int64) JobView {
	if m == nil {
		return JobView{}
	}
	m.Note(org)
	s := m.Status()
	if !s.Degraded {
		return JobView{}
	}
	switch s.State {
	case StateNone:
		return JobView{Degraded: true, Reason: ReasonNone,
			Notice: fmt.Sprintf("JobVM: unlicensed install (no license lease). Degraded mode: at most %d runners at the same time. The operator of the install can run: jobvm license status", DegradedRunners)}
	case StateExpired:
		return JobView{Degraded: true, Reason: ReasonExpired,
			Notice: fmt.Sprintf("JobVM: the license lease of this install expired. Degraded mode: at most %d runners at the same time. The operator of the install can run: jobvm license status", DegradedRunners)}
	}
	return JobView{}
}

// Note records that a job of the GitHub account with this numeric ID
// ran on the install (memory only; the next tick stores it). 0: nothing.
func (m *Manager) Note(org int64) {
	if m == nil || org == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen == nil {
		m.seen = map[int64]time.Time{}
	}
	m.seen[org] = m.now()
}

// once tells if the warning key was not logged in the last warnEvery.
func (m *Manager) once(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if m.warned == nil {
		m.warned = map[string]time.Time{}
	}
	if at, ok := m.warned[key]; ok && now.Sub(at) < warnEvery {
		return false
	}
	m.warned[key] = now
	return true
}

// Run calls Tick at once and then each TickEvery until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(TickEvery)
	defer t.Stop()
	for {
		m.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick loads the state and sends the refresh when it is time. Errors go
// to the log; they never change the license state.
func (m *Manager) Tick(ctx context.Context) {
	if m == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			vendortel.ReportPanic(r)
			m.log().Error("license: tick failed; the license state does not change", "panic", fmt.Sprint(r))
		}
	}()
	st, err := m.Load(ctx)
	if errors.Is(err, ErrBadState) {
		if m.once("bad_state") {
			m.log().Error(docsurl.Links("license: the stored license state does not decode; degraded mode until it is fixed (docs/license.md)"),
				"key", m.key(), "err", err)
		}
		return
	}
	if err != nil {
		m.log().Warn("license: cannot read the license state; the last known state stays", "err", err, "state", m.Status().State)
		return
	}
	m.warnings()
	if m.due(ctx, st) {
		m.refresh(ctx)
	}
}

// warnings logs the degraded and the stale warnings, once per warnEvery.
func (m *Manager) warnings() {
	s := m.Status()
	switch {
	case s.Degraded:
		if m.once("degraded") {
			msg := "license: degraded mode; jobs still run"
			if m.Enforce != nil && !*m.Enforce {
				msg = "license: no valid lease; degraded mode not enforced (license_enforce = false); jobs still run"
			}
			m.log().Warn(msg, "state", s.State, "status", s.Summary(), "install_id", s.InstallID)
		}
	case s.Grace:
		if m.once("grace") {
			msg := "license: new install with no license lease; jobs run without the degraded cap until the grace ends"
			if m.Enforce != nil && !*m.Enforce {
				msg = "license: new install with no license lease; degraded mode not enforced (license_enforce = false): no runner cap"
			}
			m.log().Warn(msg,
				"grace_ends", s.GraceEnds, "install_id", s.InstallID)
		}
	case s.Stale:
		if m.once("stale") {
			m.log().Warn("license: no new lease for 7 days or more; the lease still runs until it expires",
				"lease_id", s.Lease.LeaseID, "expires_at", s.Lease.ExpiresAt, "last_error", s.LastError)
		}
	}
}

// Load reads the stored state, makes the install ID once (with the
// FirstStart time), moves NewestSeen forward, and updates the memory
// state. A change of the state writes the event license.state.
//
// A stored state that does not decode gives the state expired (degraded
// mode) at once; Load does not overwrite it. A state store that cannot
// be read keeps the last known state; when no load succeeded in
// FailOpenFor after the first Load, the state is expired.
func (m *Manager) Load(ctx context.Context) (Stored, error) {
	ctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	defer cancel()
	now := m.now()
	m.mu.Lock()
	if m.started.IsZero() {
		m.started = now
	}
	started := m.started
	seen := m.seen
	m.seen = nil
	m.mu.Unlock()
	var st Stored
	err := provider.UpdateState(ctx, m.Store, m.key(), func(old []byte) ([]byte, error) {
		s, err := Decode(old)
		if err != nil {
			return nil, err
		}
		if s.InstallID == "" {
			s.InstallID = NewInstallID()
		}
		if s.FirstStart.IsZero() {
			// A new install, or the state of an older version.
			s.FirstStart = now
		}
		s.Orgs = MergeOrgs(s.Orgs, seen, now)
		// One write per hour at most: the newest time is a coarse guard.
		if now.Sub(s.NewestSeen) > time.Hour {
			s.NewestSeen = now
		}
		st = s
		return s.Encode(), nil
	})
	if err != nil {
		m.mu.Lock()
		for id, at := range seen { // keep them for the next tick
			if m.seen == nil {
				m.seen = map[int64]time.Time{}
			}
			if at.After(m.seen[id]) {
				m.seen[id] = at
			}
		}
		m.mu.Unlock()
		switch {
		case errors.Is(err, ErrBadState):
			m.set(ctx, BadState(now))
		case m.Status().State == "" && now.Sub(started) >= FailOpenFor:
			s := Status{State: StateExpired, Degraded: true, Now: now,
				Why: fmt.Sprintf("the controller cannot read the license state for %s", FailOpenFor)}
			m.set(ctx, s)
		}
		return st, err
	}
	m.set(ctx, Evaluate(st, m.verifier(), now, m.Project))
	return st, nil
}

// set stores the status in memory and writes license.state on a change.
func (m *Manager) set(ctx context.Context, s Status) {
	s.Enforce = m.Enforce
	m.mu.Lock()
	prev := m.lastState
	m.status, m.lastState = s, s.State
	m.mu.Unlock()
	if prev == s.State {
		return
	}
	d := map[string]any{"install_id": s.InstallID}
	if s.Lease != nil {
		d["lease_id"] = s.Lease.LeaseID
		d["tier"] = s.Lease.Tier
		d["expires_at"] = s.Lease.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if prev != "" {
		d["from"] = prev
	}
	if s.BadState {
		d["bad_state"] = true
	}
	if s.Grace {
		d["grace"] = true
	}
	m.Events.Emit(ctx, events.Event{Name: events.LicenseState, Reason: events.Reason(s.State), Details: d})
	if s.Degraded {
		m.log().Warn("license: "+s.Summary(), "state", s.State, "install_id", s.InstallID)
	} else {
		m.log().Info("license: "+s.Summary(), "state", s.State, "install_id", s.InstallID)
	}
}

// licenseID returns the license ID for the refresh.
func (m *Manager) licenseID(st Stored) string {
	if m.LicenseID != "" {
		return m.LicenseID
	}
	if s := m.Status(); s.Lease != nil {
		return s.Lease.LicenseID
	}
	return ""
}

// due tells if this tick should send the refresh.
func (m *Manager) due(ctx context.Context, st Stored) bool {
	if m.Client == nil || m.licenseID(st) == "" {
		return false
	}
	now := m.now()
	if !st.NextRefresh.IsZero() {
		return !notYet(now, st.NextRefresh)
	}
	// No refresh yet: at once when the lease is missing, not valid or
	// older than RefreshAge. Else plan one in the next day.
	s := m.Status()
	if s.State != StateValid || s.Age() >= RefreshAge {
		return true
	}
	m.plan(ctx, m.nextDay(now))
	return false
}

// version returns the version for the refresh (never empty).
func (m *Manager) version() string {
	if m.Version == "" {
		return "dev"
	}
	return m.Version
}

// nextDay returns a random time in the next UTC day.
func (m *Manager) nextDay(now time.Time) time.Time {
	day := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	return day.Add(m.jitter(24 * time.Hour))
}

// retryAt returns the time of the next try after an error.
func (m *Manager) retryAt(now time.Time, code string) time.Time {
	if retryable(code) {
		return now.Add(time.Hour + m.jitter(time.Hour))
	}
	return m.nextDay(now)
}

// plan writes NextRefresh when it is still zero.
func (m *Manager) plan(ctx context.Context, at time.Time) {
	ctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	defer cancel()
	err := provider.UpdateState(ctx, m.Store, m.key(), func(old []byte) ([]byte, error) {
		s, err := Decode(old)
		if err != nil {
			return nil, err
		}
		if s.NextRefresh.IsZero() {
			s.NextRefresh = at
		}
		return s.Encode(), nil
	})
	if err != nil {
		m.log().Warn("license: cannot plan the next refresh", "err", err)
	}
}

var errNotDue = errors.New("license: the refresh is not due (another instance has it)")

// claim moves NextRefresh forward by claimFor, so that other instances
// do not send at the same time. It returns the stored value.
func (m *Manager) claim(ctx context.Context, now time.Time) (Stored, error) {
	var st Stored
	err := provider.UpdateState(ctx, m.Store, m.key(), func(old []byte) ([]byte, error) {
		s, err := Decode(old)
		if err != nil {
			return nil, err
		}
		if notYet(now, s.NextRefresh) {
			return nil, errNotDue
		}
		s.NextRefresh = now.Add(claimFor)
		st = s
		return s.Encode(), nil
	})
	return st, err
}

// refresh sends one refresh and stores the result. It never makes the
// state worse: an error only records the code and the next try.
func (m *Manager) refresh(ctx context.Context) {
	now := m.now()
	sctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	st, err := m.claim(sctx, now)
	cancel()
	if errors.Is(err, errNotDue) {
		return
	}
	if err != nil {
		m.log().Warn("license: cannot claim the refresh", "err", err)
		return
	}
	v := m.verifier()
	lid := m.licenseID(st)
	project := m.Project
	if project == "" {
		project = st.InstallID
	}
	req := Request{InstallID: st.InstallID, LicenseID: lid, Version: m.version(),
		OrgHashes: OrgHashes(lid, st.Orgs, now), ProjectHash: Hash(lid, project)}
	if cur, err := v.Verify(st.Token); err == nil {
		req.LeaseID = cur.LeaseID
	}
	if m.JobsMonth != nil {
		jctx, cancel := context.WithTimeout(ctx, StoreTimeout)
		if n, err := m.JobsMonth(jctx); err == nil {
			req.JobsMonth = n
		}
		cancel()
	}
	token, code, rerr := m.Client.Refresh(ctx, req)
	if rerr != nil && lostAnswer(code) && ctx.Err() == nil {
		// One retry with the same request: the server sends the same
		// lease again (docs/license.md, "Why the refresh sends the license ID
		// itself": no answer or HTTP 5xx).
		m.log().Info("license: refresh failed; one retry with the same request", "code", code, "lease_id", req.LeaseID)
		token, code, rerr = m.Client.Refresh(ctx, req)
	}
	var lease Lease
	var aerr error
	sctx, cancel = context.WithTimeout(ctx, StoreTimeout)
	defer cancel()
	werr := provider.UpdateState(sctx, m.Store, m.key(), func(old []byte) ([]byte, error) {
		s, err := Decode(old)
		if err != nil {
			return nil, err
		}
		done := m.now()
		s.LastRefresh = done
		if rerr != nil {
			s.LastError = code
			s.NextRefresh = m.retryAt(done, code)
			return s.Encode(), nil
		}
		next, l, err := Accept(s, v, token, done, Chain, m.Project)
		lease, aerr = l, err
		if err != nil {
			s.LastError = CodeBadLease
			if errors.Is(err, ErrChain) {
				s.LastError = CodeChain
			}
			s.NextRefresh = m.retryAt(done, s.LastError)
			return s.Encode(), nil
		}
		next.LastRefresh = done
		next.NextRefresh = m.nextDay(done)
		return next.Encode(), nil
	})
	if rerr != nil {
		// The refresh error does not depend on the store write. Before,
		// a failed store write hid it (also clone_suspected).
		reason := ReasonRefreshError
		if code == CodeCloneSuspected {
			reason = ReasonCloneSuspected
		}
		m.log().Warn("license: refresh failed; the current lease stays", "code", code, "err", rerr, "lease_id", req.LeaseID)
		m.Events.Emit(ctx, events.Event{Name: events.LicenseState, Reason: reason,
			Details: map[string]any{"code": code, "lease_id": req.LeaseID}})
	}
	if werr != nil {
		m.log().Warn("license: cannot store the refresh result; the license state does not change", "err", werr)
		return
	}
	switch {
	case rerr != nil:
		// Written above.
	case aerr != nil:
		m.log().Warn("license: the server sent a lease that the controller does not accept; the current lease stays",
			"err", aerr, "lease_id", lease.LeaseID, "current", req.LeaseID)
		m.Events.Emit(ctx, events.Event{Name: events.LicenseState, Reason: ReasonRefreshError,
			Details: map[string]any{"code": CodeBadLease, "lease_id": req.LeaseID}})
	default:
		m.log().Info("license: new lease", "lease_id", lease.LeaseID, "prev", lease.Prev, "tier", lease.Tier,
			"expires_at", lease.ExpiresAt)
		m.Events.Emit(ctx, events.Event{Name: events.LicenseState, Reason: ReasonRefreshed,
			Details: map[string]any{"lease_id": lease.LeaseID, "prev": lease.Prev, "tier": lease.Tier,
				"expires_at": lease.ExpiresAt.UTC().Format(time.RFC3339)}})
	}
	if _, err := m.Load(ctx); err != nil {
		m.log().Warn("license: cannot read the license state after the refresh", "err", err)
	}
}

// Install stores a lease token from the operator: an emergency code
// (mode Chain) or an air-gapped lease (mode ChainOrNew). It uses the
// same verification as the refresh. project is as for Evaluate. It
// returns the new lease.
func Install(ctx context.Context, store provider.StateStore, env string, v Verifier, token string, now time.Time, mode AcceptMode, project string) (Lease, error) {
	var lease Lease
	err := provider.UpdateState(ctx, store, StateKey(env), func(old []byte) ([]byte, error) {
		s, err := Decode(old)
		if err != nil {
			return nil, err
		}
		next, l, err := Accept(s, v, token, now, mode, project)
		if err != nil {
			return nil, err
		}
		lease = l
		return next.Encode(), nil
	})
	return lease, err
}

// Read returns the evaluated state of an install from the state store
// (the doctor and the CLI). It does not write. project is as for
// Evaluate. A state that does not decode gives BadState (expired), not
// an error.
func Read(ctx context.Context, store provider.StateStore, env string, v Verifier, now time.Time, project string) (Status, error) {
	b, _, err := store.Get(ctx, StateKey(env))
	if err != nil {
		return Status{}, err
	}
	st, err := Decode(b)
	if err != nil {
		return BadState(now), nil
	}
	return Evaluate(st, v, now, project), nil
}
