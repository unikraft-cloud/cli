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

	buildapi "unikraft.com/cloud/sdk/build"
	"unikraft.com/x/log"

	"unikraft.com/cli/internal/config"
	"unikraft.com/cli/internal/mcp"
	"unikraft.com/cli/pkg/model"
	modelmcp "unikraft.com/cli/pkg/model/mcp"
	xstdio "unikraft.com/x/stdio"
)

type mcpBuildCommands struct {
	partition *model.Partition
}

func addBuildTools(ctx context.Context, tools *modelmcp.Tools, partition *model.Partition) error {
	return errors.Join(
		tools.AddListTool[Build](ctx),
		mcp.AddBuildTools(tools, mcpBuildCommands{partition: partition}, !hosted(ctx)),
	)
}

func (c mcpBuildCommands) Create(ctx context.Context, stdio xstdio.Stdio, opts mcp.BuildOptions) error {
	var src *buildapi.Source
	switch {
	case opts.Git != "":
		src = new(buildapi.Git(opts.Git, opts.Ref))
	case opts.URL != "":
		src = new(buildapi.URL(opts.URL))
	case hosted(ctx):
		return errors.New("the server does not send its own files, use git or url")
	}
	if src != nil && opts.Subdir != "" {
		src = new(src.WithSubdir(opts.Subdir))
	}

	build := &ImageBuildCmd{
		Input:   opts.Dir,
		Output:  opts.Output,
		Arch:    opts.Arch,
		NoCache: opts.NoCache,
		Metro:   opts.Metro,
		Builder: opts.Builder,
	}
	for name, value := range opts.BuildArgs {
		build.BuildArg = append(build.BuildArg, name+"="+value)
	}
	client, req, s, err := build.prepareRemote(ctx, config.G(ctx), src)
	if err != nil {
		return err
	}
	b, err := client.CreateBuild(ctx, req)
	if err != nil {
		if s != nil {
			s.Close()
		}
		return err
	}
	if s != nil {
		go func() {
			defer s.Close()
			ctx := context.WithoutCancel(ctx)
			if err := followRemote(ctx, client, b, s, io.Discard); err != nil {
				log.G(ctx).Warn().Err(err).Str("id", b.ID).Msg("build did not succeed")
			}
		}()
	}

	if c.partition != nil {
		if err := addImageToPartition(ctx, c.partition, *req.Output[0].Image); err != nil {
			return fmt.Errorf("adding built image to partition: %w", err)
		}
	}
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return err
	}
	created, err := buildOf(profile, *b)
	if err != nil {
		return err
	}
	return modelmcp.JSONFormat().Output.Print(ctx, stdio.Stdout, nil, Build{}, created)
}

func (mcpBuildCommands) Logs(ctx context.Context, build string) (io.ReadCloser, error) {
	client, _, err := builderClientOf(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := client.GetBuild(ctx, build); err != nil {
		return nil, err
	}
	return client.PlainLogs(ctx, build), nil
}
