// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// The webhooks of GitHub: the headers, the signature check and the decode
// of the payload. The server and Forge.ParseWebhook both use OpenWebhook,
// so a GitHub webhook has one parse path.

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jobvm/cli/provider"
)

// The headers of a webhook delivery.
const (
	HeaderEvent     = "X-GitHub-Event"
	HeaderDelivery  = "X-GitHub-Delivery"
	HeaderSignature = "X-Hub-Signature-256"
)

// The events that JobVM reads.
const (
	EventWorkflowJob       = "workflow_job"
	EventWorkflowRun       = "workflow_run"
	EventPush              = "push"
	EventInstallation      = "installation"
	EventInstallationRepos = "installation_repositories"
)

// Webhook is one webhook with a valid signature. Only OpenWebhook makes
// one. The payload is decoded on demand: the server gives no error for a
// broken payload of an event that it does not read.
type Webhook struct {
	ID    string // the delivery ID of GitHub
	Event string // the event name, for example EventWorkflowJob
	body  []byte
}

// OpenWebhook checks the signature of a webhook. A bad signature gives
// provider.ErrBadSignature, and no other error is possible.
func OpenWebhook(h http.Header, body, secret []byte) (*Webhook, error) {
	if !VerifySignature(secret, body, h.Get(HeaderSignature)) {
		return nil, provider.ErrBadSignature
	}
	return &Webhook{ID: h.Get(HeaderDelivery), Event: h.Get(HeaderEvent), body: body}, nil
}

// WorkflowJob decodes the payload of a "workflow_job" event.
func (d *Webhook) WorkflowJob() (*WorkflowJobEvent, error) { return decode[WorkflowJobEvent](d) }

// WorkflowRun decodes the payload of a "workflow_run" event.
func (d *Webhook) WorkflowRun() (*WorkflowRunEvent, error) { return decode[WorkflowRunEvent](d) }

// Push decodes the payload of a "push" event.
func (d *Webhook) Push() (*PushEvent, error) { return decode[PushEvent](d) }

// Installation decodes the payload of an "installation" or an
// "installation_repositories" event.
func (d *Webhook) Installation() (*InstallationEvent, error) { return decode[InstallationEvent](d) }

func decode[T any](d *Webhook) (*T, error) {
	var ev T
	if err := json.Unmarshal(d.body, &ev); err != nil {
		return nil, fmt.Errorf("github: webhook json: %w", err)
	}
	return &ev, nil
}
