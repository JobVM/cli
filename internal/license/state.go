// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The license states.
const (
	// StateValid: the current lease verifies and is not expired.
	StateValid = "valid"
	// StateExpired: the install had a lease, but no lease is valid now.
	// Degraded mode.
	StateExpired = "expired"
	// StateNone: the install never had a lease. Degraded mode at once,
	// with a setup message.
	StateNone = "none"
)

// StaleAfter is the age of the current lease after which the controller
// warns: no new lease for this time.
const StaleAfter = 7 * 24 * time.Hour

// RefreshAge is the age of the lease after which a start of the
// controller asks for a new lease at once.
const RefreshAge = 24 * time.Hour

// GracePeriod is the first-install grace: an install that never had a
// lease (state none) only warns for this time after its first start
// (Stored.FirstStart). Then it runs in degraded mode.
const GracePeriod = 14 * 24 * time.Hour

// ErrBadState tells that the stored license state does not decode. The
// controller then runs in degraded mode (state expired), and it does not
// make a new install: a broken state never starts a new grace.
var ErrBadState = errors.New("license: the stored license state is not valid JSON")

// Stored is the license state of an install in the state store (one key,
// StateKey). It holds the lease token. Never log a Stored value.
type Stored struct {
	// InstallID is a random UUID, made once.
	InstallID string `json:"install_id"`
	// FirstStart is the time when the controller made the install ID (or,
	// for a state of an older version, the first load after the
	// upgrade). The first-install grace (GracePeriod) starts at this time.
	FirstStart time.Time `json:"first_start,omitzero"`
	// Token is the current lease token. Empty: no lease yet.
	Token string `json:"token,omitempty"`
	// NewestSeen is the newest time that the controller saw: the clock,
	// and the issued_at of each lease. A clock that goes back does not
	// make an old lease valid again.
	NewestSeen time.Time `json:"newest_seen,omitzero"`
	// NextRefresh is the earliest time of the next refresh. Each instance
	// moves it forward before it sends a refresh, so only one instance
	// sends.
	NextRefresh time.Time `json:"next_refresh,omitzero"`
	// LastRefresh is the time of the last refresh answer (a lease or an error).
	LastRefresh time.Time `json:"last_refresh,omitzero"`
	// LastAccepted is the time when the last new lease was stored.
	LastAccepted time.Time `json:"last_accepted,omitzero"`
	// LastError is the error code of the last refresh ("" after a new
	// lease): a server code (unknown, ended, clone_suspected,
	// rate_limited) or "network", "http_NNN", "bad_lease", "chain".
	LastError string `json:"last_error,omitempty"`
	// Orgs maps the numeric ID of each GitHub account that had a job on
	// this install to the time of its last job (30 days, at most
	// MaxOrgs). The refresh sends only hashes of the IDs.
	Orgs map[int64]time.Time `json:"orgs,omitempty"`
}

// OrgWindow is the time that a GitHub account stays in Stored.Orgs.
const OrgWindow = 30 * 24 * time.Hour

// MaxOrgs is the largest number of accounts in Stored.Orgs.
const MaxOrgs = 200

// MergeOrgs adds the seen accounts to old, drops the accounts older
// than OrgWindow, and keeps the MaxOrgs newest. The day is the unit, so
// a tick writes at most once per account and day.
func MergeOrgs(old, seen map[int64]time.Time, now time.Time) map[int64]time.Time {
	out := map[int64]time.Time{}
	for id, at := range old {
		out[id] = at
	}
	for id, at := range seen {
		day := at.UTC().Truncate(24 * time.Hour)
		if day.After(out[id]) {
			out[id] = day
		}
	}
	for id, at := range out {
		if now.Sub(at) > OrgWindow {
			delete(out, id)
		}
	}
	if len(out) > MaxOrgs {
		ids := make([]int64, 0, len(out))
		for id := range out {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			if !out[ids[i]].Equal(out[ids[j]]) {
				return out[ids[i]].After(out[ids[j]])
			}
			return ids[i] < ids[j]
		})
		for _, id := range ids[MaxOrgs:] {
			delete(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// OrgHashes returns the sorted hashes of the accounts in orgs that had a
// job in the last OrgWindow.
func OrgHashes(licenseID string, orgs map[int64]time.Time, now time.Time) []string {
	out := []string{}
	for id, at := range orgs {
		if now.Sub(at) <= OrgWindow {
			out = append(out, Hash(licenseID, strconv.FormatInt(id, 10)))
		}
	}
	sort.Strings(out)
	if len(out) > MaxOrgs {
		out = out[:MaxOrgs]
	}
	return out
}

var keyUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// StateKey returns the state store key of the license state of an environment.
func StateKey(env string) string {
	if env == "" {
		env = "production"
	}
	return "license/" + keyUnsafe.ReplaceAllString(strings.ToLower(env), "-") + "/lease"
}

// Decode reads a Stored value. Nil or empty bytes give a zero value.
func Decode(b []byte) (Stored, error) {
	var s Stored
	if len(b) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return Stored{}, fmt.Errorf("%w: %v", ErrBadState, err)
	}
	return s, nil
}

// BadState returns the status of a stored state that does not decode:
// expired (degraded mode). The doctor shows the reason.
func BadState(now time.Time) Status {
	return Status{State: StateExpired, Degraded: true, Now: now, BadState: true,
		Why: "the stored license state does not decode (not valid JSON)"}
}

// MaskID returns a short masked form of a license ID for logs, the
// doctor and the console, for example "lic_...4567". The license ID is
// the credential of the refresh: never show it in full.
func MaskID(id string) string {
	if id == "" {
		return "-"
	}
	if len(id) <= 10 {
		return "..."
	}
	return id[:4] + "..." + id[len(id)-4:]
}

// IDHash returns the first 12 hex characters of the SHA-256 of a
// license ID. Logs use it to tell two license IDs apart.
func IDHash(id string) string {
	if id == "" {
		return ""
	}
	h := sha256.Sum256([]byte("jobvm license id:" + id))
	return hex.EncodeToString(h[:6])
}

// Encode writes a Stored value.
func (s Stored) Encode() []byte {
	b, _ := json.Marshal(s)
	return b
}

// NewInstallID returns a random UUID (version 4).
func NewInstallID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Status is the evaluated license state. It holds no token.
type Status struct {
	State string `json:"state"`
	// Degraded tells that the install runs in degraded mode (State is
	// not valid).
	Degraded bool `json:"degraded"`
	// Lease is the current lease, when it verifies (also an expired one).
	Lease *Lease `json:"lease,omitempty"`
	// Why is a short text for a state that is not valid.
	Why       string `json:"why,omitempty"`
	InstallID string `json:"install_id,omitempty"`
	// Now is the time of the check: the clock, or NewestSeen when the
	// clock is behind it.
	Now time.Time `json:"now"`
	// ClockBehind tells that the clock is behind NewestSeen.
	ClockBehind bool `json:"clock_behind,omitempty"`
	// Stale tells that the lease is older than StaleAfter: no new lease
	// for 7 days.
	Stale        bool      `json:"stale,omitempty"`
	LastRefresh  time.Time `json:"last_refresh,omitzero"`
	LastAccepted time.Time `json:"last_accepted,omitzero"`
	LastError    string    `json:"last_error,omitempty"`
	// Grace tells that the install is in the first-install grace: state
	// none, but only warnings until GraceEnds.
	Grace     bool      `json:"grace,omitempty"`
	GraceEnds time.Time `json:"grace_ends,omitzero"`
	// BadState tells that the stored state does not decode (ErrBadState).
	BadState bool `json:"bad_state,omitempty"`
	// Enforce tells if the install applies degraded mode (license_enforce,
	// JOBVM_LICENSE_ENFORCE). Evaluate does not set it: the caller sets it
	// from the settings of the controller (SetEnforce). Nil: not known.
	// It changes only the text of Summary, not the state.
	Enforce *bool `json:"enforce,omitempty"`
}

// EnforceDefault is the default of JOBVM_LICENSE_ENFORCE (the Terraform
// variable license_enforce). Without enforcement, an install with no
// valid lease gets warnings only, no runner cap.
//
// TODO(license-live): set it to true when the license server and Stripe
// are live (operator decision 2026-11-26), together with the default of
// license_enforce in terraform/license.tf and licenseEnforced in
// controller/cmd/jobvm/init.go.
const EnforceDefault = false

// ParseEnforce reads a value of JOBVM_LICENSE_ENFORCE: a Go bool
// ("true", "false", "1", "0"), else EnforceDefault. The controller, the
// doctor and the CLI use it.
func ParseEnforce(v string) bool {
	if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
		return b
	}
	return EnforceDefault
}

// SetEnforce sets Enforce from a value of JOBVM_LICENSE_ENFORCE
// (ParseEnforce).
func (s *Status) SetEnforce(v string) {
	on := ParseEnforce(v)
	s.Enforce = &on
}

// Left returns the time until the lease expires (0 without a lease or
// after the end).
func (s Status) Left() time.Duration {
	if s.Lease == nil || !s.Lease.ExpiresAt.After(s.Now) {
		return 0
	}
	return s.Lease.ExpiresAt.Sub(s.Now)
}

// Age returns the age of the current lease (0 without a lease).
func (s Status) Age() time.Duration {
	if s.Lease == nil || s.Now.Before(s.Lease.IssuedAt) {
		return 0
	}
	return s.Now.Sub(s.Lease.IssuedAt)
}

// Summary is one line for logs, the doctor and the console. It holds the
// lease_id and a masked license ID (MaskID), never the token or the full
// license ID.
func (s Status) Summary() string {
	switch s.State {
	case StateValid:
		l := s.Lease
		txt := fmt.Sprintf("valid: lease %s, license %s, tier %s, expires %s (%s left)",
			l.LeaseID, MaskID(l.LicenseID), l.Tier, l.ExpiresAt.UTC().Format(time.RFC3339), days(s.Left()))
		if s.Stale {
			txt += fmt.Sprintf("; no new lease for %s", days(s.Age()))
		}
		return txt
	case StateExpired:
		return "expired: " + s.Why + "; " + s.capText()
	}
	if s.Grace {
		txt := "none: " + s.Why + "; first-install grace"
		if s.Enforce != nil && !*s.Enforce {
			return txt + " until " + s.GraceEnds.UTC().Format(time.RFC3339) +
				" (" + days(s.GraceEnds.Sub(s.Now)) + " left); " + s.capText()
		}
		return txt + ": warnings only until " + s.GraceEnds.UTC().Format(time.RFC3339) +
			" (" + days(s.GraceEnds.Sub(s.Now)) + " left), then " + s.capText()
	}
	return "none: " + s.Why + "; " + s.capText()
}

// capText tells what degraded mode does on this install (Enforce).
func (s Status) capText() string {
	switch {
	case s.Enforce == nil:
		return "degraded mode only with license_enforce = true: at most " + fmt.Sprint(DegradedRunners) + " runners at the same time"
	case *s.Enforce:
		return "degraded mode: at most " + fmt.Sprint(DegradedRunners) + " runners at the same time"
	}
	return "degraded mode not enforced (license_enforce = false): no runner cap"
}

// days formats a duration in days with one decimal.
func days(d time.Duration) string {
	return fmt.Sprintf("%.1f days", d.Hours()/24)
}

// Evaluate returns the state of a stored value at time now. It verifies
// the token with v. project is the cloud project ID of the install (GCP),
// or empty on a home lab (the install ID is then the project value): a
// lease with another project_hash is not valid here. It is the same for
// the controller, the doctor and the CLI.
func Evaluate(st Stored, v Verifier, now time.Time, project string) Status {
	s := Status{InstallID: st.InstallID, Now: now, LastRefresh: st.LastRefresh,
		LastAccepted: st.LastAccepted, LastError: st.LastError}
	if st.NewestSeen.After(now) {
		s.Now = st.NewestSeen
		s.ClockBehind = st.NewestSeen.Sub(now) > 5*time.Minute
	}
	degrade := func(state, why string) Status {
		s.State, s.Degraded, s.Why = state, true, why
		return s
	}
	if st.Token == "" {
		const why = "the install has no license lease; set license_id (JOBVM_LICENSE_ID) and let the controller reach the license server, or run jobvm license install FILE"
		// The first-install grace. s.Now does not go back with the clock
		// (NewestSeen), so a clock change does not make the grace longer.
		if !st.FirstStart.IsZero() && s.Now.Before(st.FirstStart.Add(GracePeriod)) {
			s.State, s.Why, s.Grace, s.GraceEnds = StateNone, why, true, st.FirstStart.Add(GracePeriod)
			return s
		}
		return degrade(StateNone, why)
	}
	l, err := v.Verify(st.Token)
	if err != nil {
		return degrade(StateExpired, "the stored lease does not verify ("+verifyCode(err)+")")
	}
	s.Lease = &l
	if st.InstallID != "" && l.InstallID != st.InstallID {
		return degrade(StateExpired, "the stored lease is for another install")
	}
	if !l.ProjectMatches(project, st.InstallID) {
		return degrade(StateExpired, "the stored lease is for another cloud project (project_hash); a copy of the license state of another install is not valid")
	}
	if !s.Now.Before(l.ExpiresAt) {
		why := "the lease " + l.LeaseID + " expired at " + l.ExpiresAt.UTC().Format(time.RFC3339)
		if s.ClockBehind {
			why += " (the clock is behind the newest time that the controller saw)"
		}
		return degrade(StateExpired, why)
	}
	s.State = StateValid
	s.Stale = s.Age() >= StaleAfter
	return s
}

// verifyCode is a short code of a verification error.
func verifyCode(err error) string {
	switch {
	case errors.Is(err, ErrUnknownKey):
		return "unknown_key"
	case errors.Is(err, ErrSignature):
		return "bad_signature"
	case errors.Is(err, ErrPayload):
		return "bad_payload"
	}
	return "bad_format"
}

// Accept errors.
var (
	ErrChain   = errors.New("license: the lease does not follow the current lease (prev)")
	ErrInstall = errors.New("license: the lease is for another install")
	ErrProject = errors.New("license: the lease is for another cloud project (project_hash)")
	ErrExpired = errors.New("license: the lease is expired")
	ErrFuture  = errors.New("license: the lease issued_at is in the future")
)

// MaxIssuedAhead is the largest time that issued_at of a new lease can be
// after the time of the check. A lease from the future would move
// NewestSeen forward, and the controller would then see a later time
// than the clock. That can make the current lease expire early.
const MaxIssuedAhead = 10 * time.Minute

// AcceptMode selects the chain rule of Accept.
type AcceptMode int

const (
	// Chain: prev must be the current lease_id, or the install has no
	// lease. The refresh and "jobvm license extend" use it.
	Chain AcceptMode = iota
	// ChainOrNew also accepts prev empty: a new chain. Only "jobvm
	// license install" (an air-gapped lease) uses it.
	ChainOrNew
)

// Accept verifies a new token and returns the stored value with it. It
// returns an error and the old value when the token does not verify, is
// for another install, is expired at now (or at NewestSeen), has an
// issued_at more than MaxIssuedAhead after now (or after NewestSeen),
// or breaks the chain rule. A refused lease does not change NewestSeen. An install without an install ID takes the install ID
// of the lease (only with ChainOrNew).
//
// project is as for Evaluate: a lease with another project_hash gives
// ErrProject.
func Accept(st Stored, v Verifier, token string, now time.Time, mode AcceptMode, project string) (Stored, Lease, error) {
	l, err := v.Verify(token)
	if err != nil {
		return st, Lease{}, err
	}
	switch {
	case st.InstallID == "" && mode == ChainOrNew:
	case l.InstallID != st.InstallID:
		return st, l, ErrInstall
	}
	if !l.ProjectMatches(project, l.InstallID) {
		return st, l, ErrProject
	}
	cur := ""
	if st.Token != "" {
		if c, err := v.Verify(st.Token); err == nil {
			cur = c.LeaseID
		}
	}
	switch {
	case cur == "" || l.Prev == cur:
	case mode == ChainOrNew && l.Prev == "":
	default:
		return st, l, ErrChain
	}
	eff := now
	if st.NewestSeen.After(eff) {
		eff = st.NewestSeen
	}
	if !eff.Before(l.ExpiresAt) {
		return st, l, ErrExpired
	}
	if l.IssuedAt.After(eff.Add(MaxIssuedAhead)) {
		return st, l, ErrFuture
	}
	out := st
	if out.InstallID == "" {
		out.InstallID = l.InstallID
	}
	out.Token = strings.TrimSpace(token)
	out.LastAccepted = now
	out.LastError = ""
	out.NewestSeen = latest(st.NewestSeen, now, l.IssuedAt)
	return out, l, nil
}

func latest(ts ...time.Time) time.Time {
	var m time.Time
	for _, t := range ts {
		if t.After(m) {
			m = t
		}
	}
	return m
}
