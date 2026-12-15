// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package multimetro

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/x/log"
)

func TestNewWarningHandler(t *testing.T) {
	var buf bytes.Buffer
	logger, err := log.New(t.Context(), log.Config{Sink: &buf, Type: log.JSONType, Level: log.WarnLevel})
	require.NoError(t, err)
	ctx := log.WithLogger(t.Context(), logger)

	warn := NewWarningHandler()
	for _, msg := range []string{"first", "second", "first"} {
		warn(ctx, platform.ResponseWarning{Message: msg})
	}
	NewWarningHandler()(ctx, platform.ResponseWarning{Message: "first"})

	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	require.Len(t, lines, 3)
	assert.Contains(t, string(lines[0]), `"message":"first"`)
	assert.Contains(t, string(lines[1]), `"message":"second"`)
	assert.Contains(t, string(lines[2]), `"message":"first"`)
}
