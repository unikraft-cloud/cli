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

func TestSizeMebibytesText(t *testing.T) {
	for _, tt := range []struct {
		size types.SizeMebibytes
		text string
	}{
		{0, "0B"},
		{1, "1MiB"},
		{512, "512MiB"},
		{1024, "1GiB"},
		{1500, "1500MiB"},
		{1536, "1536MiB"},
		{4 * 1024 * 1024, "4TiB"},
	} {
		t.Run(tt.text, func(t *testing.T) {
			text, err := tt.size.MarshalText()
			require.NoError(t, err)
			assert.Equal(t, tt.text, string(text))

			var got types.SizeMebibytes
			require.NoError(t, got.UnmarshalText(text))
			assert.Equal(t, tt.size, got)
		})
	}
}

func TestSizeBytesText(t *testing.T) {
	for _, tt := range []struct {
		size types.SizeBytes
		text string
	}{
		{0, "0B"},
		{1023, "1023B"},
		{1024, "1KiB"},
		{1536, "1536B"},
		{1 << 30, "1GiB"},
		{1234567891, "1234567891B"},
	} {
		t.Run(tt.text, func(t *testing.T) {
			text, err := tt.size.MarshalText()
			require.NoError(t, err)
			assert.Equal(t, tt.text, string(text))

			var got types.SizeBytes
			require.NoError(t, got.UnmarshalText(text))
			assert.Equal(t, tt.size, got)
		})
	}
}

func TestSizeBytesDecimalUnits(t *testing.T) {
	var got types.SizeBytes
	require.NoError(t, got.UnmarshalText([]byte("1GB")))
	assert.Equal(t, types.SizeBytes(1_000_000_000), got)
}

func TestSizeJSON(t *testing.T) {
	data, err := json.Marshal(struct {
		Memory types.SizeMebibytes `json:"memory"`
		Image  types.SizeBytes     `json:"image"`
	}{1500, 1234567891})
	require.NoError(t, err)
	assert.JSONEq(t, `{"memory": 1572864000, "image": 1234567891}`, string(data))

	var got struct {
		Memory types.SizeMebibytes `json:"memory"`
		Image  types.SizeBytes     `json:"image"`
	}
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, types.SizeMebibytes(1500), got.Memory)
	assert.Equal(t, types.SizeBytes(1234567891), got.Image)

	require.NoError(t, json.Unmarshal([]byte(`{"memory": "512MiB", "image": "1KiB"}`), &got))
	assert.Equal(t, types.SizeMebibytes(512), got.Memory)
	assert.Equal(t, types.SizeBytes(1024), got.Image)

	assert.Error(t, json.Unmarshal([]byte(`{"memory": 1000}`), &got))
}
