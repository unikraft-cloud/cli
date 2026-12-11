// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package mcp_test

import (
	"context"
	"fmt"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cli/internal/mcp"
	"unikraft.com/cli/pkg/mcpserver/mcptest"
	modelmcp "unikraft.com/cli/pkg/model/mcp"
)

type fakeDesktop struct {
	calls []string
}

func (f *fakeDesktop) Screenshot(_ context.Context, instance string, maxWidth, maxHeight uint32) (mcp.DesktopScreenshot, error) {
	f.calls = append(f.calls, fmt.Sprintf("screenshot %s %dx%d", instance, maxWidth, maxHeight))
	return mcp.DesktopScreenshot{PNG: []byte("png"), Width: 640, Height: 400, ScreenWidth: 1280, ScreenHeight: 800}, nil
}

func (f *fakeDesktop) Click(_ context.Context, instance string, opts mcp.DesktopClickOptions) (uint32, uint32, error) {
	f.calls = append(f.calls, fmt.Sprintf("click %s %d,%d %s %d", instance, *opts.X, *opts.Y, opts.Button, opts.Count))
	return *opts.X, *opts.Y, nil
}

func (f *fakeDesktop) Move(context.Context, string, uint32, uint32) error { return nil }

func (f *fakeDesktop) Type(context.Context, string, string) error { return nil }

func (f *fakeDesktop) Key(_ context.Context, _ string, keys []string) error {
	return fmt.Errorf("unknown key %q", keys[0])
}

func (f *fakeDesktop) Resize(context.Context, string, uint32, uint32) error { return nil }

func TestDesktopTools(t *testing.T) {
	ctx := t.Context()
	fake := &fakeDesktop{}
	session := connect(t, func(tools *modelmcp.Tools) error { return mcp.AddDesktopTools(tools, fake) })

	assert.ElementsMatch(t, []string{"desktop_screenshot", "desktop_click", "desktop_move", "desktop_type", "desktop_key", "desktop_resize"}, session.ToolNames())
	assert.True(t, session.Tool("desktop_screenshot").Annotations.ReadOnlyHint)
	assert.False(t, session.Tool("desktop_click").Annotations.ReadOnlyHint)

	res := mcptest.CallTool(t, ctx, session, "desktop_screenshot", map[string]any{"key": "desk", "max_width": 640})
	require.False(t, res.IsError, mcptest.Text(res))
	require.Len(t, res.Content, 2)
	image, ok := res.Content[0].(*sdk.ImageContent)
	require.True(t, ok, "the first content is %T", res.Content[0])
	assert.Equal(t, []byte("png"), image.Data)
	assert.Equal(t, "image/png", image.MIMEType)
	assert.Equal(t, "The image is 640x400 pixels, and the screen 1280x800 pixels.", mcptest.Text(res))

	res = mcptest.CallTool(t, ctx, session, "desktop_screenshot", map[string]any{"key": "desk"})
	require.False(t, res.IsError, mcptest.Text(res))

	res = mcptest.CallTool(t, ctx, session, "desktop_click", map[string]any{"key": "desk", "x": 10, "y": 20, "button": "right", "count": 2})
	require.False(t, res.IsError, mcptest.Text(res))
	assert.Equal(t, "The pointer is at x=10, y=20.\n", mcptest.Text(res))

	res = mcptest.CallTool(t, ctx, session, "desktop_key", map[string]any{"key": "desk", "keys": []string{"bogus"}})
	assert.True(t, res.IsError)
	assert.Equal(t, `unknown key "bogus"`, mcptest.Text(res))

	assert.Equal(t, []string{"screenshot desk 640x0", "screenshot desk 1280x800", "click desk 10,20 right 2"}, fake.calls)
}
