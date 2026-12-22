// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package types

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cli/pkg/model/value"
)

func TestUsageRender(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	half := QuotaBarWidth / 2
	out, err := Usage[int64]{Used: 1, Limit: 2}.Render(value.RenderOpts{})
	require.NoError(t, err)
	assert.Equal(t, "1/2               "+strings.Repeat("█", half)+strings.Repeat(" ", QuotaBarWidth-half), ansi.Strip(out))

	out, err = Usage[int64]{Used: 3, Limit: 0}.Render(value.RenderOpts{})
	require.NoError(t, err)
	assert.Equal(t, "3/0               "+strings.Repeat(" ", QuotaBarWidth), ansi.Strip(out))

	t.Setenv("COLUMNS", "60")
	out, err = Usage[int64]{Used: 1, Limit: 2}.Render(value.RenderOpts{})
	require.NoError(t, err)
	assert.Equal(t, "1/2               "+strings.Repeat("█", 9)+strings.Repeat(" ", 9), ansi.Strip(out))

	out, err = Usage[int64]{Used: 1, Limit: 2}.Render(value.RenderOpts{Short: true})
	require.NoError(t, err)
	assert.Equal(t, "1/2", out)

	out, err = Usage[int64]{Used: 1, Limit: 2}.Render(value.RenderOpts{Quiet: true})
	require.NoError(t, err)
	assert.Equal(t, "1/2", out)
}

func TestUsageText(t *testing.T) {
	var mem Usage[SizeMebibytes]
	require.NoError(t, mem.UnmarshalText([]byte("128MiB/4GiB")))
	assert.Equal(t, Usage[SizeMebibytes]{Used: 128, Limit: 4096}, mem)

	var count Usage[int64]
	require.NoError(t, count.UnmarshalText([]byte("11/1280")))
	assert.Equal(t, Usage[int64]{Used: 11, Limit: 1280}, count)

	require.ErrorContains(t, count.UnmarshalText([]byte("11")), "expected used/limit")
	require.Error(t, count.UnmarshalText([]byte("11.9/1280")))
}

func TestMeterUsageQuantity(t *testing.T) {
	v, _, ok := MeterUsage[int]{Used: 1, Total: 4}.Quantity()
	assert.True(t, ok)
	assert.InDelta(t, 0.25, v, 1e-12)
	_, _, ok = MeterUsage[int]{Used: 1}.Quantity()
	assert.False(t, ok, "a zero total has no value")
}
