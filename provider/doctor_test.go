// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"testing"
)

type nopDoctor struct{}

func (nopDoctor) Discover(context.Context, DoctorOptions) (*Install, []Check, error) {
	return &Install{Provider: "nop"}, nil, nil
}

func TestRegistry(t *testing.T) {
	keepRegistry(t)
	RegisterDoctor("nop-test", func() Doctor { return nopDoctor{} })
	d, err := NewDoctor("nop-test")
	if err != nil {
		t.Fatal(err)
	}
	if inst, _, _ := d.Discover(context.Background(), DoctorOptions{}); inst.Provider != "nop" {
		t.Fatal("wrong doctor")
	}
	if _, err := NewDoctor("missing"); err == nil {
		t.Fatal("missing provider: want an error")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a second registration must panic")
		}
	}()
	RegisterDoctor("nop-test", func() Doctor { return nopDoctor{} })
}
