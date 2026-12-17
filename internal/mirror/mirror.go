// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package mirror

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/tidwall/gjson"
)

// Mirror copies data from source to destination using gjson path tags
// Supports nested structs, slices, and maps recursively.
func Mirror(source any, dest any) error {
	// type Dest struct {
	//     Field1 string `mirror:"path.to.field1"`
	//     Field2 int    `mirror:"path.to.field2"`
	//     Nested struct {
	//         SubField string `mirror:"path.to.nested.subfield"`
	//     }
	//     TopLevelField any `mirror:""`
	//     FromRoot string `mirror:"$.path.from.root"`
	//     IgnoredField string `mirror:"-"`
	// }
	//
	// The function will read the gjson paths from the `mirror` tags and
	// populate the dest struct fields with values from the source. A path
	// is relative to the source of the struct it is in, unless it starts
	// with $, which is the source that was passed to Mirror.

	sourceJSON, err := json.Marshal(source)
	if err != nil {
		return fmt.Errorf("failed to marshal source: %w", err)
	}
	sourceStr := string(sourceJSON)

	destVal := reflect.ValueOf(dest)
	for destVal.Kind() == reflect.Pointer {
		destVal = destVal.Elem()
	}

	pkgPath := destVal.Type().PkgPath()
	root := gjson.Parse(sourceStr)
	return mirrorer{root: root, pkgPath: pkgPath}.mirrorStruct(root, destVal)
}

type mirrorer struct {
	root    gjson.Result
	pkgPath string
}

func (m mirrorer) mirrorValue(source gjson.Result, dest reflect.Value) error {
	if !dest.IsValid() || !dest.CanSet() {
		return nil
	}
	if !source.Exists() {
		return nil
	}

	destType := dest.Type()
	switch dest.Kind() {
	case reflect.Struct:
		return m.mirrorStruct(source, dest)
	case reflect.Slice, reflect.Array:
		return m.mirrorSlice(source, dest)
	case reflect.Map:
		return m.mirrorMap(source, dest)
	case reflect.Pointer:
		if dest.IsNil() {
			dest.Set(reflect.New(destType.Elem()))
		}
		return m.mirrorValue(source, dest.Elem())
	}

	return nil
}

func (m mirrorer) mirrorStruct(source gjson.Result, dest reflect.Value) error {
	destType := dest.Type()
	if destType.PkgPath() != "" && destType.PkgPath() != m.pkgPath {
		return nil
	}
	for i := range destType.NumField() {
		source := source
		field := destType.Field(i)
		fieldVal := dest.Field(i)

		if !fieldVal.CanSet() {
			continue // Skip unexported fields
		}

		if path, ok := field.Tag.Lookup("mirror"); ok {
			if path == "-" {
				continue
			}

			if rest, ok := strings.CutPrefix(path, "$"); ok {
				source, path = m.root, strings.TrimPrefix(rest, ".")
			}
			if path != "" {
				source = source.Get(path)
			}

			if canSetFieldValue(field.Type, m.pkgPath) {
				ok, err := setFieldValue(source, fieldVal)
				if err != nil {
					return fmt.Errorf("field %s: %w", field.Name, err)
				}
				if ok {
					continue
				}
			}
		}

		if err := m.mirrorValue(source, fieldVal); err != nil {
			return fmt.Errorf("field %s: %w", field.Name, err)
		}
	}
	return nil
}

func (m mirrorer) mirrorSlice(source gjson.Result, destVal reflect.Value) error {
	if !source.Exists() {
		return nil
	}
	if !source.IsArray() {
		return nil
	}
	array := source.Array()

	if destVal.Kind() == reflect.Slice && destVal.IsNil() {
		destVal.Set(reflect.MakeSlice(destVal.Type(), len(array), len(array)))
	}
	if len(array) != destVal.Len() {
		return fmt.Errorf("mismatched slice lengths: source has %d elements, destination has %d elements", len(array), destVal.Len())
	}
	for i := range destVal.Len() {
		source := array[i]
		if err := m.mirrorValue(source, destVal.Index(i)); err != nil {
			return err
		}
	}
	return nil
}

func (m mirrorer) mirrorMap(source gjson.Result, destVal reflect.Value) error {
	for _, key := range destVal.MapKeys() {
		itemVal := destVal.MapIndex(key)
		if err := m.mirrorValue(source, itemVal); err != nil {
			return err
		}
	}
	return nil
}

func canSetFieldValue(destType reflect.Type, pkgPath string) bool {
	for destType.Kind() == reflect.Pointer {
		destType = destType.Elem()
	}
	switch destType.Kind() {
	case reflect.Struct:
		return destType.PkgPath() != "" && destType.PkgPath() != pkgPath
	case reflect.Slice, reflect.Map:
		return canSetFieldValue(destType.Elem(), pkgPath)
	default:
		return true
	}
}

func setFieldValue(result gjson.Result, destVal reflect.Value) (bool, error) {
	if !destVal.CanSet() {
		return false, fmt.Errorf("cannot set field value")
	}
	if !result.Exists() {
		return false, nil
	}
	err := json.Unmarshal([]byte(result.Raw), destVal.Addr().Interface())
	if err != nil {
		return false, fmt.Errorf("failed to set field value: %w", err)
	}
	return true, nil
}
