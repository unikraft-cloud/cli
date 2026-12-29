// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/mcpserver/mcptest"
)

func TestMCPServerTools(t *testing.T) {
	ctx := config.WithConfig(t.Context(), &config.Config{})

	readOnlyTools := []string{
		"instance_list", "instance_template_list", "instance_checkpoint_list",
		"volume_list", "volume_template_list", "service_list", "certificate_list",
		"image_list", "image_get", "image_cache_list", "metro_list", "instance_logs", "sandbox_read",
	}
	mutatingTools := []string{
		"instance_create", "instance_edit", "instance_delete", "instance_control",
		"instance_template_create", "instance_template_edit", "instance_template_delete",
		"instance_checkpoint_create", "instance_checkpoint_edit", "instance_checkpoint_delete",
		"volume_create", "volume_edit", "volume_delete",
		"volume_template_create", "volume_template_edit", "volume_template_delete",
		"service_create", "service_edit", "service_delete",
		"certificate_create", "certificate_edit", "certificate_delete", "image_delete",
		"image_cache_edit", "image_cache_pin",
		"sandbox_exec", "sandbox_write", "profile_use",
	}

	srv, err := NewMCPServer(ctx, io.Discard, nil, MCPCmd{})
	require.NoError(t, err)
	assert.ElementsMatch(t, append(readOnlyTools, mutatingTools...), mcptest.ConnectServer(t, ctx, srv.MCP()).ToolNames())

	srv, err = NewMCPServer(ctx, io.Discard, nil, MCPCmd{ReadOnly: true})
	require.NoError(t, err)
	assert.ElementsMatch(t, readOnlyTools, mcptest.ConnectServer(t, ctx, srv.MCP()).ToolNames())
}

func TestMCPServerResources(t *testing.T) {
	ctx := config.WithConfig(t.Context(), &config.Config{})

	srv, err := NewMCPServer(ctx, io.Discard, nil, MCPCmd{Resources: []string{"instance", "metro"}})
	require.NoError(t, err)
	session := mcptest.ConnectServer(t, ctx, srv.MCP())
	assert.ElementsMatch(t, []string{
		"instance_list", "instance_create", "instance_edit", "instance_delete", "instance_control", "instance_logs", "metro_list",
	}, session.ToolNames())
	assert.Contains(t, session.Instructions, "Only the tools of these resource types are served: instance, metro.")

	_, err = NewMCPServer(ctx, io.Discard, nil, MCPCmd{Resources: []string{"instance", "nope"}})
	assert.EqualError(t, err, "--resources: unknown resource types: nope; known: certificate, image, image_cache, instance, instance_checkpoint, instance_template, metro, profile, sandbox, service, volume, volume_template")
}

func TestMCPResourceTypes(t *testing.T) {
	ctx := config.WithConfig(t.Context(), &config.Config{})

	srv, err := NewMCPServer(ctx, io.Discard, nil, MCPCmd{})
	require.NoError(t, err)
	for _, tool := range mcptest.ConnectServer(t, ctx, srv.MCP()).ToolNames() {
		assert.Truef(t, slices.ContainsFunc(mcpResourceTypes, func(typ string) bool {
			return strings.HasPrefix(tool, typ+"_")
		}), "tool %s belongs to no type in mcpResourceTypes", tool)
	}

	for _, typ := range mcpResourceTypes {
		srv, err := NewMCPServer(ctx, io.Discard, nil, MCPCmd{Resources: []string{typ}})
		require.NoError(t, err)
		assert.NotEmptyf(t, mcptest.ConnectServer(t, ctx, srv.MCP()).ToolNames(), "type %s serves no tools", typ)
	}
}

func TestMCPProfileUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeConfig := func(profile string) {
		require.NoError(t, os.WriteFile(path, []byte("profile: "+profile+`
profiles:
  a: {type: cloud, token: a, metros: [{name: fra, endpoint: https://api.fra.unikraft.cloud}]}
  b: {type: cloud, token: b, metros: [{name: was, endpoint: https://api.was.unikraft.cloud}]}
`), 0o600))
	}
	writeConfig("a")
	cfg, err := loadConfig(path, "")
	require.NoError(t, err)
	ctx := config.WithConfig(t.Context(), cfg)
	srv, err := NewMCPServer(ctx, io.Discard, nil, MCPCmd{})
	require.NoError(t, err)
	session := mcptest.ConnectServer(t, ctx, srv.MCP())

	active := func(args map[string]any) string {
		res := mcptest.CallTool(t, ctx, session, "profile_use", args)
		require.False(t, res.IsError, mcptest.Text(res))
		var names []string
		for _, profile := range mcptest.Resources(t, res) {
			if profile["active"] == true {
				names = append(names, profile["name"].(string))
			}
		}
		require.Len(t, names, 1)
		return names[0]
	}

	writeConfig("b")
	assert.Equal(t, "b", active(map[string]any{}))
	assert.Equal(t, "a", active(map[string]any{"name": "a"}))
	assert.Equal(t, "a", active(map[string]any{}))

	require.NoError(t, os.WriteFile(path, []byte("profiles: ["), 0o600))
	res := mcptest.CallTool(t, ctx, session, "profile_use", map[string]any{})
	assert.True(t, res.IsError)
	assert.Contains(t, mcptest.Text(res), "loading config")

	writeConfig("a")
	cfg, err = loadConfig(path, "b")
	require.NoError(t, err)
	pinned := config.WithConfig(t.Context(), cfg)
	srv, err = NewMCPServer(pinned, io.Discard, nil, MCPCmd{})
	require.NoError(t, err)
	session = mcptest.ConnectServer(t, pinned, srv.MCP())
	assert.NotContains(t, session.ToolNames(), "profile_use")
	res = mcptest.CallTool(t, pinned, session, "metro_list", map[string]any{"fields": []string{"name"}})
	assert.Equal(t, []map[string]any{{"name": "was"}}, mcptest.Resources(t, res))

	t.Setenv("UNIKRAFT_PROFILE_ENV", "1")
	srv, err = NewMCPServer(ctx, io.Discard, nil, MCPCmd{})
	require.NoError(t, err)
	assert.NotContains(t, mcptest.ConnectServer(t, ctx, srv.MCP()).ToolNames(), "profile_use")
}

func TestMCPConfigWithoutFile(t *testing.T) {
	cfg := &config.Config{Profiles: map[string]config.Profile{
		"a": {Name: "a", Type: config.ProfileTypeCloud, Token: "a", Metros: []config.Metro{{Name: "fra", Endpoint: "https://api.fra.unikraft.cloud"}}},
	}}
	cfg.OverrideCurrentProfile("a")
	ctx := config.WithConfig(t.Context(), cfg)
	srv, err := NewMCPServer(ctx, io.Discard, nil, MCPCmd{})
	require.NoError(t, err)

	res := mcptest.CallTool(t, ctx, mcptest.ConnectServer(t, ctx, srv.MCP()), "metro_list", map[string]any{"fields": []string{"name"}})
	require.False(t, res.IsError, mcptest.Text(res))
	assert.Equal(t, []map[string]any{{"name": "fra"}}, mcptest.Resources(t, res))
}

func TestMCPImageCachePin(t *testing.T) {
	var pinned []map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images" {
			http.NotFound(w, r)
			return
		}
		data := map[string]any{"images": []map[string]any{{
			"uuid":       "6c8c6a7e-0c7a-4a3c-9a52-2f5f6f1d5b11",
			"state":      "ready",
			"url":        "oci://unikraft.io/myuser/app@sha256:" + strings.Repeat("a", 64),
			"tags":       []string{"v1"},
			"persistent": len(pinned) > 0,
			"autokill":   map[string]any{"time_ms": 3600000},
		}}}
		if r.Method == http.MethodPost {
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&pinned))
			data = map[string]any{"images": []map[string]any{{"status": "success"}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": data})
	}))
	defer api.Close()

	cfg := &config.Config{Profiles: map[string]config.Profile{
		"a": {Name: "a", Type: config.ProfileTypeCloud, Token: "a", Metros: []config.Metro{{Name: "fra", Endpoint: api.URL}}},
	}}
	cfg.OverrideCurrentProfile("a")
	ctx := config.WithConfig(t.Context(), cfg)
	srv, err := NewMCPServer(ctx, io.Discard, nil, MCPCmd{})
	require.NoError(t, err)

	res := mcptest.CallTool(t, ctx, mcptest.ConnectServer(t, ctx, srv.MCP()), "image_cache_pin", map[string]any{
		"image":       "myuser/app:v1",
		"metros":      []string{"fra"},
		"autokill_ms": 3600000,
	})
	require.False(t, res.IsError, mcptest.Text(res))
	assert.Equal(t, []map[string]any{{
		"url":         "unikraft.io/myuser/app:v1",
		"pull_policy": "always",
		"timeout_s":   float64(-1),
		"autokill":    map[string]any{"time_ms": float64(3600000)},
	}}, pinned)
	rows := mcptest.Resources(t, res)
	require.Len(t, rows, 1)
	assert.Equal(t, "myuser/app:v1", rows[0]["ref"])
	assert.Equal(t, []any{"fra"}, rows[0]["pinned"])
}
