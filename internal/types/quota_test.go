// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package types_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"unikraft.com/cli/internal/types"
)

func TestMeterUsageQuantity(t *testing.T) {
	v, _, ok := types.MeterUsage[int]{Used: 1, Total: 4}.Quantity()
	assert.True(t, ok)
	assert.InDelta(t, 0.25, v, 1e-12)
	_, _, ok = types.MeterUsage[int]{Used: 1}.Quantity()
	assert.False(t, ok, "a zero total has no value")
}
