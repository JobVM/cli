// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

// The view of the vendor telemetry for a person: the state, the values of
// the last summary with plain names, and one line for each sent day. The
// exact payloads stay in the records.

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/plural"
)

// View is the page Telemetry.
type View struct {
	Known    bool      `json:"known"` // On and NextSend are known
	On       bool      `json:"on"`
	Off      string    `json:"off,omitempty"` // why it is off
	NextSend time.Time `json:"next_send,omitzero"`
	Last     *DaySend  `json:"last,omitempty"`    // the newest send; nil: none
	Summary  []Fact    `json:"summary,omitempty"` // the values of Last
	// Hosts and Crashes: the summary has the data of an opt-in.
	Hosts   bool      `json:"hosts,omitempty"`
	Crashes bool      `json:"crashes,omitempty"`
	Days    []DaySend `json:"days"` // the newest first
}

// Fact is one value with a plain name.
type Fact struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// DaySend is the last try to send the summary of one day.
type DaySend struct {
	Day    string    `json:"day"`
	SentAt time.Time `json:"sent_at"`
	Result string    `json:"result"`
	Code   string    `json:"code,omitempty"`
	Tries  int       `json:"tries"`

	payload json.RawMessage
}

// JSON is the exact payload with one field on each line.
func (d DaySend) JSON() string {
	var v json.RawMessage = d.payload
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(d.payload)
	}
	return string(b)
}

// NewView makes the view of the state (nil: not known) and of the records,
// the newest first.
func NewView(s *State, rs []Record) View {
	v := View{Days: []DaySend{}}
	if s != nil {
		v.Known, v.On, v.Off = s.Facts.Provider != "" || s.Facts.On, s.Facts.On, s.Facts.Off
		if v.On {
			v.NextSend = s.NextSend
		}
	}
	at := map[string]int{}
	for _, r := range rs {
		if i, ok := at[r.Day]; ok {
			v.Days[i].Tries++
			continue
		}
		at[r.Day] = len(v.Days)
		v.Days = append(v.Days, DaySend{Day: r.Day, SentAt: r.SentAt, Result: r.Result, Code: r.Code, Tries: 1, payload: r.Payload})
	}
	if len(v.Days) == 0 {
		return v
	}
	last := v.Days[0]
	v.Last = &last
	var p Payload
	var all map[string]json.RawMessage
	if json.Unmarshal(last.payload, &p) != nil || json.Unmarshal(last.payload, &all) != nil {
		return v
	}
	v.Hosts, v.Crashes = p.ShareHosts, p.CrashReports
	v.Summary = p.facts()
	if other := otherFields(all); len(other) > 0 {
		v.Summary = append(v.Summary, Fact{"Other fields", strings.Join(other, ", ")})
	}
	return v
}

// otherFields are the fields of a payload that this version does not know,
// for example after a downgrade.
func otherFields(all map[string]json.RawMessage) []string {
	full, _ := json.Marshal(Payload{ShareHosts: true, EgressHosts: map[string]Traffic{"x": {}}, TimelineP50MS: map[string]int64{"x": 0},
		TimelineP95MS: map[string]int64{"x": 0}, Cache: map[string]CacheTotals{"x": {}}, Doctor: map[string]map[string]int64{"x": nil}, UptimeS: 1,
		CrashReports: true, Crashes: []Crash{{}}, FamilySizes: map[string]map[string]Family{"x": nil}, Capacity: map[string]map[string]CapacityModes{"x": nil}})
	var known map[string]json.RawMessage
	_ = json.Unmarshal(full, &known)
	var out []string
	for _, k := range slices.Sorted(maps.Keys(all)) {
		if known[k] == nil {
			out = append(out, k)
		}
	}
	return out
}

// facts are the values of a payload. A group with no value is not in it.
func (p Payload) facts() []Fact {
	var out []Fact
	add := func(name, value string) {
		if value != "" {
			out = append(out, Fact{name, value})
		}
	}
	count := func(name string, n int64) {
		if n > 0 {
			add(name, thousands(n))
		}
	}
	add("Random install ID", p.InstallID)
	add("Version", p.Version)
	if p.Licensed {
		add("License", "yes")
	}
	place := p.Provider
	if p.RegionCount > 0 {
		place = strings.TrimPrefix(place+", "+plural.N(int(p.RegionCount), "region", "regions"), ", ")
	}
	add("Provider", place)
	add("Runtimes", strings.ReplaceAll(p.RuntimeSet, ",", ", "))
	switch {
	case p.JobsMonth > 0:
		add("Jobs", thousands(p.JobsDay)+" on the day, "+thousands(p.JobsMonth)+" in the month")
	case p.JobsDay > 0:
		add("Jobs", thousands(p.JobsDay)+" on the day")
	}
	if p.LaunchP50MS > 0 {
		add("VM start request", fmt.Sprintf("median %s, 95 %% under %s", secs(p.LaunchP50MS), secs(p.LaunchP95MS)))
	}
	if ms := slices.Collect(maps.Keys(p.TimelineP50MS)); len(ms) > 0 {
		add("Start times", "the median times of "+plural.N(len(ms), "part", "parts")+" of a job, from its creation to the delete of the VM")
	}
	var spot, demand, sum int64
	for _, f := range p.Families {
		spot, demand = spot+f.Spot, demand+f.OnDemand
	}
	if spot+demand > 0 {
		add("VMs", thousands(spot)+" spot, "+thousands(demand)+" on-demand")
	}
	for _, rs := range p.Events {
		for _, n := range rs {
			sum += n
		}
	}
	if sum > 0 {
		add("Events", thousands(sum)+" of "+plural.N(len(p.Events), "type", "types"))
	}
	var look, hits int64
	for _, c := range p.Cache {
		look, hits = look+c.Lookups, hits+c.Hits
	}
	if look > 0 {
		add("Cache", fmt.Sprintf("%s lookups, %s hits", thousands(look), thousands(hits)))
	}
	by := map[string]int64{}
	for _, rs := range p.Doctor {
		for st, n := range rs {
			by[strings.ToUpper(st)] += n
		}
	}
	var checks []string
	for _, st := range slices.Sorted(maps.Keys(by)) {
		if by[st] > 0 {
			checks = append(checks, thousands(by[st])+" "+st)
		}
	}
	add("Checks", strings.Join(checks, ", "))
	if len(p.Capacity) > 0 {
		add("Spot capacity", "counts of "+plural.N(len(p.Capacity), "region", "regions"))
	}
	if p.UptimeS > 0 {
		add("Controller uptime", uptime(p.UptimeS))
	}
	count("Outbound host names", int64(len(p.EgressHosts)))
	count("Crash reports", int64(len(p.Crashes)))
	return out
}

// uptime writes 3 h or 25 min.
func uptime(s int64) string {
	if s >= 2*3600 {
		return thousands(s/3600) + " h"
	}
	return strconv.FormatInt(s/60, 10) + " min"
}

// MinuteText is a time for a person: 23 Dec 2026, 14:05 UTC.
func MinuteText(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04 UTC") }

func secs(ms int64) string { return strconv.FormatFloat(float64(ms)/1000, 'f', 1, 64) + " s" }

// thousands writes 12,345.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
