// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"fmt"
	"sort"
	"time"
)

// PoolStatus is a snapshot of the credential pool for the console. No
// `jobvm doctor` check reads it today. It has no secrets.
type PoolStatus struct {
	Time        time.Time          `json:"time"`
	Credentials []CredentialStatus `json:"credentials"`
}

// CredentialStatus is the state of one credential.
type CredentialStatus struct {
	Name     string    `json:"name"`
	Kind     string    `json:"kind"` // app or token
	AppID    int64     `json:"app_id,omitempty"`
	Slug     string    `json:"slug,omitempty"`
	Primary  bool      `json:"primary"` // the App that gets the webhooks
	Health   Health    `json:"health"`
	Until    time.Time `json:"until,omitzero"` // end of exhausted or broken
	Reason   string    `json:"reason,omitempty"`
	Requests int64     `json:"requests"` // HTTP calls since the start of the process

	InstallationsChecked time.Time            `json:"installations_checked,omitzero"`
	InstallationsError   string               `json:"installations_error,omitempty"`
	Installations        []InstallationStatus `json:"installations"`
	LastCalls            []Call               `json:"last_calls"` // oldest first
}

// InstallationStatus is the state of one installation. ID 0 is the App
// JWT (calls as the App itself) or the token.
type InstallationStatus struct {
	ID      int64     `json:"id"`
	Owner   string    `json:"owner,omitempty"`
	Health  Health    `json:"health"`
	Until   time.Time `json:"until,omitzero"`
	Reason  string    `json:"reason,omitempty"`
	Buckets []Bucket  `json:"buckets"`
}

// Status returns a snapshot of all credentials. It does no network call;
// call Refresh first to read the installation lists.
func (p *Pool) Status() PoolStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	out := PoolStatus{Time: now, Credentials: []CredentialStatus{}}
	for _, cs := range p.creds {
		s := CredentialStatus{Name: cs.Name, Kind: KindToken, Slug: cs.Slug, Primary: cs.primary,
			Requests: cs.requests, InstallationsChecked: cs.checked, InstallationsError: cs.listErr,
			Installations: []InstallationStatus{}, LastCalls: append([]Call{}, cs.calls...)}
		if cs.App != nil {
			s.Kind, s.AppID = KindApp, cs.App.AppID
		}
		s.Health, s.Until, s.Reason = cs.health(now)
		ids := map[int64]bool{}
		for _, id := range cs.installs {
			ids[id] = true
		}
		for id := range cs.inst {
			ids[id] = true
		}
		for id := range ids {
			st := cs.state(id)
			is := InstallationStatus{ID: id, Owner: st.owner, Health: HealthOK, Reason: st.reason, Buckets: []Bucket{}}
			if id == 0 && cs.App != nil {
				is.Owner = "(app jwt)"
			}
			switch {
			case st.gone:
				is.Health = HealthBroken
			case st.until.After(now):
				is.Health, is.Until = HealthExhausted, st.until
			}
			is.Buckets = st.buckets()
			s.Installations = append(s.Installations, is)
		}
		sort.Slice(s.Installations, func(i, j int) bool { return s.Installations[i].ID < s.Installations[j].ID })
		out.Credentials = append(out.Credentials, s)
	}
	return out
}

// Problems returns one line per credential that is not ok. An empty list
// means that all credentials are usable. Doctor and the console use it.
func (s PoolStatus) Problems() []string {
	if len(s.Credentials) == 0 {
		return []string{"no GitHub credentials: finish the setup at /setup"}
	}
	var out []string
	for _, c := range s.Credentials {
		if c.Health == HealthOK {
			continue
		}
		line := fmt.Sprintf("%s: %s", c.Name, c.Health)
		if !c.Until.IsZero() {
			line += " until " + c.Until.UTC().Format(time.RFC3339)
		}
		if c.Reason != "" {
			line += ": " + c.Reason
		}
		out = append(out, line)
	}
	return out
}

// Usable counts the credentials that are ok or degraded.
func (s PoolStatus) Usable() int {
	n := 0
	for _, c := range s.Credentials {
		if c.Health == HealthOK || c.Health == HealthDegraded {
			n++
		}
	}
	return n
}
