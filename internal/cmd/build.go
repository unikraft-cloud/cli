// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"strings"

	"unikraft.com/x/kingkong"

	"unikraft.com/cli/internal/types"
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

	Remote *string  `env:"UNIKRAFT_BUILD_URL" type:"optional" placeholder:"url" help:"Build on the build service at this URL and push the image from there, instead of building locally. Defaults to the build_url of the profile, or https://controlplane.unikraft.com. Write a URL as --remote=<url>, because the flag does not take the next argument. Creates a builder with the default sizes if you have none. To set the sizes, use the --builder flags or 'unikraft builder create'."`
	Metro  []string `placeholder:"metro" help:"Metros that a remote build may run in, by name or API URL. Defaults to the build service's choice."`

	Builder       string              `placeholder:"name" help:"Name of the builder that runs a remote build. A builder that does not exist yet is created. Defaults to default."`
	BuilderVCPUs  int32               `name:"builder-vcpus" placeholder:"n" help:"Number of vCPUs of the builder, within the range the plan allows. A builder that exists must have this number. Defaults to the build service's."`
	BuilderMemory types.SizeMebibytes `placeholder:"size" help:"Memory of the builder, within the range the plan allows. A builder that exists must have this size. Defaults to the build service's."`
	BuilderCache  types.SizeMebibytes `placeholder:"size" help:"Size of the builder's cache volume. A builder that exists must have this size. Defaults to the build service's."`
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
