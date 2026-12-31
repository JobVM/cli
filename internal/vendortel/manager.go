// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

// HistorySize is the number of sent payloads that the state store keeps.
const HistorySize = 30

// MaxAttempts is the number of tries for one day. Then the day is skipped.
const MaxAttempts = 3

// StoreTimeout limits one state store step.
const StoreTimeout = 5 * time.Second

// claimFor is how long an instance holds the send after it claims it.
const claimFor = 15 * time.Minute

// The results of a send (the reasons of the event telemetry.send).
const (
	ResultSent  = string(events.Sent)
	ResultOff   = string(events.Off)
	ResultError = string(events.Error)
)

// State is the stored state of the sender (key Prefix(env)+"/state").
type State struct {
	Facts Facts `json:"facts"`
	// NoticeAt is the time of the first notice (the first start).
	NoticeAt time.Time `json:"notice_at,omitzero"`
	// NextSend is the time of the next try. Zero: not planned yet.
	NextSend time.Time `json:"next_send,omitzero"`
	// LastDay is the last day (YYYY-MM-DD) that is done: sent, off, or
	// MaxAttempts failed tries.
	LastDay string `json:"last_day,omitempty"`
	// Attempts counts the failed tries for the day after LastDay.
	Attempts   int       `json:"attempts,omitempty"`
	LastResult string    `json:"last_result,omitempty"`
	LastCode   string    `json:"last_code,omitempty"`
	LastSend   time.Time `json:"last_send,omitzero"`
	// Seq is the number of the last history record.
	Seq int64 `json:"seq,omitempty"`
	// DoctorDay is the UTC day (YYYY-MM-DD) of the last doctor run
	// (schema v1.2). One instance runs the doctor once per day.
	DoctorDay string `json:"doctor_day,omitempty"`
}

// Record is one sent payload in the history.
type Record struct {
	Seq    int64     `json:"seq"`
	SentAt time.Time `json:"sent_at"`
	Day    string    `json:"day"`
	// Result is sent or error. Code is the error code of the server, or
	// "network".
	Result string `json:"result"`
	Code   string `json:"code,omitempty"`
	// Payload is the exact body that the controller sent.
	Payload json.RawMessage `json:"payload"`
}

// StateKey returns the key of the sender state.
func StateKey(env string) string { return Prefix(env) + "/state" }

// HistoryKey returns the key of the history slot of a record number.
func HistoryKey(env string, seq int64) string {
	return fmt.Sprintf("%s/sent/%02d", Prefix(env), seq%HistorySize)
}

// DecodeState reads a stored state. A bad value gives an empty state.
func DecodeState(b []byte) State {
	var s State
	if len(b) > 0 {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// Identity returns the install ID and the license ID of the current
// lease (from the license state; internal/license makes the install ID).
type Identity func(ctx context.Context) (installID, licenseID string, err error)

// JobsMonth returns the usage meter count of a month (YYYY-MM).
type JobsMonth func(ctx context.Context, month string) (int64, error)

// Manager sends the daily summary. The janitor calls Tick. Nothing of it
// runs on the job path.
type Manager struct {
	Store provider.StateStore
	Env   string
	// Facts has the install facts and the on/off setting.
	Facts     Facts
	Client    *Client
	Identity  Identity
	JobsMonth JobsMonth
	Agg       *Aggregator
	Events    *events.Emitter
	Log       *slog.Logger
	Now       func() time.Time
	// Jitter returns a random duration in [0, d). Nil: math/rand.
	Jitter func(d time.Duration) time.Duration
	// Started is the start time of the controller process: the payload
	// has the uptime (uptime_s, schema v1.2). Zero: no uptime.
	Started time.Time
	// Doctor runs the cheap deployed-stage doctor checks and returns the
	// status of each check ID (pass, warn, fail or skip). Tick runs it
	// once per UTC day, only when vendor telemetry is on. Nil: no doctor
	// results in the payload.
	Doctor func(ctx context.Context) map[string]string
}

// DoctorTimeout limits the daily doctor run.
const DoctorTimeout = 45 * time.Second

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

func (m *Manager) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.New(slog.DiscardHandler)
}

// nextDay returns a random time in the next UTC day.
func (m *Manager) nextDay(now time.Time) time.Time {
	day := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	return day.Add(m.jitter(24 * time.Hour))
}

// Notice is the log line of the first start. It names the setting.
func Notice(f Facts, url string) string {
	if !f.On {
		return fmt.Sprintf("vendor telemetry: off (%s). The controller sends no telemetry. See %s.", f.Off, docsurl.URL("docs/telemetry.md"))
	}
	return "vendor telemetry: on. Once a day the controller sends one summary with " + What + " to " +
		url + ". See " + docsurl.URL("docs/telemetry.md") + " for each field. To turn it off, set the Terraform variable vendor_telemetry = false " +
		"(env JOBVM_VENDOR_TELEMETRY=off). \"jobvm telemetry show\" prints the next payload."
}

func (m *Manager) url() string {
	if m.Client != nil {
		return m.Client.URL
	}
	return DefaultURL
}

// Tick writes the counts to the state store and sends the summary when it
// is time. Errors go to the log. It never panics.
func (m *Manager) Tick(ctx context.Context) {
	if m == nil || m.Store == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			ReportPanic(r)
			m.log().Error("vendor telemetry: tick failed", "panic", fmt.Sprint(r))
		}
	}()
	fctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	err := m.Agg.Flush(fctx, m.Store, m.Env)
	cancel()
	if err != nil {
		m.log().Warn("vendor telemetry: cannot write the day counts; they stay in memory", "err", err)
	}
	m.doctorTick(ctx)
	_, due, err := m.prepare(ctx)
	if err != nil {
		m.log().Warn("vendor telemetry: cannot read the state", "err", err)
		return
	}
	if !due {
		return
	}
	m.send(ctx)
}

// doctorTick runs the doctor once per UTC day (the first tick of the day
// that claims it) and adds the results to the day counts. Nothing runs
// when vendor telemetry is off or when Doctor is nil.
func (m *Manager) doctorTick(ctx context.Context) {
	if m.Doctor == nil || !m.Facts.On {
		return
	}
	today := DayOf(m.now())
	cctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	err := provider.UpdateState(cctx, m.Store, StateKey(m.Env), func(old []byte) ([]byte, error) {
		s := DecodeState(old)
		if s.DoctorDay == today {
			return nil, errNotDue
		}
		s.DoctorDay = today
		return json.Marshal(s)
	})
	cancel()
	if errors.Is(err, errNotDue) {
		return
	}
	if err != nil {
		m.log().Warn("vendor telemetry: cannot claim the doctor run", "err", err)
		return
	}
	dctx, cancel := context.WithTimeout(ctx, DoctorTimeout)
	res := m.Doctor(dctx)
	cancel()
	m.Agg.DoctorResults(res)
	fctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	defer cancel()
	if err := m.Agg.Flush(fctx, m.Store, m.Env); err != nil {
		m.log().Warn("vendor telemetry: cannot write the doctor results; they stay in memory", "err", err)
	}
	m.log().Info("vendor telemetry: daily doctor run", "checks", len(res))
}

// prepare stores the facts, writes the first notice, plans the first send
// and tells if a send is due now.
func (m *Manager) prepare(ctx context.Context) (State, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	defer cancel()
	now := m.now()
	var st State
	notice := false
	err := provider.UpdateState(ctx, m.Store, StateKey(m.Env), func(old []byte) ([]byte, error) {
		s := DecodeState(old)
		s.Facts = m.Facts
		notice = s.NoticeAt.IsZero()
		if notice {
			s.NoticeAt = now
		}
		if s.NextSend.IsZero() {
			s.NextSend = m.nextDay(now)
		}
		st = s
		return json.Marshal(s)
	})
	if err != nil {
		return st, false, err
	}
	if notice {
		m.log().Info(Notice(m.Facts, m.url()), "setting", "vendor_telemetry", "on", m.Facts.On)
	}
	if now.Before(st.NextSend) {
		return st, false, nil
	}
	if ReportDay(now) <= st.LastDay {
		// Done for this day already: plan the next day.
		m.plan(ctx, st.LastDay)
		return st, false, nil
	}
	return st, true, nil
}

// ReportDay returns the day that a send at now reports: the previous UTC
// day.
func ReportDay(now time.Time) string {
	return DayOf(now.UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour))
}

// plan sets NextSend to a random time in the next UTC day when the day
// is still done.
func (m *Manager) plan(ctx context.Context, done string) {
	now := m.now()
	err := provider.UpdateState(ctx, m.Store, StateKey(m.Env), func(old []byte) ([]byte, error) {
		s := DecodeState(old)
		if s.LastDay != done || !s.NextSend.After(now) {
			s.NextSend = m.nextDay(now)
		}
		return json.Marshal(s)
	})
	if err != nil {
		m.log().Warn("vendor telemetry: cannot plan the next send", "err", err)
	}
}

var errNotDue = errors.New("vendortel: the send is not due (another instance has it)")

// claim moves NextSend forward by claimFor, so that other instances do
// not send at the same time.
func (m *Manager) claim(ctx context.Context, now time.Time) (State, error) {
	var st State
	err := provider.UpdateState(ctx, m.Store, StateKey(m.Env), func(old []byte) ([]byte, error) {
		s := DecodeState(old)
		if now.Before(s.NextSend) || ReportDay(now) <= s.LastDay {
			return nil, errNotDue
		}
		s.NextSend = now.Add(claimFor)
		st = s
		return json.Marshal(s)
	})
	return st, err
}

// ReadInput reads everything for the payload of a day.
func ReadInput(ctx context.Context, st provider.StateStore, env string, f Facts, id Identity, jm JobsMonth, day string) (Input, error) {
	in := Input{Facts: f}
	d, err := ReadDay(ctx, st, env, day)
	if err != nil {
		return in, fmt.Errorf("vendortel: read the day counts: %w", err)
	}
	in.Day = d
	if id == nil {
		return in, errors.New("vendortel: no install identity")
	}
	if in.InstallID, in.LicenseID, err = id(ctx); err != nil {
		return in, fmt.Errorf("vendortel: read the install ID: %w", err)
	}
	if !ValidInstallID(in.InstallID) {
		return in, errors.New("vendortel: the install has no install ID yet (the license tick makes it)")
	}
	if jm != nil && len(day) >= 7 {
		if n, err := jm(ctx, day[:7]); err == nil {
			in.JobsMonth = n
		}
	}
	return in, nil
}

// send makes and sends the payload of the report day, and stores the
// result.
func (m *Manager) send(ctx context.Context) {
	now := m.now()
	sctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	st, err := m.claim(sctx, now)
	cancel()
	if errors.Is(err, errNotDue) {
		return
	}
	if err != nil {
		m.log().Warn("vendor telemetry: cannot claim the send", "err", err)
		return
	}
	day := ReportDay(now)
	if !st.Facts.On || !m.Facts.On {
		m.finish(ctx, day, ResultOff, "", nil)
		m.Events.Emit(ctx, events.Event{Name: events.TelemetrySend, Reason: events.Off,
			Details: map[string]any{"day": day, "setting": m.Facts.Off}})
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 2*StoreTimeout)
	in, err := ReadInput(rctx, m.Store, m.Env, m.Facts, m.Identity, m.JobsMonth, day)
	cancel()
	if !m.Started.IsZero() {
		in.UptimeS = int64(m.now().Sub(m.Started) / time.Second)
	}
	var body []byte
	var p Payload
	if err == nil {
		p = Build(in)
		body, err = p.Body()
	}
	if err != nil {
		m.log().Warn("vendor telemetry: no payload; nothing sent", "day", day, "err", err)
		m.finish(ctx, day, ResultError, "build", nil)
		m.Events.Emit(ctx, events.Event{Name: events.TelemetrySend, Reason: events.Error,
			Details: map[string]any{"day": day, "code": "build"}})
		return
	}
	client := m.Client
	if client == nil {
		client = &Client{URL: DefaultURL}
	}
	start := m.now()
	// The proof of the license (docs/telemetry.md). An install without a
	// license ID sends no proof.
	proof := Proof(proofLicenseID(in), in.InstallID, start)
	status, code, serr := client.SendProof(ctx, body, proof)
	if serr != nil && code == "bad_request" && p.HasV13() {
		// A server without schema v1.3 refuses family_sizes and
		// capacity: send the v1.2 form of the same day once more.
		if b12, err := p.V12().Fit().Body(); err == nil {
			m.log().Info("vendor telemetry: the server refused schema v1.3; the v1.2 payload is sent", "day", day)
			body = b12
			status, code, serr = client.SendProof(ctx, body, proof)
		}
	}
	if serr != nil && code == "bad_request" && p.HasV12() {
		// A server older than 0.3.0 refuses the v1.2 fields: send the
		// v1.1 payload of the same day once more.
		if b11, err := p.V11().Fit().Body(); err == nil {
			m.log().Info("vendor telemetry: the server refused schema v1.2; the v1.1 payload is sent", "day", day)
			body = b11
			status, code, serr = client.SendProof(ctx, body, proof)
		}
	}
	result := ResultSent
	if serr != nil {
		result = ResultError
	}
	m.finish(ctx, day, result, code, body)
	d := map[string]any{"day": day, "bytes": len(body)}
	if status != 0 {
		d["http_status"] = status
	}
	if serr != nil {
		d["code"] = code
		m.log().Warn("vendor telemetry: send failed; the next try is later", "day", day, "code", code, "err", serr)
		m.Events.Emit(ctx, events.Event{Name: events.TelemetrySend, Reason: events.Error, Duration: m.now().Sub(start), Details: d})
		return
	}
	m.log().Info("vendor telemetry: sent the daily summary", "day", day, "bytes", len(body))
	m.Events.Emit(ctx, events.Event{Name: events.TelemetrySend, Reason: events.Sent, Duration: m.now().Sub(start), Details: d})
}

// finish stores the result of a try and, for a sent body, the history
// record.
func (m *Manager) finish(ctx context.Context, day, result, code string, body []byte) {
	ctx, cancel := context.WithTimeout(ctx, StoreTimeout)
	defer cancel()
	now := m.now()
	var seq int64
	err := provider.UpdateState(ctx, m.Store, StateKey(m.Env), func(old []byte) ([]byte, error) {
		s := DecodeState(old)
		s.LastResult, s.LastCode = result, code
		switch {
		case result == ResultError && s.Attempts+1 < MaxAttempts:
			s.Attempts++
			s.NextSend = now.Add(time.Hour + m.jitter(time.Hour))
		default:
			s.LastDay, s.Attempts = day, 0
			s.NextSend = m.nextDay(now)
		}
		if body != nil {
			s.Seq++
			s.LastSend = now
		}
		seq = s.Seq
		return json.Marshal(s)
	})
	if err != nil {
		m.log().Warn("vendor telemetry: cannot store the send result", "err", err)
		return
	}
	if body == nil {
		return
	}
	rec, _ := json.Marshal(Record{Seq: seq, SentAt: now.UTC(), Day: day, Result: result, Code: code, Payload: body})
	if err := provider.UpdateState(ctx, m.Store, HistoryKey(m.Env, seq), func([]byte) ([]byte, error) { return rec, nil }); err != nil {
		m.log().Warn("vendor telemetry: cannot store the history record", "err", err)
	}
}

// ReadState reads the sender state.
func ReadState(ctx context.Context, st provider.StateStore, env string) (State, error) {
	b, _, err := st.Get(ctx, StateKey(env))
	if err != nil {
		return State{}, err
	}
	return DecodeState(b), nil
}

// historyParallel is the number of history records that History reads at
// the same time. Each read is one small object of the state store.
const historyParallel = 8

// History returns the stored records, the newest first.
func History(ctx context.Context, st provider.StateStore, env string) ([]Record, error) {
	keys := make([]string, HistorySize)
	for i := range keys {
		keys[i] = HistoryKey(env, int64(i))
	}
	vals, errs := provider.GetMany(ctx, st, keys, historyParallel)
	var out []Record
	for i, b := range vals {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if len(b) == 0 {
			continue
		}
		var r Record
		if json.Unmarshal(b, &r) == nil && r.Seq > 0 {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq > out[j].Seq })
	return out, nil
}

// Next is the payload that the next send makes, for "jobvm telemetry show".
type Next struct {
	State   State
	Day     string // the day of the payload
	At      time.Time
	Payload Payload
	Body    []byte // the exact bytes; nil when the payload is not valid
	Err     error  // why there is no body
}

// ShowNext builds the payload of the next send from the state store. The
// counts of a day that has not ended still grow until the send.
func ShowNext(ctx context.Context, st provider.StateStore, env string, id Identity, jm JobsMonth, now time.Time) (Next, error) {
	s, err := ReadState(ctx, st, env)
	if err != nil {
		return Next{}, err
	}
	n := Next{State: s, At: s.NextSend}
	at := s.NextSend
	if at.IsZero() || at.Before(now) {
		at = now
	}
	n.Day = ReportDay(at)
	if n.Day <= s.LastDay {
		// The day of NextSend is done: the send after it reports the next day.
		n.Day = DayOf(at.UTC().Truncate(24 * time.Hour))
	}
	in, err := ReadInput(ctx, st, env, s.Facts, id, jm, n.Day)
	n.Payload = Build(in)
	if err == nil {
		n.Body, err = n.Payload.Body()
	}
	n.Err = err
	return n, nil
}
