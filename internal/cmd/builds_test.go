// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	buildapi "unikraft.com/cloud/sdk/build"

	"unikraft.com/cli/internal/config"
	"unikraft.com/cli/internal/types"
)

func TestBuildOf(t *testing.T) {
	t.Parallel()

	profile := &config.Profile{Metros: []config.Metro{{Name: "fra", Endpoint: "https://api.fra.unikraft.cloud"}}}
	of := func(record string) Build {
		var r buildapi.Build
		require.NoError(t, json.Unmarshal([]byte(record), &r))
		b, err := buildOf(profile, r)
		require.NoError(t, err)
		return b
	}

	b := of(`{
		"id": "b1", "status": "succeeded", "builder": "default", "metro": "https://api.fra.unikraft.cloud",
		"output": [{"image": "index.unikraft.io/me/app:1"}],
		"created_at": "2026-12-08T10:00:00Z", "started_at": "2026-12-08T10:00:05Z", "finished_at": "2026-12-08T10:01:00Z",
		"result": {"images": [{"ref": "index.unikraft.io/me/app:1", "digest": "sha256:abc", "platforms": ["linux/amd64"]}]}
	}`)
	assert.Equal(t, "b1", b.Key().String())
	assert.Equal(t, "succeeded", b.Status)
	assert.Equal(t, "default", b.Builder)
	assert.Equal(t, "fra", b.Metro)
	assert.Equal(t, []string{"index.unikraft.io/me/app:1"}, b.Images)
	assert.Equal(t, []string{"sha256:abc"}, b.Digests)
	assert.Equal(t, types.RelativeTime(time.Date(2026, 12, 8, 10, 1, 0, 0, time.UTC)), b.Finished)

	b = of(`{"id": "b2", "status": "failed", "builder": "default", "metro": "https://api.was.unikraft.cloud", "created_at": "2026-12-08T10:00:00Z", "error": {"code": "failed", "message": "exit code 1"}}`)
	assert.Equal(t, "https://api.was.unikraft.cloud", b.Metro)
	assert.Equal(t, "exit code 1", b.Error)
}
