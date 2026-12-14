// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

//go:build !js

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"unikraft.com/x/log"
	"unikraft.com/x/version"

	"unikraft.com/cli/internal/branding"
	"unikraft.com/cli/internal/config"
	"unikraft.com/cli/internal/mcp"
	"unikraft.com/cli/pkg/mcpserver"
	"unikraft.com/cli/pkg/model"
	modelmcp "unikraft.com/cli/pkg/model/mcp"
	xstdio "unikraft.com/x/stdio"
)

func (c *MCPCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	if err := c.Check(); err != nil {
		return err
	}
	srv, err := NewMCPServer(ctx, stdio.Stderr, partition, *c)
	if err != nil {
		return err
	}
	log.G(ctx).Debug().Bool("read-only", c.ReadOnly).Msg("starting MCP server")
	return c.Serve(ctx, srv)
}

// NewMCPServer returns the server of unikraft mcp. pkg/mcpserver/cli serves
// it to other programs.
func NewMCPServer(ctx context.Context, stderr io.Writer, partition *model.Partition, c MCPCmd) (*mcpserver.Server, error) {
	if err := checkResources(c.Resources); err != nil {
		return nil, err
	}
	var logger *slog.Logger
	if log.G(ctx).GetLevel() <= log.DebugLevel {
		logger = slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	srv, err := c.Server(mcpserver.Options{
		Name:         branding.Name,
		Title:        branding.Product,
		WebsiteURL:   branding.WebsiteURL,
		Version:      version.Version,
		Instructions: mcp.Instructions(c.ReadOnly, c.Resources, c.DocsURL, mcpserver.DocsURI(branding.Name)),
		Logger:       logger,
		DocsURL:      c.DocsURL,
	})
	if err != nil {
		return nil, err
	}
	srv.MCP().AddReceivingMiddleware(reloadConfig)
	tools := modelmcp.New(srv.MCP(), modelmcp.Options{
		Partition: partition,
		ReadOnly:  c.ReadOnly,
		Resources: c.Resources,
		Stderr:    stderr,
	})
	if err := errors.Join(
		tools.AddListTool[Instance](ctx),
		tools.AddCreateTool[Instance](ctx,
			modelmcp.WithCreateDefault("autostart", true),
			modelmcp.WithCreateExample("image", "metro", "service.services", "resources.memory"),
		),
		tools.AddEditTool[Instance](ctx, modelmcp.WithEditNote(instanceEditNote)),
		tools.AddDeleteTool[Instance](ctx),
		tools.AddListTool[InstanceTemplate](ctx),
		tools.AddCreateTool[InstanceTemplate](ctx),
		tools.AddEditTool[InstanceTemplate](ctx),
		tools.AddDeleteTool[InstanceTemplate](ctx),
		tools.AddListTool[InstanceCheckpoint](ctx),
		tools.AddCreateTool[InstanceCheckpoint](ctx),
		tools.AddEditTool[InstanceCheckpoint](ctx),
		tools.AddDeleteTool[InstanceCheckpoint](ctx),
		tools.AddListTool[Volume](ctx),
		tools.AddCreateTool[Volume](ctx, modelmcp.WithCreateExample("metro", "size", "access-mode", "filesystem")),
		tools.AddEditTool[Volume](ctx),
		tools.AddDeleteTool[Volume](ctx),
		tools.AddListTool[VolumeTemplate](ctx),
		tools.AddCreateTool[VolumeTemplate](ctx),
		tools.AddEditTool[VolumeTemplate](ctx),
		tools.AddDeleteTool[VolumeTemplate](ctx),
		tools.AddListTool[ServiceGroup](ctx),
		tools.AddCreateTool[ServiceGroup](ctx, modelmcp.WithCreateExample("metro", "domains", "autokill")),
		tools.AddEditTool[ServiceGroup](ctx),
		tools.AddDeleteTool[ServiceGroup](ctx),
		tools.AddListTool[Certificate](ctx),
		tools.AddCreateTool[Certificate](ctx),
		tools.AddEditTool[Certificate](ctx),
		tools.AddDeleteTool[Certificate](ctx),
		tools.AddListTool[ImageEntry](ctx),
		tools.AddGetTool[Image](ctx, imageGetDescription),
		tools.AddDeleteTool[Image](ctx),
		tools.AddListTool[Metro](ctx),
		addProfileUseTool(ctx, tools, partition),
		mcp.AddInstanceTools(tools, mcpInstanceCommands{}),
		mcp.AddSandboxTools(tools, mcpSandboxCommands{partition: partition}),
		addBuildTools(ctx, tools, partition),
	); err != nil {
		return nil, err
	}
	return srv, nil
}

func reloadConfig(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		if _, ok := req.(*sdk.CallToolRequest); ok && config.G(ctx).Path != "" {
			started := config.G(ctx)
			profile, _ := started.OverriddenCurrentProfile()
			cfg, err := loadConfig(started.Path, profile)
			if err != nil {
				var res sdk.CallToolResult
				res.SetError(err)
				return &res, nil
			}
			ctx = config.WithConfig(ctx, cfg)
		}
		return next(ctx, method, req)
	}
}

func checkResources(names []string) error {
	var unknown []string
	for _, name := range names {
		if !slices.Contains(mcpResourceTypes, modelmcp.NormalizeName(name)) {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	return fmt.Errorf("--resources: unknown resource types: %s; known: %s",
		strings.Join(unknown, ", "), strings.Join(mcpResourceTypes, ", "))
}
