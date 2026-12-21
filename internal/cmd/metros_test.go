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

	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cloud/sdk/platform"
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
		config.DefaultProfile: {Name: config.DefaultProfile, ControlPlane: srv.URL},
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

func TestMetroNodes(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    any
		wantErr string
	}{
		{
			name:   "multiple nodes",
			status: http.StatusOK,
			body:   `{"status":"success","data":{"nodes":[{"name":"node-1","state":"ready"},{"name":"node-2","state":"draining"}]}}`,
			want: []any{
				map[string]any{"name": "node-1", "state": platform.NodeStateReady},
				map[string]any{"name": "node-2", "state": platform.NodeStateDraining},
			},
		},
		{
			name:   "single node",
			status: http.StatusNotFound,
			body:   `{"status":"error","message":"No API endpoint","errors":[{"status":404}]}`,
			want:   []any{},
		},
		{
			name:   "hidden nodes",
			status: http.StatusNotFound,
			body:   `{"status":"error","message":"No API endpoint"}`,
			want:   []any{},
		},
		{
			name:    "server error",
			status:  http.StatusInternalServerError,
			body:    `{"status":"error","message":"boom"}`,
			wantErr: "boom",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/v1/nodes", r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			cfg := &config.Config{Profiles: map[string]config.Profile{
				config.DefaultProfile: {Name: config.DefaultProfile, Token: "token"},
			}}
			cfg.OverrideCurrentProfile(config.DefaultProfile)
			ctx := config.WithConfig(t.Context(), cfg)

			fields, err := Metro{Name: "fra", url: srv.URL}.Fields(ctx)
			require.NoError(t, err)
			nodes := model.GetFieldByPathString(fields, "nodes")
			err = model.ResolveAllFields(ctx, nodes)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, model.FieldsToMap(nodes)["nodes"])
		})
	}
}
