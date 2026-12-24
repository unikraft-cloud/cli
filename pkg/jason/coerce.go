// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package jason

import (
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// literal is a '=' value, which is a string unless its target type says
// otherwise.
type literal string

// coerce converts every literal in node into the JSON type its destination in
// t expects, leaving it a string when t doesn't know better.
func coerce(node any, t reflect.Type) any {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch n := node.(type) {
	case literal:
		return coerceLiteral(string(n), t)
	case map[string]any:
		for k, v := range n {
			typ, _ := keyType(t, k)
			n[k] = coerce(v, typ)
		}
	case []any:
		var elem reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			elem = t.Elem()
		}
		for i, v := range n {
			n[i] = coerce(v, elem)
		}
	}
	return node
}

func coerceLiteral(s string, t reflect.Type) any {
	if t == nil {
		return s
	}
	if unmarshalsItself(t) {
		return s
	}
	switch t.Kind() {
	case reflect.Bool:
		if b, err := strconv.ParseBool(s); err == nil {
			return b
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		if isJSONNumber(s) {
			return json.Number(s)
		}
	}
	return s
}

func unmarshalsItself(t reflect.Type) bool {
	ptr := reflect.PointerTo(t)
	return ptr.Implements(reflect.TypeFor[json.Unmarshaler]()) || ptr.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
}

func isJSONNumber(s string) bool {
	return s != "" && (s[0] == '-' || (s[0] >= '0' && s[0] <= '9')) && json.Valid([]byte(s))
}

// validate returns an error for the first object key in node that has no
// field in its destination struct in t, which encoding/json would drop, or
// literal that can't be the bool or number its destination wants.
func validate(node any, t reflect.Type, path string) error {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch n := node.(type) {
	case literal:
		if _, ok := coerceLiteral(string(n), t).(string); !ok || t == nil || unmarshalsItself(t) {
			return nil
		}
		path = strings.TrimPrefix(path, ".")
		switch t.Kind() {
		case reflect.Bool:
			return fmt.Errorf("%s: expected true or false, got %q", path, n)
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
			reflect.Float32, reflect.Float64:
			return fmt.Errorf("%s: expected a number, got %q", path, n)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(n)) {
			typ, ok := keyType(t, k)
			if !ok {
				return fmt.Errorf("unknown field %q", strings.TrimPrefix(path+"."+k, "."))
			}
			if err := validate(n[k], typ, path+"."+k); err != nil {
				return err
			}
		}
	case []any:
		if t == nil || (t.Kind() != reflect.Slice && t.Kind() != reflect.Array) {
			return nil
		}
		for i, v := range n {
			if err := validate(v, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// KnownKey reports whether key is a field of t, or of the element of a slice
// or pointer t. Any key is known for a map, or for a type that isn't a struct.
func KnownKey(t reflect.Type, key string) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	_, ok := keyType(t, key)
	return ok
}

// keyType returns the type that key decodes into within t, following
// encoding/json's field naming. The type is nil when unknown, and ok is false
// only when t is a struct without that field.
func keyType(t reflect.Type, key string) (typ reflect.Type, ok bool) {
	if t == nil {
		return nil, true
	}
	switch t.Kind() {
	case reflect.Map:
		return t.Elem(), true
	case reflect.Struct:
	default:
		return nil, true
	}

	var folded reflect.Type
	foundFolded := false
	for _, f := range reflect.VisibleFields(t) {
		if f.Anonymous && f.Tag.Get("json") == "" && f.Type.Kind() == reflect.Struct {
			continue
		}
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		typ := f.Type
		if slices.Contains(strings.Split(opts, ","), "string") {
			// The ",string" option wants the number quoted.
			typ = nil
		}
		if name == key {
			return typ, true
		}
		if !foundFolded && strings.EqualFold(name, key) {
			folded, foundFolded = typ, true
		}
	}
	return folded, foundFolded
}
