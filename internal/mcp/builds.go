// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package mcp

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	modelmcp "unikraft.com/cli/pkg/model/mcp"
	xstdio "unikraft.com/x/stdio"
)

type BuildCommands interface {
	Create(ctx context.Context, stdio xstdio.Stdio, opts BuildOptions) error
	Logs(ctx context.Context, build string) (io.ReadCloser, error)
}

type BuildOptions struct {
	Output    string            `json:"output" jsonschema:"Image to push, with a tag, such as my-org/my-app:latest."`
	Dir       string            `json:"dir,omitzero" jsonschema:"Absolute path, on the machine that runs this server, of the project directory, Kraftfile or Dockerfile to build. A directory without a Kraftfile is built from its Dockerfile. The server sends the files as the build needs them, so the build fails if the server stops before the build ends."`
	Git       string            `json:"git,omitzero" jsonschema:"HTTPS URL of the git repository to build, cloned without credentials."`
	Ref       string            `json:"ref,omitzero" jsonschema:"Branch, tag or commit of git to build. Defaults to the default branch."`
	URL       string            `json:"url,omitzero" jsonschema:"HTTPS URL of the tarball to build."`
	Subdir    string            `json:"subdir,omitzero" jsonschema:"Directory inside git or url that holds the project. Defaults to the root."`
	Arch      []string          `json:"arch,omitzero" jsonschema:"Architectures to build for, such as x86_64 or arm64. Defaults to the targets of the Kraftfile, or to x86_64."`
	BuildArgs map[string]string `json:"build_args,omitzero" jsonschema:"Values of the Dockerfile's ARGs, by name. The build keeps them readable, so pass no credentials."`
	NoCache   bool              `json:"no_cache,omitzero" jsonschema:"Ignore the builder's cache."`
	Metro     []string          `json:"metro,omitzero" jsonschema:"Metros that the build may run in. Defaults to the build service's choice."`
	Builder   string            `json:"builder,omitzero" jsonschema:"Name of the builder that runs the build. A builder that does not exist yet is created. Defaults to default."`
}

type buildLogsArgs struct {
	Key  string `json:"key"`
	Tail int    `json:"tail,omitzero" jsonschema:"How many lines from the end of the log to return. Defaults to 200, at most 1000."`
}

var errBuildRuns = errors.New("the build still runs")

const (
	buildLogsWait   = 5 * time.Second
	maxBuildLogTail = 1000
	buildRuns       = "The build still runs: read build_logs again for the rest."
)

func AddBuildTools(tools *modelmcp.Tools, commands BuildCommands, local bool) error {
	create, err := jsonschema.For[BuildOptions](nil)
	if err != nil {
		return err
	}
	sources := "dir, git or url"
	if !local {
		delete(create.Properties, "dir")
		sources = "git or url"
	}
	logs, err := schemaWithKey[buildLogsArgs]("key", "ID of the build, as build_create and build_list return it.")
	if err != nil {
		return err
	}
	return errors.Join(
		tools.AddTool("build", &mcp.Tool{
			Name:        "build_create",
			Title:       "Start a build",
			Description: fmt.Sprintf("Start the build of an image on the build service, from exactly one source: %s. The service pushes the image to output. Returns the build at once, while it still runs: pass its id as a key to build_list for its status and to build_logs for its progress. Once the status is succeeded, instance_create can run the image.", sources),
			InputSchema: create,
			Annotations: modelmcp.MutatingAnnotations(),
		}, true, func(ctx context.Context, in BuildOptions, stdio xstdio.Stdio) error {
			given := 0
			for _, source := range []string{in.Dir, in.Git, in.URL} {
				if source != "" {
					given++
				}
			}
			switch {
			case given != 1:
				return fmt.Errorf("give exactly one source: %s", sources)
			case in.Dir != "" && !filepath.IsAbs(in.Dir):
				return fmt.Errorf("dir %q is not an absolute path", in.Dir)
			case in.Ref != "" && in.Git == "":
				return errors.New("ref applies only to git")
			case in.Subdir != "" && in.Dir != "":
				return errors.New("subdir applies only to git and url")
			case in.Builder == "local":
				return errors.New("builder local is not on the build service: leave builder out for the default")
			}
			return commands.Create(ctx, stdio, in)
		}),
		tools.AddTool("build", &mcp.Tool{
			Name:        "build_logs",
			Title:       "Build logs",
			Description: "Read the last lines of the log of a build; the first place to look when a build fails. Returns plain text. For a build that still runs it returns the log so far. A build that failed is reported as an error after its log.",
			InputSchema: logs,
			Annotations: modelmcp.ReadOnlyAnnotations(),
		}, false, func(ctx context.Context, in buildLogsArgs, stdio xstdio.Stdio) error {
			ctx, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			r, err := commands.Logs(ctx, in.Key)
			if err != nil {
				return err
			}
			defer r.Close()
			defer time.AfterFunc(buildLogsWait, func() { cancel(errBuildRuns) }).Stop()

			tail := min(cmp.Or(in.Tail, defaultLogTail), maxBuildLogTail)
			var lines []string
			size := 0
			scanner := bufio.NewScanner(r)
			scanner.Buffer(nil, modelmcp.MaxOutput)
			for scanner.Scan() {
				lines = append(lines, scanner.Text())
				size += len(scanner.Bytes()) + 1
				for len(lines) > tail || size > modelmcp.MaxOutput-len(buildRuns)-1 {
					size -= len(lines[0]) + 1
					lines[0] = ""
					lines = lines[1:]
				}
			}
			for _, line := range lines {
				if _, err := fmt.Fprintln(stdio.Stdout, line); err != nil {
					return err
				}
			}
			if errors.Is(context.Cause(ctx), errBuildRuns) {
				_, err := fmt.Fprintln(stdio.Stdout, buildRuns)
				return err
			}
			return scanner.Err()
		}),
	)
}
