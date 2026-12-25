// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"encoding/json"
	"reflect"
	"strings"
	"time"
)

// InputSchema is the JSON schema of the parameters.
func InputSchema(ps []Param) map[string]any {
	props := map[string]any{}
	var req []string
	for _, p := range ps {
		m := map[string]any{"type": p.Type, "description": p.Description}
		if len(p.Enum) > 0 {
			m["enum"] = p.Enum
		}
		if p.Type == Integer {
			m["minimum"], m["maximum"] = p.Min, p.Max
		}
		if p.Default != "" {
			m["default"] = p.Default
			if p.Type != String {
				m["default"] = json.RawMessage(p.Default)
			}
		}
		props[p.Name] = m
		if p.Required {
			req = append(req, p.Name)
		}
	}
	out := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(req) > 0 {
		out["required"] = req
	}
	return out
}

// EnvelopeSchema is the JSON schema of an answer. data is the schema of its
// data.
func EnvelopeSchema(data map[string]any) map[string]any {
	str, yes := map[string]any{"type": "string"}, map[string]any{"type": "boolean"}
	return map[string]any{"type": "object", "required": []string{"api", "api_version", "install", "provenance", "suspicious_content", "data"},
		"properties": map[string]any{"api": str, "api_version": str, "install": str, "suspicious_content": yes, "provenance": map[string]any{"type": "object"}, "data": data}}
}

var timeType, rawType = reflect.TypeFor[time.Time](), reflect.TypeFor[json.RawMessage]()

// SchemaOf is the JSON schema of the type of v. It knows the types that the
// results use.
func SchemaOf(v any) map[string]any {
	if v == nil {
		return map[string]any{"type": "object"}
	}
	return schemaOf(reflect.TypeOf(v), 0)
}

func schemaOf(t reflect.Type, depth int) map[string]any {
	if t == timeType {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	if depth > 12 || t == rawType {
		return map[string]any{} // a type that has itself, or each JSON value
	}
	switch t.Kind() {
	case reflect.Pointer:
		return schemaOf(t.Elem(), depth+1)
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		// A nil slice is null.
		return map[string]any{"type": []string{"array", "null"}, "items": schemaOf(t.Elem(), depth+1)}
	case reflect.Map:
		return map[string]any{"type": []string{"object", "null"}, "additionalProperties": schemaOf(t.Elem(), depth+1)}
	case reflect.Struct:
		props, req := map[string]any{}, []string{}
		fields(t, depth, props, &req)
		return map[string]any{"type": "object", "properties": props, "required": req}
	}
	return map[string]any{}
}

func fields(t reflect.Type, depth int, props map[string]any, req *[]string) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, opt, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			fields(f.Type, depth+1, props, req)
			continue
		}
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		props[name] = schemaOf(f.Type, depth+1)
		if !strings.Contains(opt, "omit") && f.Type.Kind() != reflect.Pointer {
			*req = append(*req, name)
		}
	}
}
