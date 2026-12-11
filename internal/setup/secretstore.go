// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package setup

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jobvm/cli/provider"
)

// SecretStore saves the App configs as a new value of a named secret in
// the Secrets port of the provider (GCP: a Secret Manager version). It
// implements AppsStore: the secret holds a JSON list of Apps.
type SecretStore struct {
	Secrets provider.Secrets
	Secret  string // the secret name, for example projects/P/secrets/S
}

// SaveApp implements Store. It writes one App (the old format).
func (s *SecretStore) SaveApp(ctx context.Context, cfg AppConfig) error {
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.Secrets.Write(ctx, s.Secret, b)
}

// SaveApps implements AppsStore. It writes the JSON list.
func (s *SecretStore) SaveApps(ctx context.Context, apps []AppConfig) error {
	b, err := EncodeAppConfigs(apps)
	if err != nil {
		return err
	}
	return s.Secrets.Write(ctx, s.Secret, b)
}

// LoadApps implements AppsStore. It reads the newest value. A secret
// with no value gives no Apps.
func (s *SecretStore) LoadApps(ctx context.Context) ([]AppConfig, error) {
	b, err := s.Secrets.Read(ctx, s.Secret)
	if errors.Is(err, provider.ErrSecretNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseAppConfigs(string(b))
}
