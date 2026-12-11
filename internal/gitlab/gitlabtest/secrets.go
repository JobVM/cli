// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlabtest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jobvm/cli/provider"
)

// Secrets is a fake secret store with secrets and versions, as Secret
// Manager has them (provider.SecretAdmin). Write to a missing secret is
// an error, as in Secret Manager.
type Secrets struct {
	mu       sync.Mutex
	versions map[string][][]byte
	labels   map[string]map[string]string
	// Calls counts the calls by method name.
	Calls map[string]int
}

var _ provider.SecretAdmin = (*Secrets)(nil)

// NewSecrets returns an empty fake store.
func NewSecrets() *Secrets {
	return &Secrets{versions: map[string][][]byte{}, labels: map[string]map[string]string{}, Calls: map[string]int{}}
}

// Create implements provider.SecretAdmin.
func (s *Secrets) Create(_ context.Context, name string, labels map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls["Create"]++
	if _, ok := s.versions[name]; ok {
		return fmt.Errorf("%w: %s", provider.ErrSecretExists, name)
	}
	s.versions[name] = nil
	s.labels[name] = maps.Clone(labels)
	return nil
}

// Delete implements provider.SecretAdmin.
func (s *Secrets) Delete(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls["Delete"]++
	delete(s.versions, name)
	delete(s.labels, name)
	return nil
}

// Read implements provider.Secrets.
func (s *Secrets) Read(_ context.Context, name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls["Read"]++
	v := s.versions[name]
	if len(v) == 0 {
		return nil, fmt.Errorf("%w: %s", provider.ErrSecretNotFound, name)
	}
	return slices.Clone(v[len(v)-1]), nil
}

// Write implements provider.Secrets.
func (s *Secrets) Write(_ context.Context, name string, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls["Write"]++
	v, ok := s.versions[name]
	if !ok {
		return fmt.Errorf("fake secrets: %s: secret not found", name)
	}
	s.versions[name] = append(v, slices.Clone(value))
	return nil
}

// Names returns the names of the secrets, sorted.
func (s *Secrets) Names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.versions))
}

// HasValue tells if the secret exists and has a value. A secret with no
// value (its version write failed) gives false, as on GCP
// (provider.GitLabInstall.TokenSecretHasValue).
func (s *Secrets) HasValue(_ context.Context, name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.versions[name]) > 0, nil
}

// Labels returns the labels of a secret.
func (s *Secrets) Labels(name string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.labels[name])
}

// Versions returns the number of values of a secret.
func (s *Secrets) Versions(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.versions[name])
}
