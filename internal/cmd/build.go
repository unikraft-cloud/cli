// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"strings"

	"unikraft.com/x/kingkong"
)

type ImageBuildCmd struct {
	Input  string   `arg:"" default:"." help:"Path to the project directory, Kraftfile, or Dockerfile. A directory without a Kraftfile is built from its Dockerfile."`
	Output string   `short:"o" help:"Output destination. A remote build needs an image with a tag, such as my-org/my-app:latest."`
	Arch   []string `help:"Only build the Kraftfile targets of these architectures. Defaults to every declared target, or x86_64 when only a runtime is declared. A local build requires it when the project declares no targets and no runtime, such as a bare Dockerfile. A remote build of such a project defaults to x86_64." example:"x86_64,arm64"`

	// similar to docker compose build
	BuildArg []string `sep:"none" help:"Set build-time variables."`
	NoCache  bool     `help:"Do not use cache when building the image."`
	Secret   []string `sep:"none" help:"Secret to expose to the build (format: \"id=mysecret[,src=/local/secret]\")."`
	SSH      []string `sep:"none" help:"SSH agent socket or keys to expose to the build (format: \"default|<id>[=<socket>|<key>[,<key>]]\")."`

	Insecure []string `help:"Allow insecure (HTTP/unverified TLS) connections to registries. Specify hostnames to restrict, or omit to apply to all." type:"optional"`

	Builder string   `default:"local" placeholder:"name" help:"Builder that runs the build. 'local' builds on this machine. Any other name builds on that builder of the build service, which pushes the image from there. 'default' is the default builder of the build service. The build service creates a builder that does not exist yet with the default sizes. To set the sizes, use 'unikraft builder create'. The URL of the build service is $UNIKRAFT_BUILD_URL, else the build_url of the profile, else https://controlplane.unikraft.com."`
	Metro   []string `placeholder:"metro" help:"Metros that a remote build may run in, by name or API URL. Defaults to the build service's choice."`

	Pin []string `placeholder:"metro" completion-predictor:"resource-key-metro" help:"After the push, pull the image on these metros and pin it in their node cache. Needs --output with an image in a registry."`
}

func (ImageBuildCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Build the project in the current directory",
			Commands: []string{
				"unikraft image build .",
			},
		},
		{
			Description: "Build and publish an image from a Kraftfile",
			Commands: []string{
				"unikraft image build . --output my-org/my-app:latest",
			},
		},
		{
			Description: "Build from a Dockerfile without a Kraftfile",
			Commands: []string{
				"unikraft image build ./Dockerfile --arch x86_64 --output my-org/my-app:latest",
			},
		},
		{
			Description: "Build with custom build arguments",
			Commands: []string{
				"unikraft image build ./app --build-arg VERSION=1.2.3 --build-arg COMMIT=abc123",
			},
		},
		{
			Description: "Build with secret and SSH access",
			Commands: []string{
				"unikraft image build . --secret id=npm,src=$HOME/.npmrc --ssh default=$SSH_AUTH_SOCK",
			},
		},
		{
			Description: "Build for arm64 and publish the image",
			Commands: []string{
				"unikraft image build . --arch arm64 --output my-org/my-app:latest",
			},
		},
		{
			Description: "Build, publish and pin the image on two metros",
			Commands: []string{
				"unikraft image build . --output my-org/my-app:latest --pin fra,sfo",
			},
		},
		{
			Description: "Build and save to a local OCI archive",
			Commands: []string{
				"unikraft image build . --output ./dist/my-app.oci.tar",
			},
		},
	}
}

type BuildCmd struct {
	ImageBuildCmd `embed:""`
}

func (BuildCmd) Examples() []kingkong.Example {
	imageExamples := ImageBuildCmd{}.Examples()
	for i := range imageExamples {
		for j := range imageExamples[i].Commands {
			imageExamples[i].Commands[j] = strings.Replace(
				imageExamples[i].Commands[j],
				"unikraft image build",
				"unikraft build",
				1,
			)
		}
	}

	return imageExamples
}
