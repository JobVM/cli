// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package control has the operator mode of an install: active,
// draining or paused (docs/runner-lifecycle.md, "Operator modes"). The
// mode is one object in the shared state store, so all controller
// instances read the same mode. It has no cloud SDK imports.
//
// Storage (provider.StateStore):
//
//	control/<env>/mode   the mode, the reason, who set it and when, the
//	                     last changes, and the announcement mark
//
// "jobvm control set-mode" and, with Terraform console_actions, the
// console write the object. Each controller instance
// reads it again after CacheTTL. One instance announces each change: it
// writes the log line and the event control.mode once (Announce).
package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jobvm/cli/internal/scrub"
	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/provider"
)

// The modes.
const (
	// Active is the default: the controller starts new work as usual.
	Active = "active"
	// Draining: running jobs finish. The controller starts no new job VM,
	// no hedge or failover VM, no warm pool VM and no pre-start VM. It
	// gives no warm pool VM or pre-start VM to a job. Queued jobs stay
	// queued on GitHub and GitLab.
	Draining = "draining"
	// Paused is Draining, and also: the swap task gives no free runner
	// to a waiting job (no free list hand-out, no spare check), and the
	// warm pools shrink to zero. The janitor and the cleanup keep
	// running, so idle runners and VMs go away and the cost stops.
	Paused = "paused"
)

// Modes lists the modes in the order of the docs.
var Modes = []string{Active, Draining, Paused}

// DefaultCacheTTL is how long a controller instance keeps the mode in
// memory before it reads it again. Another instance sees a change after
// this time at most (plus the time of one read).
const DefaultCacheTTL = 30 * time.Second

// MaxReason is the longest reason text, in bytes.
const MaxReason = 300

// MaxBy is the longest operator name, in bytes.
const MaxBy = 100

// CleanText makes operator text safe to keep and to show: it changes
// each control character (below 0x20, 0x7f and 0x80 to 0x9f) to a space,
// removes bytes that are not UTF-8 and the Unicode format characters (for
// example U+202E, which turns the direction of the text), puts [REDACTED]
// in place of a value that looks like a secret, trims the spaces at the two ends and
// cuts the text to limit bytes on a character boundary. Thus a reason or a
// name cannot add a line to a log or move the cursor of a terminal.
func CleanText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r):
			return ' '
		case unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(scrub.Text(s))
	return strings.TrimSpace(textcut.Bytes(s, limit))
}

// maxHistory is the number of earlier changes that the object keeps.
const maxHistory = 20

// ParseMode checks a mode name. Case and spaces do not matter.
func ParseMode(s string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(s))
	for _, ok := range Modes {
		if m == ok {
			return m, nil
		}
	}
	return "", fmt.Errorf("unknown mode %q: use %s", s, strings.Join(Modes, ", "))
}

// Change is one mode change.
type Change struct {
	Mode   string    `json:"mode"`
	Reason string    `json:"reason,omitempty"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at"`
	// Via is how the person came in when the change is from the console
	// (ViaToken, ViaPasskey, ViaIAP). "": "jobvm control set-mode", and By
	// is then a claim that nothing checked.
	Via string `json:"via,omitempty"`
	// Client is the program that sent the change to the console API
	// (ClientCLI, ClientMCP). It is a claim. "": a page of the console.
	Client string `json:"client,omitempty"`
}

// The values of Change.Client.
const (
	ClientCLI = "cli"
	ClientMCP = "mcp" // an AI agent, through "jobvm mcp"
)

// The values of Change.Via.
const (
	ViaToken   = "token"   // the shared console token: no name is known
	ViaPasskey = "passkey" // a passkey of the console: no name is known
	ViaIAP     = "iap"     // Identity-Aware Proxy: By is the e-mail of the account
)

// Who tells who made the change, in words.
func (c Change) Who() string { return WhoText(c.By, c.Via, c.Client) }

// WhoText is Change.Who for a name, a Via and a Client.
func WhoText(by, via, client string) string {
	what := "a console session"
	switch client {
	case ClientMCP:
		what = "an AI agent (jobvm mcp)"
	case ClientCLI:
		what = "the jobvm CLI"
	}
	switch via {
	case ViaToken:
		return what + " with the shared token"
	case ViaPasskey:
		return what + " with a passkey"
	case ViaIAP:
		if by == "" {
			by = "a Google account"
		}
		return by + " (Google login of the console)"
	}
	if by == "" {
		by = "-"
	}
	return by + " (claimed)"
}

// State is the value of the mode object.
type State struct {
	Change
	// Previous is the mode before this change ("" before the first change).
	Previous string `json:"previous,omitempty"`
	// Seq counts the changes. Announced is the Seq of the last change
	// that a controller instance announced (the log line and the event).
	Seq       int64 `json:"seq"`
	Announced int64 `json:"announced"`
	// History has the earlier changes, the newest first.
	History []Change `json:"history,omitempty"`
}

// Effective returns the mode. An empty or unknown mode is Active: a bad
// object must not stop the install.
func (s State) Effective() string {
	switch s.Mode {
	case Draining, Paused:
		return s.Mode
	}
	return Active
}

// HoldsNewWork tells if the mode stops new work: new VMs, new runner
// registrations and hand-outs of warm pool and pre-start VMs.
func (s State) HoldsNewWork() bool { return s.Effective() != Active }

// HoldsHandOut tells if the mode also stops the free list hand-out of
// the swap task and the spare check.
func (s State) HoldsHandOut() bool { return s.Effective() == Paused }

// EmptiesPools tells if the warm pools shrink to zero.
func (s State) EmptiesPools() bool { return s.Effective() == Paused }

// HoldsImageWarm tells if the mode stops the image warm-up (the disks
// that prepare the runner image in each zone). Paused stops it: idle
// capacity goes away. Draining keeps it, as it keeps the warm pool VMs:
// the install stays ready for the return to active.
func (s State) HoldsImageWarm() bool { return s.Effective() == Paused }

// Store reads and writes the mode of one environment.
type Store struct {
	State provider.StateStore
	Env   string        // the controller environment (JOBVM_ENV)
	TTL   time.Duration // memory cache; 0: DefaultCacheTTL; negative: no cache

	mu     sync.Mutex
	last   State
	at     time.Time // the time of the last read; zero: none
	failed bool      // the last read failed (a negative cache entry)
}

var keyUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// Key returns the state key of the mode object.
func (s *Store) Key() string {
	env := s.Env
	if env == "" {
		env = "production"
	}
	return "control/" + keyUnsafe.ReplaceAllString(strings.ToLower(env), "-") + "/mode"
}

func (s *Store) ttl() time.Duration {
	if s.TTL == 0 {
		return DefaultCacheTTL
	}
	return s.TTL
}

func decode(b []byte) State {
	var st State
	if len(b) > 0 {
		_ = json.Unmarshal(b, &st) // a bad value: the default mode
	}
	return st
}

// ErrStale tells that the last read of the store failed: the state is
// the last good value of this Store (or the zero State: active) from the
// negative cache. The first call after the read error gets the error of
// the store. The next calls in the TTL get ErrStale with no read. A
// caller treats both as a read error. It need not log ErrStale again.
var ErrStale = errors.New("control: the last read of the operator mode failed; this is the last known mode")

// Get returns the mode, from the memory cache when it is younger than
// the TTL. On a read error it returns the last good value (or the zero
// State: active) and the error, and it keeps that value in the cache for
// the TTL (a negative cache): a hung store then costs one read and one
// error in each TTL, not one for each caller. A call in the TTL after a
// read error returns the cached value and ErrStale, so that no caller
// takes the last known value as a good read.
//
// An instance with no good read gets the zero State (active) and an
// error: the gate lets new work go on (fail open), as it does for a bad
// object (Effective). A caller that must be sure of the mode (the
// relaunch of held jobs) checks the error.
func (s *Store) Get(ctx context.Context, now time.Time) (State, error) {
	if s == nil || s.State == nil {
		return State{}, nil
	}
	s.mu.Lock()
	if ttl := s.ttl(); ttl > 0 && !s.at.IsZero() && now.Sub(s.at) < ttl && !now.Before(s.at) {
		st, failed := s.last, s.failed
		s.mu.Unlock()
		if failed {
			return st, ErrStale
		}
		return st, nil
	}
	s.mu.Unlock()
	b, _, err := s.State.Get(ctx, s.Key())
	if err != nil {
		// One lock section: a good read of another caller between two
		// sections would get the failed mark. Keep s.last: a good read of
		// another caller during this read can have made it newer.
		s.mu.Lock()
		if !s.at.After(now) {
			s.at, s.failed = now, true
		}
		last := s.last
		s.mu.Unlock()
		return last, err
	}
	st := decode(b)
	s.remember(st, now)
	return st, nil
}

// GetAtLeast is Get, but it reads the store again when the cached state
// is older than change seq. A task that a mode change started (for
// example the relaunch of the held jobs) thus sees that change, also on
// an instance whose cache has the earlier mode. After a read error, the
// negative cache stays: a hung store costs one read in each TTL, and
// the calls in the TTL get ErrStale.
func (s *Store) GetAtLeast(ctx context.Context, now time.Time, seq int64) (State, error) {
	if s == nil || s.State == nil {
		return State{}, nil
	}
	s.mu.Lock()
	if s.last.Seq < seq && !s.failed {
		s.at = time.Time{} // the next Get reads the store
	}
	s.mu.Unlock()
	return s.Get(ctx, now)
}

// GetFresh is Get, but it reads the store also when the cache is young.
// The every-minute mode check uses it, so that a change shows in one
// check period and not one period plus the TTL. After a read error, the
// negative cache stays: a hung store costs one read in each TTL, and
// the calls in the TTL get ErrStale.
func (s *Store) GetFresh(ctx context.Context, now time.Time) (State, error) {
	if s == nil || s.State == nil {
		return State{}, nil
	}
	s.mu.Lock()
	if !s.failed {
		s.at = time.Time{} // the next Get reads the store
	}
	s.mu.Unlock()
	return s.Get(ctx, now)
}

func (s *Store) remember(st State, now time.Time) {
	s.mu.Lock()
	// A change that this instance wrote is newer than a read that started after
	// it and ended before the write: its number tells that.
	if st.Seq > s.last.Seq || !s.at.After(now) {
		s.last, s.at, s.failed = st, now, false
	}
	s.mu.Unlock()
}

// ErrSameMode tells that Set found the install in the mode already.
var ErrSameMode = errors.New("control: the install is in this mode already")

// ErrOtherChange tells that SetFrom found a newer change than the one that
// the person saw.
var ErrOtherChange = errors.New("control: another change came first")

// Set writes a new mode. It returns the state before and after the
// change. The same mode again gives ErrSameMode and writes nothing.
func (s *Store) Set(ctx context.Context, mode, reason, by string, now time.Time) (before, after State, err error) {
	return s.SetFrom(ctx, Change{Mode: mode, Reason: reason, By: by, At: now}, -1)
}

// SetFrom is Set for the change c of a person who saw the state with the
// number seq. When the state has another number now, it gives
// ErrOtherChange and writes nothing. A negative seq skips this check.
func (s *Store) SetFrom(ctx context.Context, c Change, seq int64) (before, after State, err error) {
	now := c.At
	mode, err := ParseMode(c.Mode)
	if err != nil {
		return State{}, State{}, err
	}
	reason := CleanText(c.Reason, MaxReason)
	if reason == "" {
		return State{}, State{}, errors.New("control: a reason is necessary")
	}
	by := CleanText(c.By, MaxBy)
	err = provider.UpdateState(ctx, s.State, s.Key(), func(b []byte) ([]byte, error) {
		old := decode(b)
		before = old
		if old.Effective() == mode {
			return nil, ErrSameMode
		}
		if seq >= 0 && old.Seq != seq {
			return nil, ErrOtherChange
		}
		n := old
		if old.Seq > 0 {
			n.History = append([]Change{old.Change}, old.History...)
			if len(n.History) > maxHistory {
				n.History = n.History[:maxHistory]
			}
		}
		n.Change = Change{Mode: mode, Reason: reason, By: by, At: now.UTC(), Via: c.Via, Client: c.Client}
		n.Previous = old.Effective()
		n.Seq = old.Seq + 1
		after = n
		return json.Marshal(n)
	})
	if err != nil {
		return before, State{}, err
	}
	s.remember(after, now)
	return before, after, nil
}

var errNoAnnounce = errors.New("control: nothing to announce")

// Announce marks the newest change in the store as announced. It
// returns that state and true for one caller only (a version check in
// the store): that caller writes the log line and the event of the
// returned state, which can be newer than st. A state with no change,
// or one that a caller announced already, gives false with no write.
func (s *Store) Announce(ctx context.Context, st State, now time.Time) (State, bool, error) {
	if s == nil || s.State == nil || st.Seq == 0 || st.Announced >= st.Seq {
		return st, false, nil
	}
	won := false
	var got State
	err := provider.UpdateState(ctx, s.State, s.Key(), func(b []byte) ([]byte, error) {
		won = false // the store can call fn again after a conflict
		cur := decode(b)
		got = cur
		if cur.Seq == 0 || cur.Announced >= cur.Seq {
			return nil, errNoAnnounce // no write
		}
		cur.Announced = cur.Seq
		got, won = cur, true
		return json.Marshal(cur)
	})
	if errors.Is(err, errNoAnnounce) {
		s.remember(got, now)
		return got, false, nil
	}
	if err != nil {
		return st, false, err
	}
	s.remember(got, now)
	return got, won, nil
}
