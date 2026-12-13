// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// Delivery is one webhook delivery of the GitHub App.
type Delivery struct {
	ID          int64     `json:"id"`
	GUID        string    `json:"guid"`
	DeliveredAt time.Time `json:"delivered_at"`
	Redelivery  bool      `json:"redelivery"`
	StatusCode  int       `json:"status_code"`
	Event       string    `json:"event"`
	Action      string    `json:"action"`
}

// appClient returns a client that authenticates as the App itself (JWT).
func (a *App) appClient() (*Client, error) {
	jwt, err := a.JWT()
	if err != nil {
		return nil, err
	}
	return a.jwtClient(jwt), nil
}

// MaxDeliveries is the largest list that Deliveries returns: 10 pages of
// 100. GitHub gives the newest delivery first. When the list has this
// length, older deliveries of the window can be missing.
const MaxDeliveries = DeliveryPages * DeliveryPageSize

// DeliveryPages is the page limit of Deliveries, and DeliveryPageSize is
// the page size (the GitHub maximum).
const (
	DeliveryPages    = 10
	DeliveryPageSize = 100
)

// Deliveries returns the App webhook deliveries newer than since (at most
// MaxDeliveries).
func (a *App) Deliveries(ctx context.Context, since time.Time) ([]Delivery, error) {
	r, err := a.ReadDeliveries(ctx, "", since, DeliveryPages)
	return r.Deliveries, err
}

// DeliveryRead is the result of ReadDeliveries.
type DeliveryRead struct {
	// Deliveries are the deliveries that are not older than since,
	// newest first.
	Deliveries []Delivery
	// Next is the cursor of the next page when the read stopped at the
	// page limit before it got to since (the list is cut). A later read
	// can continue there. Else Next is empty.
	Next string
	// Pages is the count of list calls.
	Pages int
}

// ReadDeliveries reads the App webhook deliveries, newest first. It starts
// at cursor (empty: the newest delivery), reads at most pages pages, and
// stops after the first page that has a delivery older than since.
func (a *App) ReadDeliveries(ctx context.Context, cursor string, since time.Time, pages int) (DeliveryRead, error) {
	var r DeliveryRead
	c, err := a.appClient()
	if err != nil {
		return r, err
	}
	for r.Pages < pages {
		path := fmt.Sprintf("/app/hook/deliveries?per_page=%d", DeliveryPageSize)
		if cursor != "" {
			path += "&cursor=" + cursor // as in the Link header (encoded)
		}
		var batch []Delivery
		r.Pages++
		next, err := c.doPage(ctx, path, &batch)
		if err != nil {
			return DeliveryRead{Pages: r.Pages}, err
		}
		old := false
		for _, d := range batch {
			if d.DeliveredAt.Before(since) {
				old = true
				continue
			}
			r.Deliveries = append(r.Deliveries, d)
		}
		if old || next == "" {
			return r, nil
		}
		cursor = next
	}
	r.Next = cursor
	return r, nil
}

// Redeliver asks GitHub to send a delivery again.
func (a *App) Redeliver(ctx context.Context, id int64) error {
	c, err := a.appClient()
	if err != nil {
		return err
	}
	return c.do(ctx, 0, http.MethodPost, fmt.Sprintf("/app/hook/deliveries/%d/attempts", id), nil, nil)
}

// Retryable tells if a second delivery can get another answer than a
// delivery with the status code: no answer (0, for example a timeout), 401
// (the secret can change), 408, 429 or 5xx. The controller answers a
// policy refusal (403), bad JSON (400) and the other 4xx codes for each
// delivery of the same payload.
func Retryable(code int) bool {
	return code == 0 || code == http.StatusUnauthorized || code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests || code >= 500
}

// Failed is one GUID that FailedDeliveries picks: the newest delivery
// ID of the GUID, and the count of its deliveries in the list.
type Failed struct {
	GUID  string
	ID    int64
	Tries int
}

// FailedDeliveries picks the workflow_job GUIDs whose deliveries in ds
// have no 2xx answer and whose newest delivery has a Retryable status
// code. The order is the order of the first delivery of each GUID in ds.
func FailedDeliveries(ds []Delivery) []Failed {
	return failedOf(ds, "workflow_job")
}

// failedOf is FailedDeliveries for the deliveries of one event.
func failedOf(ds []Delivery, event string) []Failed {
	type info struct {
		ok    bool
		tries int
		last  Delivery
	}
	by := map[string]*info{}
	var order []string
	for _, d := range ds {
		if d.Event != event {
			continue
		}
		in, seen := by[d.GUID]
		if !seen {
			in = &info{}
			by[d.GUID] = in
			order = append(order, d.GUID)
		}
		in.tries++
		if d.StatusCode >= 200 && d.StatusCode < 300 {
			in.ok = true
		}
		if d.DeliveredAt.After(in.last.DeliveredAt) || in.tries == 1 {
			in.last = d
		}
	}
	var out []Failed
	for _, g := range order {
		in := by[g]
		if !in.ok && Retryable(in.last.StatusCode) {
			out = append(out, Failed{GUID: g, ID: in.last.ID, Tries: in.tries})
		}
	}
	return out
}

// FailedToRetry picks the deliveries to send again: the FailedDeliveries
// with fewer than maxTries deliveries in ds. It returns the newest delivery
// ID of each GUID.
func FailedToRetry(ds []Delivery, maxTries int) []int64 {
	var out []int64
	for _, f := range FailedDeliveries(ds) {
		if f.Tries < maxTries {
			out = append(out, f.ID)
		}
	}
	return out
}

// RedeliverPings asks GitHub to send again each failed ping webhook of the
// App that is not older than since. It returns the count of redelivered
// pings. GitHub sends the ping when the owner creates the App, often
// before the controller saved the App and its webhook secret. The
// controller then answers 401 to the ping. A ping carries no job, but the
// failed delivery stays in the App settings.
func (a *App) RedeliverPings(ctx context.Context, since time.Time) (int, error) {
	r, err := a.ReadDeliveries(ctx, "", since, 1)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, f := range failedOf(r.Deliveries, "ping") {
		if err := a.Redeliver(ctx, f.ID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
