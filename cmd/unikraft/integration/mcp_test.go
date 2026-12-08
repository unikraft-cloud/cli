// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package integration

import (
	"context"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/containerd/continuity/fs/fstest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	integ "unikraft.com/cli/internal/integration"
	"unikraft.com/cli/pkg/mcpserver/mcptest"
)

func TestMCP(t *testing.T) {
	t.Run("sandbox", func(t *testing.T) {
		r := runner(t, true, []string{staging})
		image := integ.Busybox.Build(t, r)
		session := mcptest.Connect(t, &mcp.CommandTransport{
			Command: r.Command(context.WithoutCancel(t.Context()), []string{"unikraft", "mcp", "--docs-url="}),
		})
		call := func(tool string, args map[string]any) string {
			t.Helper()
			res := mcptest.CallTool(t, t.Context(), session, tool, args)
			require.False(t, res.IsError, mcptest.Text(res))
			return mcptest.Text(res)
		}

		name := "test-" + uniq()
		path := "/tmp/mcp.txt"
		call("instance_create", map[string]any{"set": map[string]any{
			"name":             name,
			"metro":            r.MetroName,
			"image":            image,
			"runtime.args":     "tail -f /dev/null",
			"plugins":          []string{"name=" + sandboxPlugin + ",rom=" + sandboxPluginRom + ",pull-policy=always"},
			"resources.memory": "512MiB",
			"resources.vcpus":  1,
		}})
		r.Run(t, []string{"unikraft", "--timeout", "60s", "instance", "wait", "--until", "state==running", name}, integ.WithNoPartition())

		call("sandbox_write", map[string]any{"key": name, "path": path, "content": "hello from mcp"})
		assert.Contains(t, call("sandbox_exec", map[string]any{"key": name, "command": []string{"cat", path}}), "hello from mcp")
		assert.Equal(t, "hello from mcp", call("sandbox_read", map[string]any{"key": name, "path": path}))
		call("instance_delete", map[string]any{"keys": []string{name}})
	})

	t.Run("build", func(t *testing.T) {
		buildURL := os.Getenv("UNIKRAFT_X_TEST_BUILD_URL")
		if buildURL == "" {
			t.Skip("remote build test requires UNIKRAFT_X_TEST_BUILD_URL")
		}
		r := runner(t, true, []string{staging, stable})

		certFile := filepath.Join(t.TempDir(), "build-service.pem")
		cert := integ.HTTPGetTLSCerts(t, buildURL, "")[0]
		require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o644))
		session := mcptest.Connect(t, &mcp.CommandTransport{
			Command: r.Command(context.WithoutCancel(t.Context()), []string{"unikraft", "mcp", "--docs-url="},
				integ.WithEnv("UNIKRAFT_BUILD_URL="+buildURL, "SSL_CERT_FILE="+certFile)),
		})
		call := func(tool string, args map[string]any) *mcp.CallToolResult {
			t.Helper()
			res := mcptest.CallTool(t, t.Context(), session, tool, args)
			require.False(t, res.IsError, mcptest.Text(res))
			return res
		}

		dir := t.TempDir()
		require.NoError(t, fstest.Apply(
			fstest.CreateFile("Dockerfile", []byte("FROM busybox:latest\nRUN echo MCP_BUILD_OK > /greeting\n"), 0o644),
			fstest.CreateFile("Kraftfile", []byte(`
spec: v0.7
runtime: base-compat:latest
rootfs:
  format: erofs
  source: ./Dockerfile
cmd: ["cat", "/greeting"]
`), 0o644),
		).Apply(dir))
		image := r.Profile.Organization + "/mcp-build-e2e:" + uniq()

		id := mcptest.Resources(t, call("build_create", map[string]any{"output": image, "dir": dir}))[0]["id"]
		var status any
		for deadline := time.Now().Add(10 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
			status = mcptest.Resources(t, call("build_list", map[string]any{"keys": []any{id}}))[0]["status"]
			if status != "waiting" && status != "running" {
				break
			}
		}
		logs := mcptest.Text(call("build_logs", map[string]any{"key": id}))
		require.Equal(t, "succeeded", status, logs)
		assert.Contains(t, logs, "MCP_BUILD_OK")

		r.Run(t, []string{"unikraft", "image", "delete", image})
	})
}
