// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/MakeNowJust/heredoc"
	"github.com/alecthomas/kong"

	"unikraft.com/cloud/plugins/novnc"
	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"

	"unikraft.com/cli/pkg/model"
	xstdio "unikraft.com/x/stdio"
)

const defaultDesktopPluginImage = "plugins/novnc:latest"

var desktopKongVars = kong.Vars{
	"desktop_plugin":       novnc.PluginName,
	"desktop_plugin_image": defaultDesktopPluginImage,
}

// DesktopPluginOpts has the fields of SandboxPluginOpts, for the noVNC plugin.
type DesktopPluginOpts struct {
	PluginName  string `name:"plugin-name" default:"${desktop_plugin}" help:"Name of the noVNC plugin to use." placeholder:"name"`
	PluginImage string `name:"plugin-image" default:"${desktop_plugin_image}" help:"Image of the noVNC plugin to attach when the instance has none. It asks first, so it only attaches from a terminal." placeholder:"ref"`
}

type InstanceDesktopCmd struct {
	Screenshot DesktopScreenshotCmd `cmd:"" help:"Take a screenshot of the desktop of an instance."`
	Click      DesktopClickCmd      `cmd:"" help:"Click a pointer button on the desktop of an instance."`
	Move       DesktopMoveCmd       `cmd:"" help:"Move the pointer on the desktop of an instance."`
	Type       DesktopTypeCmd       `cmd:"" help:"Type text on the desktop of an instance."`
	Key        DesktopKeyCmd        `cmd:"" help:"Press keys on the desktop of an instance."`
	Screen     DesktopScreenCmd     `cmd:"" help:"Show the size of the screen of an instance."`
	Resize     DesktopResizeCmd     `cmd:"" help:"Change the size of the screen of an instance."`
}

func (InstanceDesktopCmd) Help() string {
	return heredoc.Doc(`
		Drive the desktop of an instance which has the noVNC plugin loaded:
		take screenshots, click, move the pointer, type and press keys.

		Positions are in pixels of the screen, from its top left corner.
	`)
}

type DesktopScreenshotCmd struct {
	Target string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to take the screenshot of."`
	Local  string `arg:"" name:"local" help:"Local file to write the image to: a JPEG image for a .jpg or .jpeg name, else a PNG image. Give - for standard output." placeholder:"file"`

	DesktopPluginOpts
	MaxWidth  *uint32 `name:"max-width" help:"Scale the image down to at most this width, in pixels." placeholder:"pixels"`
	MaxHeight *uint32 `name:"max-height" help:"Scale the image down to at most this height, in pixels." placeholder:"pixels"`
	Quality   *uint32 `name:"quality" help:"Quality of a JPEG image, from 1 to 100." placeholder:"quality"`
	Force     bool    `name:"force" help:"Overwrite the local file if it already exists."`
}

func (DesktopScreenshotCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Take a screenshot of an instance",
			Commands:    []string{"unikraft instance desktop screenshot my-desktop screen.png"},
		},
		{
			Description: "Take a smaller JPEG screenshot",
			Commands:    []string{"unikraft instance desktop screenshot my-desktop screen.jpg --max-width 640 --quality 60"},
		},
	}
}

func (c *DesktopScreenshotCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	ext := strings.ToLower(filepath.Ext(c.Local))
	jpeg := c.Local != "-" && (ext == ".jpg" || ext == ".jpeg")
	if c.Quality != nil && !jpeg {
		return errors.New("--quality needs a local file with a .jpg or .jpeg name")
	}

	target, err := resolveDesktopTarget(ctx, stdio, partition, c.Target, c.DesktopPluginOpts)
	if err != nil {
		return err
	}

	var data []byte
	if jpeg {
		resp, err := target.client.GetScreenshotJpeg(ctx, target.instance, &novnc.GetScreenshotJpegOpts{MaxWidth: c.MaxWidth, MaxHeight: c.MaxHeight, Quality: c.Quality}, target.opts...)
		if err != nil {
			return err
		}
		data = resp.RawBody()
	} else {
		resp, err := target.client.GetScreenshotPng(ctx, target.instance, &novnc.GetScreenshotPngOpts{MaxWidth: c.MaxWidth, MaxHeight: c.MaxHeight}, target.opts...)
		if err != nil {
			return err
		}
		data = resp.RawBody()
	}

	if c.Local == "-" {
		_, err := stdio.Stdout.Write(data)
		return err
	}

	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if c.Force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(c.Local, flags, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists; pass --force to overwrite it", c.Local)
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(c.Local)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(c.Local)
		return err
	}

	log.G(ctx).Info().Str("local", c.Local).Int("size", len(data)).Msg("screenshot written")
	return nil
}

type DesktopClickCmd struct {
	Target string  `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to click on."`
	X      *uint32 `arg:"" name:"x" optional:"" help:"Horizontal position to move the pointer to first. Give x and y, or neither to click where the pointer is."`
	Y      *uint32 `arg:"" name:"y" optional:"" help:"Vertical position to move the pointer to first."`

	DesktopPluginOpts
	Button string `name:"button" enum:"left,middle,right" default:"left" help:"Pointer button to click: left, middle or right." placeholder:"button"`
	Count  uint32 `name:"count" default:"1" help:"Number of clicks, from 1 to 10: 2 for a double click." placeholder:"count"`
}

func (DesktopClickCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Click at a position of the screen",
			Commands:    []string{"unikraft instance desktop click my-desktop 40 760"},
		},
		{
			Description: "Double-click with the right button where the pointer is",
			Commands:    []string{"unikraft instance desktop click my-desktop --button right --count 2"},
		},
	}
}

func (c *DesktopClickCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	if (c.X == nil) != (c.Y == nil) {
		return errors.New("give both x and y, or neither")
	}

	target, err := resolveDesktopTarget(ctx, stdio, partition, c.Target, c.DesktopPluginOpts)
	if err != nil {
		return err
	}

	_, _, err = target.click(ctx, c.X, c.Y, c.Button, c.Count)
	return err
}

type DesktopMoveCmd struct {
	Target string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to move the pointer on."`
	X      uint32 `arg:"" name:"x" help:"Horizontal position, from the left."`
	Y      uint32 `arg:"" name:"y" help:"Vertical position, from the top."`

	DesktopPluginOpts
}

func (DesktopMoveCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Move the pointer to a position of the screen",
			Commands:    []string{"unikraft instance desktop move my-desktop 640 400"},
		},
	}
}

func (c *DesktopMoveCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	target, err := resolveDesktopTarget(ctx, stdio, partition, c.Target, c.DesktopPluginOpts)
	if err != nil {
		return err
	}

	return target.move(ctx, c.X, c.Y)
}

type DesktopTypeCmd struct {
	Target string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to type on."`
	Text   string `arg:"" name:"text" help:"Text to type into the focused window."`

	DesktopPluginOpts
}

func (DesktopTypeCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Type text into the focused window",
			Commands:    []string{"unikraft instance desktop type my-desktop 'hello world'"},
		},
	}
}

func (c *DesktopTypeCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	target, err := resolveDesktopTarget(ctx, stdio, partition, c.Target, c.DesktopPluginOpts)
	if err != nil {
		return err
	}

	return target.typeText(ctx, c.Text)
}

type DesktopKeyCmd struct {
	Target string   `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to press the keys on."`
	Keys   []string `arg:"" name:"keys" help:"X key names, or combinations of them joined by +, pressed one after the other."`

	DesktopPluginOpts
}

func (DesktopKeyCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Select the address bar of a browser, and press Enter",
			Commands:    []string{"unikraft instance desktop key my-desktop ctrl+l Return"},
		},
	}
}

func (c *DesktopKeyCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	target, err := resolveDesktopTarget(ctx, stdio, partition, c.Target, c.DesktopPluginOpts)
	if err != nil {
		return err
	}

	return target.pressKeys(ctx, c.Keys)
}

type DesktopScreenCmd struct {
	Target string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to show the screen size of."`

	DesktopPluginOpts
}

func (c *DesktopScreenCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	target, err := resolveDesktopTarget(ctx, stdio, partition, c.Target, c.DesktopPluginOpts)
	if err != nil {
		return err
	}

	width, height, err := target.screen(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdio.Stdout, "%dx%d\n", width, height)
	return err
}

type DesktopResizeCmd struct {
	Target string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instance to resize the screen of."`
	Width  uint32 `arg:"" name:"width" help:"New width of the screen."`
	Height uint32 `arg:"" name:"height" help:"New height of the screen."`

	DesktopPluginOpts
}

func (DesktopResizeCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Make the screen 1280x800 pixels",
			Commands:    []string{"unikraft instance desktop resize my-desktop 1280 800"},
		},
	}
}

func (c *DesktopResizeCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	target, err := resolveDesktopTarget(ctx, stdio, partition, c.Target, c.DesktopPluginOpts)
	if err != nil {
		return err
	}

	return target.resize(ctx, c.Width, c.Height)
}

// desktopTarget is the noVNC plugin of a running instance.
type desktopTarget struct {
	client   *novnc.Client
	instance platform.Instance
	opts     []novnc.Option
}

func resolveDesktopTarget(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition, target string, opts DesktopPluginOpts) (desktopTarget, error) {
	instance, err := resolvePluginInstance(ctx, stdio, partition, target, SandboxPluginOpts(opts))
	if err != nil {
		return desktopTarget{}, err
	}

	return desktopTargetFor(ctx, instance, opts.PluginName)
}

func desktopTargetFor(ctx context.Context, instance Instance, plugin string) (desktopTarget, error) {
	c, err := metroClientFor(ctx, instance)
	if err != nil {
		return desktopTarget{}, err
	}

	nc := c.Novnc(plugin)
	if nc.Client == nil {
		return desktopTarget{}, fmt.Errorf("metro %q has no plugin client for %q", c.Metro.Name, plugin)
	}
	return desktopTarget{client: nc.Client, instance: instance.Instance, opts: nc.Opts}, nil
}

// click clicks button count times, at x, y if set, and returns the pointer position.
func (t desktopTarget) click(ctx context.Context, x, y *uint32, button string, count uint32) (uint32, uint32, error) {
	req := &novnc.ClickRequest{X: x, Y: y}
	if button != "" {
		req.Button = new(novnc.PointerButton(button))
	}
	if count != 0 {
		req.Count = new(count)
	}

	resp, err := t.client.ClickPointer(ctx, t.instance, req, t.opts...)
	if err != nil {
		return 0, 0, err
	}
	if resp.Data == nil {
		return 0, 0, errors.New("the plugin answered without the pointer position")
	}
	return resp.Data.X, resp.Data.Y, nil
}

func (t desktopTarget) move(ctx context.Context, x, y uint32) error {
	_, err := t.client.MovePointer(ctx, t.instance, &novnc.MovePointerRequest{X: x, Y: y}, t.opts...)
	return err
}

func (t desktopTarget) typeText(ctx context.Context, text string) error {
	_, err := t.client.TypeText(ctx, t.instance, &novnc.TypeRequest{Text: text}, t.opts...)
	return err
}

func (t desktopTarget) pressKeys(ctx context.Context, keys []string) error {
	_, err := t.client.PressKeys(ctx, t.instance, &novnc.PressKeysRequest{Keys: keys}, t.opts...)
	return err
}

func (t desktopTarget) screen(ctx context.Context) (uint32, uint32, error) {
	resp, err := t.client.GetScreen(ctx, t.instance, t.opts...)
	if err != nil {
		return 0, 0, err
	}
	if resp.Data == nil {
		return 0, 0, errors.New("the plugin answered without the screen size")
	}
	return resp.Data.Width, resp.Data.Height, nil
}

func (t desktopTarget) resize(ctx context.Context, width, height uint32) error {
	_, err := t.client.ResizeScreen(ctx, t.instance, &novnc.ResizeScreenRequest{Width: width, Height: height}, t.opts...)
	return err
}
