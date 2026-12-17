// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package value

import (
	"encoding"
	"encoding/json"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// RenderOpts controls how a value is rendered to a string via Render.
type RenderOpts struct {
	// Short indicates whether the value should be rendered in a more
	// concise form suitable for table/short output (e.g. eliding an image
	// digest), rather than with full detail. The zero value renders with
	// full detail.
	Short bool

	// Quiet indicates the value is being rendered for quiet/scriptable
	// output, where a plain, minimal representation (e.g. a raw percentage
	// rather than a colored meter bar) is preferred over a rich
	// human-readable one.
	Quiet bool
}

// Renderer is implemented by types that want to customize their textual
// representation based on the requested verbosity, e.g. hiding an image
// digest when rendered in short/table form, but including it in long/detail
// form.
type Renderer interface {
	Render(opts RenderOpts) (string, error)
}

// Unit is implemented by values whose JSON form is a number in a fixed unit,
// such as "bytes", whatever their text form is.
type Unit interface {
	Unit() string
}

func Render(value any, opt RenderOpts) (string, error) {
	if value == nil {
		return "", nil
	}

	// Check for nil pointers before checking for interfaces
	// because a nil pointer to a type that implements an interface
	// will pass the interface check but panic when calling methods
	v := reflect.ValueOf(value)
	if v.Kind() == reflect.Pointer && v.IsNil() {
		return "", nil
	}

	if value, ok := value.(Renderer); ok {
		return value.Render(opt)
	}
	if value, ok := value.(fmt.Stringer); ok {
		return value.String(), nil
	}
	if value, ok := value.(encoding.TextMarshaler); ok {
		dt, err := value.MarshalText()
		return string(dt), err
	}

	switch v.Kind() {
	case reflect.Pointer:
		return Render(v.Elem().Interface(), opt)
	case reflect.String:
		return v.String(), nil
	case reflect.Slice, reflect.Array:
		var result []string
		for i := range v.Len() {
			val := v.Index(i)
			valStr, err := Render(val.Interface(), opt)
			if err != nil {
				return "", err
			}
			if val.Kind() == reflect.String {
				valStr = strconv.Quote(valStr)
			}
			result = append(result, valStr)
		}
		if len(result) == 0 {
			return "", nil
		}
		return "[" + strings.Join(result, ", ") + "]", nil
	case reflect.Map:
		var result []string
		for _, key := range v.MapKeys() {
			val := v.MapIndex(key)
			keyStr, err := Render(key.Interface(), opt)
			if err != nil {
				return "", err
			}
			valStr, err := Render(val.Interface(), opt)
			if err != nil {
				return "", err
			}
			result = append(result, fmt.Sprintf("%s=%s", keyStr, valStr))
		}
		slices.Sort(result)
		return strings.Join(result, ", "), nil
	case reflect.Struct:
		var result []string
		for path, leaf := range walkFields(v, "") {
			str, err := Render(leaf.Interface(), opt)
			if err != nil {
				return "", err
			}
			if str == "" {
				continue
			}
			result = append(result, fmt.Sprintf("%s=%s", path, str))
		}
		return strings.Join(result, ", "), nil
	default:
		return fmt.Sprintf("%v", value), nil
	}
}

var (
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
	stringer      = reflect.TypeFor[fmt.Stringer]()
	renderer      = reflect.TypeFor[Renderer]()
)

// walkFields gives each leaf field of struct v with its dotted key, and each
// map entry as one leaf. Parse can then read the rendered nested fields back.
func walkFields(v reflect.Value, prefix string) iter.Seq2[string, reflect.Value] {
	return func(yield func(string, reflect.Value) bool) {
		for field := range namedFields(v) {
			path := prefix + field.Name
			if field.implements(renderer, stringer, textMarshaler) {
				if !yield(path, field.Value) {
					return
				}
				continue
			}
			if sub, ok := field.structValue(false); ok {
				for path, leaf := range walkFields(sub, path+".") {
					if !yield(path, leaf) {
						return
					}
				}
				continue
			}
			if m := field.Value; m.Kind() == reflect.Map && m.Type().Key().Kind() == reflect.String {
				if !dottable(m) {
					if b, err := json.Marshal(m.Interface()); err == nil {
						if !yield(path, reflect.ValueOf(string(b))) {
							return
						}
						continue
					}
				}
				keys := m.MapKeys()
				slices.SortFunc(keys, func(a, b reflect.Value) int {
					return strings.Compare(a.String(), b.String())
				})
				for _, key := range keys {
					if !yield(path+"."+key.String(), m.MapIndex(key)) {
						return
					}
				}
				continue
			}
			if !yield(path, field.Value) {
				return
			}
		}
	}
}

// dottable reports if Parse reads back each entry of map m as one key.K=V pair.
func dottable(m reflect.Value) bool {
	for it := m.MapRange(); it.Next(); {
		if strings.ContainsAny(it.Key().String(), ",=") {
			return false
		}
		v, err := Render(it.Value().Interface(), RenderOpts{})
		if err != nil || v == "" || v != strings.TrimSpace(v) ||
			strings.Contains(v, ",") || strings.ContainsAny(v[:1], `{["`) {
			return false
		}
	}
	return true
}
