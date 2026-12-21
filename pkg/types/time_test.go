// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package types_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cli/pkg/types"
)

func TestRelativeTimeJSON(t *testing.T) {
	created := types.RelativeTime(time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC))

	data, err := json.Marshal(struct {
		Created types.RelativeTime `json:"created"`
		Stopped types.RelativeTime `json:"stopped"`
	}{Created: created})
	require.NoError(t, err)
	assert.JSONEq(t, `{"created": "2026-01-15T10:00:00Z", "stopped": null}`, string(data))

	var got struct {
		Created types.RelativeTime `json:"created"`
		Stopped types.RelativeTime `json:"stopped"`
	}
	require.NoError(t, json.Unmarshal(data, &got))
	assert.True(t, created.Time().Equal(got.Created.Time()))
	assert.True(t, got.Stopped.IsZero())
}

func TestRelativeTimeString(t *testing.T) {
	assert.Equal(t, "never", types.RelativeTime{}.String())
	assert.Contains(t, types.RelativeTime(time.Now().Add(-3*time.Hour)).String(), "ago")
}
