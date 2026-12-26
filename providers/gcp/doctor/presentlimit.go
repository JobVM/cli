// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
)

// PresentLimits holds what JobVM knows about the limits of the project now:
// the live reads, the stored reads of the forecast and of the quota view,
// and the quota requests with their granted values. Decide is the only
// place that decides if the doctor, "jobvm quota request" or the console
// can show the command of a quota request.
type PresentLimits struct {
	limits map[QuotaKey]readLimit
	prefs  []QuotaPref // the newest first
}

// A stored limit that is older than maxLimitAge is not the present limit.
// The controller reads the limits of the forecast each hour. When the read
// of the quota requests failed, nothing tells about a newer grant: then
// maxLimitAgeNoPrefs applies.
const (
	maxLimitAge        = 24 * time.Hour
	maxLimitAgeNoPrefs = 2 * time.Hour
)

type readLimit struct {
	value float64
	read  time.Time
	live  bool // read in this run: newer than each stored read and each grant
}

// NewPresentLimits returns the limits of the two stored reads. For a quota
// in both, the newer read counts. A read that is too old (maxLimitAge) does
// not count: the limit can be larger now. prefErr is the error of the read
// of prefs. An empty snapshot is correct.
func NewPresentLimits(prefs []QuotaPref, prefErr error, fc quotaforecast.Snapshot, view quotawire.Snapshot, now time.Time) *PresentLimits {
	p := &PresentLimits{limits: map[QuotaKey]readLimit{}, prefs: prefs}
	maxAge := maxLimitAge
	if prefErr != nil {
		maxAge = maxLimitAgeNoPrefs
	}
	add := func(limits []quotaforecast.Limit, read time.Time) {
		if now.Sub(read) > maxAge {
			return
		}
		for _, l := range limits {
			p.add(KeyForMetric(l.Region, l.Metric), readLimit{value: l.Limit, read: read})
		}
	}
	add(fc.Limits, fc.Read)
	add(view.Limits, view.Read)
	return p
}

// AddLive adds a limit that this run read from Google.
func (p *PresentLimits) AddLive(k QuotaKey, limit float64) {
	p.add(k, readLimit{value: limit, live: true})
}

// add keeps the newer read; with the same time, the larger limit.
func (p *PresentLimits) add(k QuotaKey, l readLimit) {
	if noLimit(l.value) {
		l.value = math.Inf(1)
	}
	old, ok := p.limits[k]
	newer := l.read.After(old.read) || (l.read.Equal(old.read) && l.value > old.value)
	if l.live != old.live {
		newer = l.live
	}
	if !ok || newer {
		p.limits[k] = l
	}
}

// noLimit tells if Google writes the value for "no limit".
func noLimit(v float64) bool { return v < 0 || v > 1e15 }

// Decision tells what to show for a wanted quota request.
type Decision struct {
	// Request has the ID of the request that exists for the quota.
	Request QuotaRequest
	// Print: show the command. The present limit is known, is a real limit,
	// and is less than the wanted value. A command with a lower value could
	// lower the quota.
	Print bool
	// Note tells why there is no command.
	Note string
	// Pending is the ID of the request that waits for Google, or "".
	Pending string
	// Denied is the ID of the request that Google denied for this value or a
	// smaller one, or "". The same request again does not help.
	Denied string
	// Unknown: no read has the present limit.
	Unknown bool
}

// unknownLimit is the note for a quota with no known present limit.
const unknownLimit = "present limit not known: look at it in the Cloud console first"

// Decide decides if the command of the request can be shown. A grant counts
// only when it is for the same region and dimension, and is newer than the
// read of the limit: an older grant can be larger than the limit now.
func (p *PresentLimits) Decide(q QuotaRequest) Decision {
	l, known := p.limits[q.Key]
	have := l.value
	if !known {
		have = math.Inf(-1)
	}
	var own *QuotaPref
	for i, r := range p.prefs {
		if r.Key() != q.Key {
			continue
		}
		if own == nil {
			own = &p.prefs[i]
		}
		if r.HasGranted && !l.live && r.UpdateTime.After(l.read) {
			if noLimit(r.Granted) {
				have = math.Inf(1)
			}
			have = max(have, r.Granted)
		}
	}
	d := Decision{Request: q}
	if own != nil {
		d.Request.PrefID, d.Request.Existing = own.ID, true
	}
	switch {
	case math.IsInf(have, 1):
		d.Note = fmt.Sprintf("no request for %s: it has no limit now", q.Key)
	case have >= q.Value:
		d.Note = fmt.Sprintf("no request for %s: the limit is %s now, and %s is not more", q.Key, num(have), num(q.Value))
	case own != nil && own.State() == "pending":
		d.Pending = own.ID
		d.Note = fmt.Sprintf("request %s: pending, asked %s for %s", own.ID, num(own.Preferred), q.Key)
	case own != nil && own.State() == "denied" && q.Value >= own.Preferred:
		d.Denied = own.ID
		d.Note = fmt.Sprintf("no request for %s: Google denied the request %s for %s; %s", q.Key, own.ID, num(own.Preferred), strings.Join(insteadOf(q.Key), ", or "))
	case !known:
		d.Unknown = true
		d.Note = unknownLimit
	default:
		d.Print = true
	}
	return d
}
