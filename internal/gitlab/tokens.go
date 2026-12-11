// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

// The token store in a secret store (phase 2 of
// docs/design/gitlab-runners-2026-11.md). GitLab shows a runner
// authentication token once, so JobVM keeps it: one secret for each tag
// set runner. On GCP the store is Secret Manager, and the controller
// service account makes the secrets. Terraform (gitlab.tf) grants the
// read, write and delete permissions only on the secrets whose ID starts
// with the token secret prefix.
//
// No text of this file puts a token into an error, a log line or an
// event.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/jobvm/cli/provider"
)

// StoreKey returns the token store key of a runner: the runner name and
// its target. One tag set can have one runner in each group and in each
// project outside the groups, and each runner has its own token.
func StoreKey(name string, typ RunnerType, ref string) string {
	return name + "|" + string(typ) + "|" + ref
}

// TokenLabelKind is the value of the label jobvm-kind on a token secret.
const TokenLabelKind = "gitlab-runner-token"

// secretPrefixRE is the form of a token secret prefix. A Secret Manager
// ID has the characters [A-Za-z0-9_-]; the hash adds 24 characters.
var secretPrefixRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,200}$`)

// ValidSecretPrefix tells if p can be a token secret prefix.
func ValidSecretPrefix(p string) bool { return secretPrefixRE.MatchString(p) }

// TokenSecretID returns the secret ID of a store key: the prefix and 24
// hex characters of the SHA-256 of the key. The CLI and the doctor use
// the same function, so they find the secret with no token access.
func TokenSecretID(prefix, key string) string {
	h := sha256.Sum256([]byte(key))
	return prefix + hex.EncodeToString(h[:12])
}

// SecretTokens is a TokenStore in a secret store: one secret for each
// store key. The secret value is JSON with the key, the runner ID and the
// token. Each Put adds a new value.
type SecretTokens struct {
	Store provider.SecretAdmin
	// Prefix is the start of each secret ID (Terraform: NAME_gitlab-runner-).
	Prefix string
	// Labels go on each new secret. jobvm-kind is always set.
	Labels map[string]string
}

var _ TokenStore = (*SecretTokens)(nil)

type tokenValue struct {
	Key      string `json:"key"`
	RunnerID int64  `json:"runner_id"`
	Token    string `json:"token"`
}

func (s *SecretTokens) id(key string) string { return TokenSecretID(s.Prefix, key) }

// Get implements TokenStore. A missing secret, or a secret with no
// value, gives ok false.
func (s *SecretTokens) Get(ctx context.Context, key string) (int64, string, bool, error) {
	b, err := s.Store.Read(ctx, s.id(key))
	if errors.Is(err, provider.ErrSecretNotFound) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, fmt.Errorf("gitlab: read the token secret %s: %w", s.id(key), err)
	}
	var v tokenValue
	// The decode error is not wrapped: its text can show a part of the value.
	if json.Unmarshal(b, &v) != nil {
		return 0, "", false, fmt.Errorf("gitlab: the token secret %s has a value that is not JSON", s.id(key))
	}
	if v.Key != "" && v.Key != key {
		return 0, "", false, fmt.Errorf("gitlab: the token secret %s belongs to another runner", s.id(key))
	}
	return v.RunnerID, v.Token, v.Token != "", nil
}

// Put implements TokenStore. It makes the secret when it does not exist,
// then adds the value.
func (s *SecretTokens) Put(ctx context.Context, key string, runnerID int64, token string) error {
	id := s.id(key)
	labels := map[string]string{"jobvm-kind": TokenLabelKind}
	for k, v := range s.Labels {
		labels[k] = v
	}
	if err := s.Store.Create(ctx, id, labels); err != nil && !errors.Is(err, provider.ErrSecretExists) {
		return fmt.Errorf("gitlab: make the token secret %s: %w", id, err)
	}
	b, err := json.Marshal(tokenValue{Key: key, RunnerID: runnerID, Token: token})
	if err != nil {
		return err
	}
	if err := s.Store.Write(ctx, id, b); err != nil {
		return fmt.Errorf("gitlab: write the token secret %s: %w", id, err)
	}
	return nil
}

// Delete implements TokenStore. It deletes the secret.
func (s *SecretTokens) Delete(ctx context.Context, key string) error {
	if err := s.Store.Delete(ctx, s.id(key)); err != nil {
		return fmt.Errorf("gitlab: delete the token secret %s: %w", s.id(key), err)
	}
	return nil
}
