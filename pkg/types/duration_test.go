// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package types_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cli/pkg/types"
)

// TestDurationSRoundsUp checks that a sub-second duration never collapses to
// zero.
func TestDurationSRoundsUp(t *testing.T) {
	for _, tt := range []struct {
		text string
		want types.DurationS
	}{
		{"0", 0},
		{"5", 5},
		{"-1", -1},
		{"0s", 0},
		{"1s", 1},
		{"1ms", 1},
		{"200ms", 1},
		{"999ms", 1},
		{"1500ms", 2},
		{"2s", 2},
		{"1m", 60},
		{"1m30s", 90},
		{"-1s", -1},
		{"-200ms", -1},
	} {
		t.Run(tt.text, func(t *testing.T) {
			var got types.DurationS
			require.NoError(t, got.UnmarshalText([]byte(tt.text)))
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDurationMSText(t *testing.T) {
	for _, d := range []types.DurationMS{0, 1, 999, 1234, 60_001} {
		text, err := d.MarshalText()
		require.NoError(t, err)
		var got types.DurationMS
		require.NoError(t, got.UnmarshalText(text))
		assert.Equal(t, d, got, string(text))
	}
}

func TestDurationUSText(t *testing.T) {
	for _, d := range []types.DurationUS{0, 1, 999, 1234, 1_234_567} {
		text, err := d.MarshalText()
		require.NoError(t, err)
		var got types.DurationUS
		require.NoError(t, got.UnmarshalText(text))
		assert.Equal(t, d, got, string(text))
	}
}

func TestDurationJSON(t *testing.T) {
	type durations struct {
		S  types.DurationS  `json:"s"`
		MS types.DurationMS `json:"ms"`
		US types.DurationUS `json:"us"`
	}
	want := durations{S: 90, MS: 1234, US: 1_234_567}

	data, err := json.Marshal(want)
	require.NoError(t, err)
	assert.JSONEq(t, `{"s": 90, "ms": 1.234, "us": 1.234567}`, string(data))

	var got durations
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, want, got)

	require.NoError(t, json.Unmarshal([]byte(`{"s": "1m30s", "ms": "1.234s", "us": "1.234567s"}`), &got))
	assert.Equal(t, want, got)
}
