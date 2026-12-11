// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"path"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"unikraft.com/cloud/plugins/novnc"
	"unikraft.com/cloud/sdk/plugins/sandbox"
	"unikraft.com/x/shell"

	"unikraft.com/cli/internal/config"
	"unikraft.com/cli/internal/mcp"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	modelmcp "unikraft.com/cli/pkg/model/mcp"
	xstdio "unikraft.com/x/stdio"
)

// mcpInstanceCommands runs the MCP instance tools with the CLI's own commands.
type mcpInstanceCommands struct{}

func (mcpInstanceCommands) Start(ctx context.Context, stdio xstdio.Stdio, instances []string) error {
	return (&InstancesStartCmd{Targets: instances, FormatOpts: modelmcp.JSONFormat()}).Run(ctx, stdio)
}

func (mcpInstanceCommands) Stop(ctx context.Context, stdio xstdio.Stdio, instances []string, opts mcp.InstanceStopOptions) error {
	return (&InstancesStopCmd{
		Targets:      instances,
		Force:        opts.Force,
		DrainTimeout: opts.DrainTimeout,
		FormatOpts:   modelmcp.JSONFormat(),
	}).Run(ctx, stdio)
}

func (mcpInstanceCommands) Restart(ctx context.Context, stdio xstdio.Stdio, instances []string, opts mcp.InstanceStopOptions) error {
	return (&InstancesRestartCmd{
		Targets:      instances,
		Force:        opts.Force,
		DrainTimeout: opts.DrainTimeout,
		FormatOpts:   modelmcp.JSONFormat(),
	}).Run(ctx, stdio)
}

func (mcpInstanceCommands) Suspend(ctx context.Context, stdio xstdio.Stdio, instances []string, drainTimeout types.DurationMS) error {
	return (&InstancesSuspendCmd{
		Targets:      instances,
		DrainTimeout: drainTimeout,
		FormatOpts:   modelmcp.JSONFormat(),
	}).Run(ctx, stdio)
}

func (mcpInstanceCommands) Logs(ctx context.Context, stdio xstdio.Stdio, instance string, tail int) error {
	return (&InstancesLogsCmd{Targets: []string{instance}, Tail: new(tail)}).Run(ctx, stdio)
}

type mcpProfileUseArgs struct {
	Name string `json:"name,omitzero" jsonschema:"Profile to switch to. Leave it out to only list the profiles."`
}

func addProfileUseTool(ctx context.Context, tools *modelmcp.Tools, partition *model.Partition) error {
	cfg := config.G(ctx)
	if _, pinned := cfg.OverriddenCurrentProfile(); pinned || cfg.CurrentProfileName() == config.EnvProfile {
		return nil
	}
	return tools.AddTool("profile", &sdk.Tool{
		Name:        "profile_use",
		Title:       "Use a profile",
		Description: "Without name, list the profiles. With name, switch every tool to that profile. Switching sets the default profile in the configuration file like unikraft profile use, so it also applies to the CLI and to other servers started without --profile. Returns the profiles; active marks the one in use.",
		Annotations: modelmcp.MutatingAnnotations(),
	}, true, func(ctx context.Context, in mcpProfileUseArgs, stdio xstdio.Stdio) error {
		if in.Name != "" {
			if err := (&UseCmd{Name: in.Name}).Run(ctx, config.G(ctx)); err != nil {
				return err
			}
		}
		return (&cmd.ModelListCmd[Profile]{FormatOpts: modelmcp.JSONFormat()}).Run(ctx, stdio, partition)
	})
}

type mcpSandboxCommands struct {
	partition *model.Partition
}

func (c mcpSandboxCommands) Exec(ctx context.Context, stdio xstdio.Stdio, instance string, opts mcp.SandboxExecOptions) (int, error) {
	target, err := c.target(ctx, instance)
	if err != nil {
		return 0, err
	}
	var run *sandbox.Cmd
	if opts.Cmdline != "" {
		run = target.CommandLine(ctx, opts.Cmdline)
	} else {
		run = target.CommandArgs(ctx, opts.Args)
	}
	run.Dir = opts.Dir
	run.Env = opts.Env
	run.Stdin = strings.NewReader(opts.Stdin)
	run.Stdout = stdio.Stdout
	run.Stderr = stdio.Stdout
	return shell.ExitStatus(run.Run())
}

func (c mcpSandboxCommands) ReadFile(ctx context.Context, instance, remote string) ([]byte, error) {
	target, err := c.target(ctx, instance)
	if err != nil {
		return nil, err
	}
	return target.ReadFile(ctx, remote, modelmcp.MaxOutput)
}

func (c mcpSandboxCommands) WriteFile(ctx context.Context, instance, remote string, data []byte, opts mcp.SandboxWriteOptions) error {
	target, err := c.target(ctx, instance)
	if err != nil {
		return err
	}
	if opts.Parents {
		if err := target.Mkdir(ctx, path.Dir(remote), true); err != nil {
			return err
		}
	}
	return target.WriteFile(ctx, remote, data, opts.Append)
}

func (c mcpSandboxCommands) target(ctx context.Context, instance string) (sandbox.Target, error) {
	inst, err := mcpPluginInstance(ctx, c.partition, instance, sandbox.PluginName, defaultPluginImage)
	if err != nil {
		return sandbox.Target{}, err
	}
	return sandboxTargetFor(ctx, inst, sandbox.PluginName)
}

// mcpPluginInstance is the running instance with plugin loaded, else an error that tells the agent what to do.
func mcpPluginInstance(ctx context.Context, partition *model.Partition, instance, plugin, image string) (Instance, error) {
	inst, err := lookupInstance(ctx, partition, instance)
	if err != nil {
		return Instance{}, err
	}
	if cause := missingPlugin(inst, plugin); cause != nil {
		if _, ok := pendingPlugin(inst, plugin); ok {
			return Instance{}, fmt.Errorf("instance %q has plugin %q attached but not loaded yet; restart it with instance_control", inst.Name, plugin)
		}
		return Instance{}, fmt.Errorf("%w; attach it with instance_edit by adding plugins name=%s,image=%s, then restart the instance with instance_control", cause, plugin, image)
	}
	if !inst.State.IsRunning() {
		return Instance{}, fmt.Errorf("instance %q is not running (state: %s); start it with instance_control", inst.Name, string(inst.State))
	}
	return inst, nil
}

type mcpDesktopCommands struct {
	partition *model.Partition
}

func (c mcpDesktopCommands) Screenshot(ctx context.Context, instance string, maxWidth, maxHeight uint32) (mcp.DesktopScreenshot, error) {
	target, err := c.target(ctx, instance)
	if err != nil {
		return mcp.DesktopScreenshot{}, err
	}

	width, height, err := target.screen(ctx)
	if err != nil {
		return mcp.DesktopScreenshot{}, err
	}

	opts := &novnc.GetScreenshotPngOpts{}
	if maxWidth != 0 {
		opts.MaxWidth = new(maxWidth)
	}
	if maxHeight != 0 {
		opts.MaxHeight = new(maxHeight)
	}
	resp, err := target.client.GetScreenshotPng(ctx, target.instance, opts, target.opts...)
	if err != nil {
		return mcp.DesktopScreenshot{}, err
	}
	config, err := png.DecodeConfig(bytes.NewReader(resp.RawBody()))
	if err != nil {
		return mcp.DesktopScreenshot{}, fmt.Errorf("reading the screenshot: %w", err)
	}

	return mcp.DesktopScreenshot{
		PNG:          resp.RawBody(),
		Width:        uint32(config.Width),
		Height:       uint32(config.Height),
		ScreenWidth:  width,
		ScreenHeight: height,
	}, nil
}

func (c mcpDesktopCommands) Click(ctx context.Context, instance string, opts mcp.DesktopClickOptions) (uint32, uint32, error) {
	target, err := c.target(ctx, instance)
	if err != nil {
		return 0, 0, err
	}
	return target.click(ctx, opts.X, opts.Y, opts.Button, opts.Count)
}

func (c mcpDesktopCommands) Move(ctx context.Context, instance string, x, y uint32) error {
	target, err := c.target(ctx, instance)
	if err != nil {
		return err
	}
	return target.move(ctx, x, y)
}

func (c mcpDesktopCommands) Type(ctx context.Context, instance, text string) error {
	target, err := c.target(ctx, instance)
	if err != nil {
		return err
	}
	return target.typeText(ctx, text)
}

func (c mcpDesktopCommands) Key(ctx context.Context, instance string, keys []string) error {
	target, err := c.target(ctx, instance)
	if err != nil {
		return err
	}
	return target.pressKeys(ctx, keys)
}

func (c mcpDesktopCommands) Resize(ctx context.Context, instance string, width, height uint32) error {
	target, err := c.target(ctx, instance)
	if err != nil {
		return err
	}
	return target.resize(ctx, width, height)
}

func (c mcpDesktopCommands) target(ctx context.Context, instance string) (desktopTarget, error) {
	inst, err := mcpPluginInstance(ctx, c.partition, instance, novnc.PluginName, defaultDesktopPluginImage)
	if err != nil {
		return desktopTarget{}, err
	}
	return desktopTargetFor(ctx, inst, novnc.PluginName)
}
