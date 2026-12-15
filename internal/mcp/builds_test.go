// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package mcp_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cli/internal/mcp"
	"unikraft.com/cli/pkg/mcpserver/mcptest"
	modelmcp "unikraft.com/cli/pkg/model/mcp"
	xstdio "unikraft.com/x/stdio"
)

type fakeBuilds struct {
	calls []string
}

func (f *fakeBuilds) Create(_ context.Context, stdio xstdio.Stdio, opts mcp.BuildOptions) error {
	f.calls = append(f.calls, fmt.Sprintf("create %s dir=%s git=%s ref=%s url=%s subdir=%s builder=%s", opts.Output, opts.Dir, opts.Git, opts.Ref, opts.URL, opts.Subdir, opts.Builder))
	_, err := fmt.Fprint(stdio.Stdout, `[{"id": "b1", "status": "waiting"}]`)
	return err
}

func (f *fakeBuilds) Logs(ctx context.Context, build string) (io.ReadCloser, error) {
	f.calls = append(f.calls, "logs "+build)
	switch build {
	case "failed":
		return io.NopCloser(io.MultiReader(strings.NewReader("step 1\n"), iotest.ErrReader(errors.New("exit code 1")))), nil
	case "many":
		return io.NopCloser(strings.NewReader(strings.Repeat("step\n", 1001))), nil
	case "long":
		return io.NopCloser(strings.NewReader(strings.Repeat("a", 600<<10) + "\n" + strings.Repeat("b", 600<<10) + "\n")), nil
	case "running":
		r, w := io.Pipe()
		context.AfterFunc(ctx, func() { w.CloseWithError(context.Cause(ctx)) })
		go fmt.Fprintln(w, "step 1")
		return r, nil
	}
	return io.NopCloser(strings.NewReader("step 1\nstep 2\nstep 3\n")), nil
}

func TestBuildTools(t *testing.T) {
	ctx := t.Context()
	fake := &fakeBuilds{}
	dir := t.TempDir()
	session := connect(t, func(tools *modelmcp.Tools) error { return mcp.AddBuildTools(tools, fake, true) })

	assert.ElementsMatch(t, []string{"build_create", "build_logs"}, session.ToolNames())
	create := session.Tool("build_create")
	assert.False(t, create.Annotations.ReadOnlyHint)
	assert.Equal(t, []any{"output"}, create.InputSchema.(map[string]any)["required"])
	assert.True(t, session.Tool("build_logs").Annotations.ReadOnlyHint)

	res := mcptest.CallTool(t, ctx, session, "build_create", map[string]any{"output": "me/app:1", "git": "https://git.example/app.git", "ref": "main", "subdir": "web"})
	require.False(t, res.IsError, mcptest.Text(res))
	assert.Equal(t, []map[string]any{{"id": "b1", "status": "waiting"}}, mcptest.Resources(t, res))
	res = mcptest.CallTool(t, ctx, session, "build_create", map[string]any{"output": "me/app:1", "dir": dir, "builder": "ci"})
	require.False(t, res.IsError, mcptest.Text(res))

	for want, args := range map[string]map[string]any{
		"give exactly one source: dir, git or url":  {"output": "me/app:1"},
		"give exactly one source":                   {"output": "me/app:1", "dir": "/src/app", "url": "https://example.com/app.tar.gz"},
		`dir "app" is not an absolute path`:         {"output": "me/app:1", "dir": "app"},
		"ref applies only to git":                   {"output": "me/app:1", "url": "https://example.com/app.tar.gz", "ref": "main"},
		"subdir applies only to git and url":        {"output": "me/app:1", "dir": dir, "subdir": "web"},
		"builder local is not on the build service": {"output": "me/app:1", "dir": dir, "builder": "local"},
	} {
		res = mcptest.CallTool(t, ctx, session, "build_create", args)
		assert.True(t, res.IsError, want)
		assert.Contains(t, mcptest.Text(res), want)
	}

	res = mcptest.CallTool(t, ctx, session, "build_logs", map[string]any{"key": "b1", "tail": 2})
	require.False(t, res.IsError, mcptest.Text(res))
	assert.Nil(t, res.StructuredContent)
	assert.Equal(t, "step 2\nstep 3\n", mcptest.Text(res))

	res = mcptest.CallTool(t, ctx, session, "build_logs", map[string]any{"key": "failed"})
	assert.True(t, res.IsError)
	assert.Equal(t, "step 1\n\nexit code 1", mcptest.Text(res))

	res = mcptest.CallTool(t, ctx, session, "build_logs", map[string]any{"key": "long"})
	require.False(t, res.IsError)
	assert.Equal(t, strings.Repeat("b", 600<<10)+"\n", mcptest.Text(res))

	res = mcptest.CallTool(t, ctx, session, "build_logs", map[string]any{"key": "many", "tail": 5000})
	require.False(t, res.IsError)
	assert.Equal(t, strings.Repeat("step\n", 1000), mcptest.Text(res))

	assert.Equal(t, []string{
		"create me/app:1 dir= git=https://git.example/app.git ref=main url= subdir=web builder=",
		"create me/app:1 dir=" + dir + " git= ref= url= subdir= builder=ci",
		"logs b1",
		"logs failed",
		"logs long",
		"logs many",
	}, fake.calls)
}

func TestBuildToolsWithoutLocalFiles(t *testing.T) {
	ctx := t.Context()
	session := connect(t, func(tools *modelmcp.Tools) error { return mcp.AddBuildTools(tools, &fakeBuilds{}, false) })

	assert.NotContains(t, session.Tool("build_create").Description, "dir")

	res := mcptest.CallTool(t, ctx, session, "build_create", map[string]any{"output": "me/app:1", "dir": "/src/app"})
	assert.True(t, res.IsError)
	assert.Contains(t, mcptest.Text(res), "invalid arguments")
	res = mcptest.CallTool(t, ctx, session, "build_create", map[string]any{"output": "me/app:1"})
	assert.True(t, res.IsError)
	assert.Contains(t, mcptest.Text(res), "give exactly one source: git or url")
}

func TestBuildLogsOfARunningBuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		session := connect(t, func(tools *modelmcp.Tools) error { return mcp.AddBuildTools(tools, &fakeBuilds{}, true) })

		res := mcptest.CallTool(t, t.Context(), session, "build_logs", map[string]any{"key": "running"})
		require.False(t, res.IsError, mcptest.Text(res))
		assert.Equal(t, "step 1\nThe build still runs: read build_logs again for the rest.\n", mcptest.Text(res))
	})
}
