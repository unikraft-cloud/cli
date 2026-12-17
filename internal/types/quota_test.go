// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQuotaJSON(t *testing.T) {
	type quotas struct {
		Usage  Usage[SizeMebibytes]      `json:"usage"`
		Range  Range[int64]              `json:"range"`
		Volume MeterUsage[SizeMebibytes] `json:"volume"`
	}
	want := quotas{
		Usage:  Usage[SizeMebibytes]{Used: 512, Limit: 1024},
		Range:  Range[int64]{Min: 1, Max: 8},
		Volume: MeterUsage[SizeMebibytes]{Used: 1, Total: 2},
	}

	data, err := json.Marshal(want)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"usage": {"used": 536870912, "limit": 1073741824},
		"range": {"min": 1, "max": 8},
		"volume": {"used": 1048576, "total": 2097152}
	}`, string(data))

	var got quotas
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, want, got)
}
