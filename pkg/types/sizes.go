// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package types

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/docker/go-units"
)

// SizeMebibytes is a size wrapper that represents a size in mebibytes.
type SizeMebibytes int64

func (m *SizeMebibytes) UnmarshalText(text []byte) error {
	if d, err := strconv.Atoi(string(text)); err == nil {
		*m = SizeMebibytes(d)
		return nil
	}
	size, err := units.RAMInBytes(string(text))
	if err != nil {
		return err
	}
	*m = SizeMebibytes(size / units.MiB)
	return nil
}

func (m *SizeMebibytes) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return m.UnmarshalText([]byte(text))
	}
	b, err := parseBytes(data)
	if err != nil {
		return err
	}
	if b%units.MiB != 0 {
		return fmt.Errorf("invalid size %d: expected a whole number of MiB", b)
	}
	*m = SizeMebibytes(b / units.MiB)
	return nil
}

func (m SizeMebibytes) MarshalText() ([]byte, error) {
	return []byte(exactSize(int64(m) * units.MiB)), nil
}

func (m SizeMebibytes) MarshalJSON() ([]byte, error) {
	return json.Marshal(int64(m) * units.MiB)
}

func (SizeMebibytes) Unit() string { return "bytes" }

func (m SizeMebibytes) String() string {
	return units.BytesSize(float64(m) * units.MiB)
}

// SizeBytes is a size wrapper that represents a size in bytes.
type SizeBytes int64

func (b *SizeBytes) UnmarshalText(text []byte) error {
	if d, err := strconv.ParseInt(string(text), 10, 64); err == nil {
		*b = SizeBytes(d)
		return nil
	}
	parse := units.FromHumanSize
	if strings.ContainsAny(string(text), "iI") {
		// HACK: FromHumanSize ignores the "i" in binary units like "GiB".
		parse = units.RAMInBytes
	}
	value, err := parse(string(text))
	if err != nil {
		return err
	}
	*b = SizeBytes(value)
	return nil
}

func (b *SizeBytes) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return b.UnmarshalText([]byte(text))
	}
	n, err := parseBytes(data)
	if err != nil {
		return err
	}
	*b = SizeBytes(n)
	return nil
}

func (b SizeBytes) MarshalText() ([]byte, error) {
	return []byte(exactSize(int64(b))), nil
}

func (b SizeBytes) MarshalJSON() ([]byte, error) {
	return json.Marshal(int64(b))
}

func (SizeBytes) Unit() string { return "bytes" }

func (b SizeBytes) String() string {
	return units.BytesSize(float64(b))
}

// parseBytes parses a JSON number of bytes, which is how sizes are written
// to JSON.
func parseBytes(data []byte) (int64, error) {
	n, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %s: expected a number of bytes or a size string", data)
	}
	return n, nil
}

// exactSize formats a size in bytes in the largest binary unit that divides
// it exactly, unlike units.BytesSize which rounds.
func exactSize(b int64) string {
	for _, u := range []struct {
		size int64
		name string
	}{
		{units.TiB, "TiB"},
		{units.GiB, "GiB"},
		{units.MiB, "MiB"},
		{units.KiB, "KiB"},
	} {
		if b != 0 && b%u.size == 0 {
			return fmt.Sprintf("%d%s", b/u.size, u.name)
		}
	}
	return fmt.Sprintf("%dB", b)
}
