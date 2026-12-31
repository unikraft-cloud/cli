// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

// Package jason (JavaScript Advanced Object Notation) provides helpers for decoding standard JSON and HTTPie-style
// nested-item input into a typed value.
//
// Nested-item input expresses a path to each value using bracket notation.
// Use '=' for literal strings and ':=' for raw JSON values.
//
// See https://httpie.io/docs/cli/nested-json for the input format.
//
// I first named it nested, but it's not only nested, it's nested-JSON + JSON together.
// Couldn't find a better name, jason was closest to my head because of a meme stuck in my head from youtube I guess. Prob Primeagen can't remember.
//
// why name it JASON? https://github.com/unikraft-cloud/cli/pull/389#discussion_r3524002021
package jason

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Jason holds a value of type T and can populate it from either standard JSON
// or nested-item input.
type Jason[T any] struct {
	Value T
}

// Unmarshal decodes JSON first and falls back to nested-item input when the
// payload is not valid JSON. Unlike UnmarshalArgs, it never reads files.
func Unmarshal[T any](data []byte, v *Jason[T]) error {
	if err := json.Unmarshal(data, &v.Value); err == nil {
		return nil
	}
	items, err := splitItems(string(data))
	if err != nil {
		return err
	}
	parsed := make([]parsedItem, 0, len(items))
	for _, item := range items {
		p, err := parseItem(item)
		if err != nil {
			return err
		}
		parsed = append(parsed, p)
	}
	return unmarshalParsed(parsed, v)
}

// UnmarshalArgs decodes command-line arguments into v. Each argument is
// exactly one item, and key=@file or key:=@file reads its value from a file.
func UnmarshalArgs[T any](args []string, v *Jason[T]) error {
	parsed := make([]parsedItem, 0, len(args))
	for i, arg := range args {
		if s := strings.TrimSpace(arg); strings.HasPrefix(s, "{") {
			if err := json.Unmarshal([]byte(s), new(json.RawMessage)); err != nil {
				return fmt.Errorf("item %d: invalid JSON object: %w", i+1, err)
			}
		}
		p, err := parseItem(arg)
		if err != nil {
			return fmt.Errorf("item %d: %w", i+1, err)
		}
		if p, err = readValueFile(p); err != nil {
			return err
		}
		parsed = append(parsed, p)
	}
	return unmarshalParsed(parsed, v)
}

func unmarshalParsed[T any](parsed []parsedItem, v *Jason[T]) error {
	if len(parsed) == 0 {
		// Best-effort: T may not be object-shaped (e.g. a slice or scalar),
		// in which case this fails without touching v.Value, leaving it at
		// its zero value.
		_ = json.Unmarshal([]byte("{}"), &v.Value)
		return nil
	}
	data, err := buildJSON(parsed)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &v.Value)
}

// Marshal encodes the wrapped value as JSON.
func Marshal[T any](v Jason[T]) ([]byte, error) {
	return json.Marshal(v.Value)
}
