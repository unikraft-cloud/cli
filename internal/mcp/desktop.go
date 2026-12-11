// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	modelmcp "unikraft.com/cli/pkg/model/mcp"
	xstdio "unikraft.com/x/stdio"
)

// DesktopCommands drives the desktop of an instance with the noVNC plugin.
type DesktopCommands interface {
	Screenshot(ctx context.Context, instance string, maxWidth, maxHeight uint32) (DesktopScreenshot, error)
	Click(ctx context.Context, instance string, opts DesktopClickOptions) (x, y uint32, err error)
	Move(ctx context.Context, instance string, x, y uint32) error
	Type(ctx context.Context, instance, text string) error
	Key(ctx context.Context, instance string, keys []string) error
	Resize(ctx context.Context, instance string, width, height uint32) error
}

// DesktopScreenshot is a PNG image of the screen, with the sizes of both.
type DesktopScreenshot struct {
	PNG                       []byte
	Width, Height             uint32
	ScreenWidth, ScreenHeight uint32
}

type DesktopClickOptions struct {
	X, Y   *uint32
	Button string
	Count  uint32
}

type desktopScreenshotArgs struct {
	Key       string `json:"key"`
	MaxWidth  uint32 `json:"max_width,omitzero" jsonschema:"Scale the image down to at most this width, in pixels. Without max_width and max_height, the image fits in 1280x800 pixels."`
	MaxHeight uint32 `json:"max_height,omitzero" jsonschema:"Scale the image down to at most this height, in pixels."`
}

type desktopClickArgs struct {
	Key    string  `json:"key"`
	X      *uint32 `json:"x,omitzero" jsonschema:"Horizontal position on the screen to move the pointer to first, in pixels from the left. Give both x and y, or neither to click where the pointer is."`
	Y      *uint32 `json:"y,omitzero" jsonschema:"Vertical position on the screen to move the pointer to first, in pixels from the top."`
	Button string  `json:"button,omitzero" jsonschema:"The button to click: left, middle or right. Left when left out."`
	Count  uint32  `json:"count,omitzero" jsonschema:"Number of clicks, from 1 to 10: 2 for a double click. 1 when left out."`
}

type desktopMoveArgs struct {
	Key string `json:"key"`
	X   uint32 `json:"x" jsonschema:"Horizontal position on the screen, in pixels from the left."`
	Y   uint32 `json:"y" jsonschema:"Vertical position on the screen, in pixels from the top."`
}

type desktopTypeArgs struct {
	Key  string `json:"key"`
	Text string `json:"text" jsonschema:"The text to type, as it appears on the screen."`
}

type desktopKeyArgs struct {
	Key  string   `json:"key"`
	Keys []string `json:"keys" jsonschema:"X key names, or combinations of them joined by +, pressed one after the other, such as [\"ctrl+l\", \"Return\"]."`
}

type desktopResizeArgs struct {
	Key    string `json:"key"`
	Width  uint32 `json:"width" jsonschema:"The new width of the screen, in pixels."`
	Height uint32 `json:"height" jsonschema:"The new height of the screen, in pixels."`
}

// A client can shrink a larger image without telling the model, which then gives wrong positions.
const (
	defaultScreenshotWidth  = 1280
	defaultScreenshotHeight = 800
)

func AddDesktopTools(tools *modelmcp.Tools, commands DesktopCommands) error {
	const key = "The instance with the noVNC plugin loaded: " + modelmcp.KeyFormat + "."
	screenshot, err := schemaWithKey[desktopScreenshotArgs]("key", key)
	if err != nil {
		return err
	}
	click, err := schemaWithKey[desktopClickArgs]("key", key)
	if err != nil {
		return err
	}
	move, err := schemaWithKey[desktopMoveArgs]("key", key)
	if err != nil {
		return err
	}
	typ, err := schemaWithKey[desktopTypeArgs]("key", key)
	if err != nil {
		return err
	}
	keys, err := schemaWithKey[desktopKeyArgs]("key", key)
	if err != nil {
		return err
	}
	resize, err := schemaWithKey[desktopResizeArgs]("key", key)
	if err != nil {
		return err
	}
	click.Properties["button"].Enum = []any{"left", "middle", "right"}

	return errors.Join(
		tools.AddContentTool("desktop", &mcp.Tool{
			Name:        "desktop_screenshot",
			Title:       "Take desktop screenshot",
			Description: "Take a screenshot of the desktop of a running instance with the noVNC plugin loaded, which instance_create makes when plugins holds the plugin. Returns the PNG image, then the size of the image and of the screen. The other desktop tools take positions on the screen, thus scale the positions in an image that is smaller than the screen.",
			InputSchema: screenshot,
			Annotations: modelmcp.ReadOnlyAnnotations(),
		}, func(ctx context.Context, in desktopScreenshotArgs) ([]mcp.Content, error) {
			if in.MaxWidth == 0 && in.MaxHeight == 0 {
				in.MaxWidth, in.MaxHeight = defaultScreenshotWidth, defaultScreenshotHeight
			}
			shot, err := commands.Screenshot(ctx, in.Key, in.MaxWidth, in.MaxHeight)
			if err != nil {
				return nil, err
			}
			return []mcp.Content{
				&mcp.ImageContent{Data: shot.PNG, MIMEType: "image/png"},
				&mcp.TextContent{Text: fmt.Sprintf("The image is %dx%d pixels, and the screen %dx%d pixels.", shot.Width, shot.Height, shot.ScreenWidth, shot.ScreenHeight)},
			}, nil
		}),
		tools.AddTool("desktop", &mcp.Tool{
			Name:        "desktop_click",
			Title:       "Click on desktop",
			Description: "Click a pointer button on the desktop of a running instance with the noVNC plugin loaded, at a position on the screen or where the pointer is. Returns the position of the pointer.",
			InputSchema: click,
			Annotations: modelmcp.MutatingAnnotations(),
		}, false, func(ctx context.Context, in desktopClickArgs, stdio xstdio.Stdio) error {
			x, y, err := commands.Click(ctx, in.Key, DesktopClickOptions{X: in.X, Y: in.Y, Button: in.Button, Count: in.Count})
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(stdio.Stdout, "The pointer is at x=%d, y=%d.\n", x, y)
			return err
		}),
		tools.AddTool("desktop", &mcp.Tool{
			Name:        "desktop_move",
			Title:       "Move desktop pointer",
			Description: "Move the pointer to a position on the screen of a running instance with the noVNC plugin loaded, for example to show a tooltip. Returns a confirmation.",
			InputSchema: move,
			Annotations: modelmcp.MutatingAnnotations(),
		}, false, func(ctx context.Context, in desktopMoveArgs, stdio xstdio.Stdio) error {
			if err := commands.Move(ctx, in.Key, in.X, in.Y); err != nil {
				return err
			}
			_, err := fmt.Fprintf(stdio.Stdout, "The pointer is at x=%d, y=%d.\n", in.X, in.Y)
			return err
		}),
		tools.AddTool("desktop", &mcp.Tool{
			Name:        "desktop_type",
			Title:       "Type on desktop",
			Description: "Type text into the focused window of the desktop of a running instance with the noVNC plugin loaded. Use desktop_key for keys such as Return. Returns a confirmation.",
			InputSchema: typ,
			Annotations: modelmcp.MutatingAnnotations(),
		}, false, func(ctx context.Context, in desktopTypeArgs, stdio xstdio.Stdio) error {
			if err := commands.Type(ctx, in.Key, in.Text); err != nil {
				return err
			}
			_, err := fmt.Fprintf(stdio.Stdout, "Typed %d characters.\n", len([]rune(in.Text)))
			return err
		}),
		tools.AddTool("desktop", &mcp.Tool{
			Name:        "desktop_key",
			Title:       "Press desktop keys",
			Description: "Press keys or key combinations, one after the other, on the desktop of a running instance with the noVNC plugin loaded. Returns a confirmation.",
			InputSchema: keys,
			Annotations: modelmcp.MutatingAnnotations(),
		}, false, func(ctx context.Context, in desktopKeyArgs, stdio xstdio.Stdio) error {
			if err := commands.Key(ctx, in.Key, in.Keys); err != nil {
				return err
			}
			_, err := fmt.Fprintf(stdio.Stdout, "Pressed %s.\n", strings.Join(in.Keys, ", "))
			return err
		}),
		tools.AddTool("desktop", &mcp.Tool{
			Name:        "desktop_resize",
			Title:       "Resize desktop screen",
			Description: "Change the size of the screen of a running instance with the noVNC plugin loaded. Returns a confirmation.",
			InputSchema: resize,
			Annotations: modelmcp.MutatingAnnotations(),
		}, false, func(ctx context.Context, in desktopResizeArgs, stdio xstdio.Stdio) error {
			if err := commands.Resize(ctx, in.Key, in.Width, in.Height); err != nil {
				return err
			}
			_, err := fmt.Fprintf(stdio.Stdout, "The screen is %dx%d pixels.\n", in.Width, in.Height)
			return err
		}),
	)
}
