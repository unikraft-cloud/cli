// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package model

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"golang.org/x/sync/errgroup"

	wslices "unikraft.com/cli/internal/w/slices"
)

// GetFromListable gets the models for keys by listing all of them. Missing keys
// are an ErrNotFound, alongside the models that were found.
func GetFromListable(ctx context.Context, listable ListableModel, keys []string) ([]Model, error) {
	all, err := listable.List(ctx)
	if err != nil {
		return nil, err
	}

	found := make([]Model, 0, len(keys))
	var notFound []string
loop:
	for _, key := range keys {
		for _, resource := range all {
			if resource.Key().String() == key {
				found = append(found, resource)
				continue loop
			}
		}
		notFound = append(notFound, key)
	}

	if len(notFound) == 0 {
		return found, nil
	}
	name := listable.Type().Name
	if len(notFound) > 1 {
		name = listable.Type().Names
	}
	missing := make([]Key, len(notFound))
	for i, key := range notFound {
		missing[i] = StringKey(key)
	}
	return found, ErrNotFound{Keys: missing, Err: fmt.Errorf("%s not found: %s", name, notFound)}
}

// CloneField creates a deep copy of the given Field.
func CloneField(field Field) Field {
	newField := field
	newField.Subfields = CloneFields(field.Subfields)
	return newField
}

// CloneFields creates a deep copy of the given slice of Fields.
func CloneFields(fields []Field) []Field {
	if fields == nil {
		return nil
	}
	result := make([]Field, 0, len(fields))
	for _, field := range fields {
		newField := field
		newField.Subfields = CloneFields(field.Subfields)
		result = append(result, newField)
	}
	return result
}

// DedupeFields removes duplicate fields from the given slice of Fields.
// If a field with the same Name exists multiple times, their Subfields are
// merged recursively.
func DedupeFields(fields []Field) []Field {
	seen := make(map[string]int)
	result := make([]Field, 0, len(fields))
	for _, field := range fields {
		if idx, ok := seen[field.Name]; ok {
			result[idx].Subfields = DedupeFields(append(result[idx].Subfields, field.Subfields...))
		} else {
			seen[field.Name] = len(result)
			result = append(result, field)
		}
	}
	return result
}

// MergeFields merges the src slice of Fields into the dest slice of Fields.
func MergeFields(dest []Field, src []Field) []Field {
	return append(slices.Clone(dest), src...)
}

// RemoveFields removes fields from the dest slice of Fields based on the
// remove slice of Fields. If a field with the same Name exists in both slices,
// it is removed from dest.
func RemoveFields(dest []Field, remove []Field) []Field {
	removeMap := make(map[string]*Field)
	for _, field := range remove {
		removeMap[field.Name] = &field
	}

	result := make([]Field, 0, len(dest))
	for _, destField := range dest {
		if removeField, ok := removeMap[destField.Name]; ok {
			if len(removeField.Subfields) == 0 {
				// this field matches exactly, to remove it
				continue
			}
			destField.Subfields = RemoveFields(destField.Subfields, removeField.Subfields)
			if len(destField.Subfields) == 0 && destField.Value == nil {
				// this field has no remaining children or value, to remove it
				continue
			}
		}
		result = append(result, destField)
	}

	return result
}

// FieldsToMap converts a slice of Fields into a map[string]any suitable for
// marshaling into YAML or JSON.
func FieldsToMap(fields []Field) map[string]any {
	return fieldsToMap(fields)
}

func fieldToValue(field Field) any {
	if field.Elem != nil {
		var value any
		if field.ElemMap {
			value = fieldsToMap(field.Subfields)
		} else {
			value = fieldsToSlice(field.Subfields)
		}
		return value
	}
	if len(field.Subfields) > 0 {
		return fieldsToMap(field.Subfields)
	}
	return field.Value
}

func fieldsToMap(fields []Field) map[string]any {
	result := make(map[string]any, len(fields))
	for _, field := range fields {
		result[field.Name] = fieldToValue(field)
	}
	return result
}

func fieldsToSlice(fields []Field) []any {
	result := make([]any, 0, len(fields))
	for _, field := range fields {
		result = append(result, fieldToValue(field))
	}
	return result
}

// FilterFields filters the given fields based on the provided predicate
// function f. It recursively filters subfields as well.
func FilterFields(fields []Field, f func(Field) FilterResult) []Field {
	if fields == nil {
		return nil
	}

	result := make([]Field, 0, len(fields))
	for _, field := range fields {
		ff := f(field)
		if ff == FilterExclude {
			continue
		}
		if ff == FilterInclude {
			result = append(result, field)
			continue
		}
		field.Subfields = FilterFields(field.Subfields, f)
		if ff == FilterPrune && len(field.Subfields) == 0 {
			continue
		}
		result = append(result, field)
	}
	return result
}

type FilterResult int

const (
	FilterExclude FilterResult = iota
	FilterInclude
	FilterRecurse
	FilterPrune
)

// ResolveFields resolves ValueCallbacks for fields matching the given paths, and
// for lazy lists that hold them. The callbacks are cleared after.
func ResolveFields(ctx context.Context, fields []Field, targets []FieldPath) error {
	if len(targets) == 0 {
		return nil
	}

	paths, refs := wslices.Collect2(IterFields(fields))
	eg, ctx := errgroup.WithContext(ctx)
	for i, field := range refs {
		if field.ValueCallback == nil {
			continue
		}

		path := paths[i]
		if !slices.ContainsFunc(targets, func(target FieldPath) bool {
			return path.MatchesParent(target) ||
				field.Elem != nil && len(target) > len(path) && path.MatchesParent(target[:len(path)])
		}) {
			continue
		}

		eg.Go(func() error {
			val, err := field.ValueCallback(ctx)
			if err != nil {
				return fmt.Errorf("resolving %s: %w", path, err)
			}
			return field.resolve(val)
		})
	}
	return eg.Wait()
}

func ResolveAllFields(ctx context.Context, fields []Field) error {
	paths, refs := wslices.Collect2(IterFields(fields))
	eg, ctx := errgroup.WithContext(ctx)
	for i, field := range refs {
		if field.ValueCallback == nil {
			continue
		}
		eg.Go(func() error {
			val, err := field.ValueCallback(ctx)
			if err != nil {
				return fmt.Errorf("resolving %s: %w", paths[i], err)
			}
			return field.resolve(val)
		})
	}
	return eg.Wait()
}

// resolve stores the value of the callback. A list field takes the elements
// of a slice value as its subfields.
func (f *Field) resolve(val any) error {
	f.ValueCallback = nil
	if f.Elem == nil {
		f.Value = val
		return nil
	}
	list, err := fieldFromSlice(nil, reflect.ValueOf(val))
	if err != nil {
		return err
	}
	if list == nil {
		f.Value = val
		return nil
	}
	f.Subfields = list.Subfields
	return nil
}
