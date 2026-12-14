// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cli/internal/config"
)

func TestMetroListControlPlane(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/metros" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"metros": []map[string]any{{"name": "fra", "endpoint": "https://api.fra.example", "iata_code": "FRA"}},
			},
		})
	}))
	defer srv.Close()

	cfg := &config.Config{Profiles: map[string]config.Profile{
		config.DefaultProfile: {Name: config.DefaultProfile, ControlPlane: config.ControlPlane{Endpoint: srv.URL}},
	}}
	cfg.OverrideCurrentProfile(config.DefaultProfile)

	results, err := Metro{}.List(config.WithConfig(t.Context(), cfg))
	require.NoError(t, err)
	require.Len(t, results, 1)
	metro := results[0].(Metro)
	assert.Equal(t, "fra", metro.Name)
	assert.Equal(t, "https://api.fra.example", metro.Endpoint)
	assert.Equal(t, "fra", metro.Location)
}
