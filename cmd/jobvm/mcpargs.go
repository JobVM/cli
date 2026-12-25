// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// exactArgs checks the names in the arguments of a call against the schema:
// each name must be exactly a name of the schema, and only one time in its
// object. Go reads "Repo" also as "repo", and of two such names the last one
// counts. So two readers of the same arguments could see two repositories,
// and --exclude would check the wrong one. The values are not checked here.
func exactArgs(args json.RawMessage, schema map[string]any) error {
	if t := bytes.TrimSpace(args); len(t) == 0 || string(t) == "null" {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.UseNumber()
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return errors.New("want one JSON object")
	}
	if err := exactObject(d, schema); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("want one JSON object")
	}
	return nil
}

// exactObject reads an object after its "{". A schema without properties
// says nothing about the names.
func exactObject(d *json.Decoder, schema map[string]any) error {
	props, known := schema["properties"].(map[string]any)
	seen := map[string]bool{}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return errors.New("want one JSON object")
		}
		k, _ := t.(string)
		p, ok := props[k]
		if known && !ok {
			names := strings.Join(slices.Sorted(maps.Keys(props)), ", ")
			if names == "" {
				return fmt.Errorf("no parameter %.40q: it has no parameters", k)
			}
			return fmt.Errorf("no parameter %.40q: want %s", k, names)
		}
		if seen[k] {
			return fmt.Errorf("the parameter %.40q is there two times", k)
		}
		seen[k] = true
		sub, _ := p.(map[string]any)
		if err := exactValue(d, sub); err != nil {
			return err
		}
	}
	_, err := d.Token() // the "}"
	return err
}

func exactValue(d *json.Decoder, schema map[string]any) error {
	t, err := d.Token()
	if err != nil {
		return errors.New("want one JSON object")
	}
	switch t {
	case json.Delim('{'):
		return exactObject(d, schema)
	case json.Delim('['):
		items, _ := schema["items"].(map[string]any)
		for d.More() {
			if err := exactValue(d, items); err != nil {
				return err
			}
		}
		_, err = d.Token() // the "]"
	}
	return err
}
