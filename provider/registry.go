// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The component registry. A component is one implementation of one kind
// (the design notes). A package registers its components in
// init(); a binary includes the package with a blank import.

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

// Kind is a component kind.
type Kind string

// The component kinds of the design notes. KindProvider is a
// preset: a default choice for each kind (see Factory).
const (
	KindProvider    Kind = "provider"
	KindForge       Kind = "forge"
	KindCredentials Kind = "credentials"
	KindIntake      Kind = "intake"
	KindCompute     Kind = "compute"
	KindSizer       Kind = "sizer"
	KindQueue       Kind = "queue"
	KindScheduler   Kind = "scheduler"
	KindSecrets     Kind = "secrets"
	KindBlobStore   Kind = "blobstore"
	KindTelemetry   Kind = "telemetry"
	KindLicense     Kind = "license"
	KindConsole     Kind = "console"
	KindDoctor      Kind = "doctor"
)

// ComponentFactory builds one component from the configuration. The
// result must implement the port of its kind (Queue for KindQueue, ...).
type ComponentFactory func(ctx context.Context, d Deps) (any, error)

// Health is the optional health report of a component.
type Health interface {
	Health(ctx context.Context) Result
}

// Doctorer is the optional list of checks of a component. The jobvm CLI
// and the console run them. A check never shows a secret value.
type Doctorer interface {
	Doctor() []Check
}

var (
	regMu    sync.RWMutex
	registry = map[Kind]map[string]any{}
)

// Register makes a component available by kind and name. The factory type
// depends on the kind: Factory for KindProvider, func() Doctor for
// KindDoctor, ComponentFactory for the other kinds. Register panics when
// the name is taken or the factory is nil, as database/sql does.
func Register(kind Kind, name string, factory any) {
	regMu.Lock()
	defer regMu.Unlock()
	if factory == nil {
		panic(fmt.Sprintf("provider: Register %s/%s with a nil factory", kind, name))
	}
	switch kind {
	case KindProvider:
		if _, ok := factory.(Factory); !ok {
			panic(fmt.Sprintf("provider: Register %s/%s: the factory must be a provider.Factory, not %T", kind, name, factory))
		}
	case KindDoctor:
		if _, ok := factory.(func() Doctor); !ok {
			panic(fmt.Sprintf("provider: Register %s/%s: the factory must be a func() provider.Doctor, not %T", kind, name, factory))
		}
	case KindCost:
		if _, ok := factory.(CostFactory); !ok {
			panic(fmt.Sprintf("provider: Register %s/%s: the factory must be a provider.CostFactory, not %T", kind, name, factory))
		}
	case KindConsoleDB:
		if _, ok := factory.(ConsoleDBFactory); !ok {
			panic(fmt.Sprintf("provider: Register %s/%s: the factory must be a provider.ConsoleDBFactory, not %T", kind, name, factory))
		}
	case KindJobFiles:
		if _, ok := factory.(JobFilesFactory); !ok {
			panic(fmt.Sprintf("provider: Register %s/%s: the factory must be a provider.JobFilesFactory, not %T", kind, name, factory))
		}
	default:
		if _, ok := factory.(ComponentFactory); !ok {
			panic(fmt.Sprintf("provider: Register %s/%s: the factory must be a provider.ComponentFactory, not %T", kind, name, factory))
		}
	}
	m := registry[kind]
	if m == nil {
		m = map[string]any{}
		registry[kind] = m
	}
	if _, dup := m[name]; dup {
		panic(fmt.Sprintf("provider: Register called twice for %s/%s", kind, name))
	}
	m[name] = factory
}

// Lookup returns the factory of a component.
func Lookup(kind Kind, name string) (any, error) {
	regMu.RLock()
	defer regMu.RUnlock()
	f, ok := registry[kind][name]
	if !ok {
		return nil, fmt.Errorf("%s %q is not in this binary; available: %v", kind, name, namesLocked(kind))
	}
	return f, nil
}

// Names returns the registered names of a kind, sorted.
func Names(kind Kind) []string {
	regMu.RLock()
	defer regMu.RUnlock()
	return namesLocked(kind)
}

func namesLocked(kind Kind) []string {
	out := make([]string, 0, len(registry[kind]))
	for n := range registry[kind] {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// LookupProvider returns the preset factory of a provider.
func LookupProvider(name string) (Factory, error) {
	f, err := Lookup(KindProvider, name)
	if err != nil {
		return nil, err
	}
	return f.(Factory), nil
}

// NewComponent builds a registered component of a kind other than
// KindProvider and KindDoctor.
func NewComponent(ctx context.Context, kind Kind, name string, d Deps) (any, error) {
	f, err := Lookup(kind, name)
	if err != nil {
		return nil, err
	}
	cf, ok := f.(ComponentFactory)
	if !ok {
		return nil, fmt.Errorf("%s %q is not a component factory", kind, name)
	}
	c, err := cf(ctx, d)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", kind, name, err)
	}
	return c, nil
}
