// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/MakeNowJust/heredoc"
	"github.com/docker/go-units"
	buildapi "unikraft.com/cloud/sdk/build"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"

	"unikraft.com/cli/internal/config"
	"unikraft.com/cli/internal/httpclient"
	"unikraft.com/cli/internal/mirror"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	xstdio "unikraft.com/x/stdio"
)

type BuilderCmd struct {
	cmd.ModelCmd[Builder]

	Create BuilderCreateCmd `cmd:"" help:"Create a builder that remote builds run on."`
	Get    BuilderGetCmd    `cmd:"" help:"Inspect a builder." aliases:"inspect,show"`
	List   BuilderListCmd   `cmd:"" help:"List builders." aliases:"ls"`
	Delete BuilderDeleteCmd `cmd:"" help:"Delete a builder and its cache." aliases:"rm,remove"`
	Du     BuilderDuCmd     `cmd:"" help:"Show the disk usage of a builder's cache."`
	Prune  BuilderPruneCmd  `cmd:"" help:"Free a builder's cache, keeping the builder."`
}

// Builder is a builder of the build service, and the builds the service runs on it.
type Builder struct {
	Name      string         `mirror:"status.name" field:",short" help:"Name of the builder."`
	Metro     string         `field:",short" help:"Metro the builder runs in."`
	IsDefault bool           `mirror:"status.default" field:"default,short" help:"Whether builds that name no builder run on it."`
	Running   int            `mirror:"status.builds.#" field:",short" help:"Number of builds running on the builder."`
	Waiting   int32          `mirror:"status.waiting_builds" field:",short" help:"Number of builds that have not started: waiting for a build slot or for their client's session."`
	MaxBuilds int32          `mirror:"status.max_builds" field:",short" help:"Number of builds that each replica of the build service runs on the builder at once."`
	Images    []string       `field:",long" help:"Images that the running builds push."`
	Instance  Link[Instance] `mirror:"status.instance" field:",long" help:"Instance the builder runs as, for its image, sizes and state."`

	Status buildapi.BuilderStatus `field:"-" json:"status"`
}

func (Builder) Type() model.Type {
	return model.Type{
		Name:  "builder",
		Names: "builders",
	}
}

func (b Builder) Key() model.Key {
	return model.StringKey(b.Name)
}

func (b Builder) Raw() any {
	return b.Status
}

func (b Builder) Fields(ctx context.Context) ([]model.Field, error) {
	return model.FieldsFromStruct(b)
}

func (Builder) Get(ctx context.Context, keys []string) ([]model.Model, error) {
	client, profile, err := builderClientOf(ctx)
	if err != nil {
		return nil, err
	}
	metro, _ := ctx.Value(builderMetroKey{}).(string)
	var results []model.Model
	for _, name := range keys {
		s, err := client.GetBuilder(ctx, name, buildapi.GetBuilderOptions{Metro: builderMetro(metro)})
		if err != nil {
			return results, builderError(err, name, metro)
		}
		b, err := builderOf(profile, *s)
		if err != nil {
			return results, err
		}
		results = append(results, b)
	}
	return results, nil
}

func (Builder) Default(ctx context.Context) (model.Model, error) {
	results, err := Builder{}.Get(ctx, []string{"default"})
	if err != nil {
		return nil, err
	}
	return results[0], nil
}

func (Builder) List(ctx context.Context) ([]model.Model, error) {
	client, profile, err := builderClientOf(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := client.ListBuilders(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]model.Model, 0, len(resp.Builders))
	for _, s := range resp.Builders {
		b, err := builderOf(profile, s)
		if err != nil {
			return nil, err
		}
		results = append(results, b)
	}
	return results, nil
}

func (Builder) Delete(ctx context.Context, keys []string) error {
	client, _, err := builderClientOf(ctx)
	if err != nil {
		return err
	}
	metro, _ := ctx.Value(builderMetroKey{}).(string)
	for _, name := range keys {
		if err := client.DeleteBuilder(ctx, name, buildapi.DeleteBuilderOptions{Metro: builderMetro(metro)}); err != nil {
			return builderError(err, name, metro)
		}
	}
	return nil
}

func (Builder) Examples() map[cmd.CmdType][]kingkong.Example {
	return map[cmd.CmdType][]kingkong.Example{
		cmd.CmdTypeGet: {
			{
				Description: "Show the builds on the builder of remote builds, and its instance",
				Commands:    []string{"unikraft builder get --remote https://build.example.com"},
			},
		},
		cmd.CmdTypeList: {
			{
				Description: "List the builders of the build service",
				Commands:    []string{"unikraft builder list --remote https://build.example.com"},
			},
		},
		cmd.CmdTypeDelete: {
			{
				Description: "Delete a builder and its cache",
				Commands:    []string{"unikraft builder delete ci --remote https://build.example.com"},
			},
		},
	}
}

// builderOf returns the builder of s, linking to its instance in the profile's metro of that endpoint.
func builderOf(profile *config.Profile, s buildapi.BuilderStatus) (Builder, error) {
	b := Builder{Status: s}
	if err := mirror.Mirror(b, &b); err != nil {
		return Builder{}, fmt.Errorf("could not mirror builder data: %w", err)
	}
	b.Metro = s.Instance.Metro
	for _, metro := range profile.Metros {
		if metro.Endpoint == s.Instance.Metro {
			b.Instance.Metro = metro.Name
			b.Metro = metro.Name
		}
	}
	for _, build := range s.Builds {
		for _, out := range build.Output {
			if out.Image != nil {
				b.Images = append(b.Images, *out.Image)
			}
		}
	}
	return b, nil
}

// builderRemoteKey holds the URL of the build service for the methods of Builder.
type builderRemoteKey struct{}

type builderMetroKey struct{}

type builderInsecureKey struct{}

func builderMetro(metro string) *string {
	if metro == "" {
		return nil
	}
	return &metro
}

type BuilderGetCmd struct {
	cmd.ModelGetCmd[Builder]
	Remote   string `env:"UNIKRAFT_BUILD_URL" placeholder:"url" help:"URL of the build service that manages the builder. Defaults to the build_url of the profile, or https://controlplane.unikraft.com."`
	Insecure bool   `help:"Skip the TLS verification of the build service."`
	Metro    string `placeholder:"metro" help:"Metro of the builder, by name or API URL. Defaults to the first metro that your builds may run in."`
}

func (c *BuilderGetCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	ctx = context.WithValue(ctx, builderRemoteKey{}, c.Remote)
	ctx = context.WithValue(ctx, builderInsecureKey{}, c.Insecure)
	return c.ModelGetCmd.Run(context.WithValue(ctx, builderMetroKey{}, c.Metro), stdio, nil)
}

type BuilderListCmd struct {
	cmd.ModelListCmd[Builder]
	Remote   string `env:"UNIKRAFT_BUILD_URL" placeholder:"url" help:"URL of the build service that manages the builders. Defaults to the build_url of the profile, or https://controlplane.unikraft.com."`
	Insecure bool   `help:"Skip the TLS verification of the build service."`
}

func (BuilderListCmd) Help() string {
	return heredoc.Doc(`
		List builders.

		Each replica of the build service runs up to max-builds builds on a
		builder at once, so running can be higher than max-builds. Waiting
		counts the builds that have not started: those that wait for a build
		slot and those that wait for their client's session.
	`)
}

func (c *BuilderListCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	ctx = context.WithValue(ctx, builderRemoteKey{}, c.Remote)
	return c.ModelListCmd.Run(context.WithValue(ctx, builderInsecureKey{}, c.Insecure), stdio, nil)
}

type BuilderDeleteCmd struct {
	cmd.ModelRemoveCmd[Builder]
	Remote   string `env:"UNIKRAFT_BUILD_URL" placeholder:"url" help:"URL of the build service that manages the builder. Defaults to the build_url of the profile, or https://controlplane.unikraft.com."`
	Insecure bool   `help:"Skip the TLS verification of the build service."`
	Metro    string `placeholder:"metro" help:"Metro of the builder, by name or API URL. Defaults to the first metro that your builds may run in."`
}

func (c *BuilderDeleteCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	ctx = context.WithValue(ctx, builderRemoteKey{}, c.Remote)
	ctx = context.WithValue(ctx, builderInsecureKey{}, c.Insecure)
	return c.ModelRemoveCmd.Run(context.WithValue(ctx, builderMetroKey{}, c.Metro), stdio, nil)
}

type BuilderCreateCmd struct {
	Name     string              `arg:"" optional:"" default:"default" help:"Name of the builder."`
	VCPUs    int32               `name:"vcpus" placeholder:"n" help:"Number of vCPUs of the builder, within the range the plan allows. Defaults to the build service's."`
	Memory   types.SizeMebibytes `placeholder:"size" help:"Memory of the builder, within the range the plan allows. Defaults to the build service's."`
	Cache    types.SizeMebibytes `placeholder:"size" help:"Size of the builder's cache volume. Defaults to the build service's."`
	Remote   string              `env:"UNIKRAFT_BUILD_URL" placeholder:"url" help:"URL of the build service that manages the builder. Defaults to the build_url of the profile, or https://controlplane.unikraft.com."`
	Insecure bool                `help:"Skip the TLS verification of the build service."`
	Metro    string              `placeholder:"metro" help:"Metro of the builder, by name or API URL. Defaults to the first metro that your builds may run in."`
}

func (BuilderCreateCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Create the builder of remote builds",
			Commands:    []string{"unikraft builder create --remote https://build.example.com"},
		},
	}
}

type BuilderDuCmd struct {
	Name     string `arg:"" optional:"" default:"default" help:"Name of the builder."`
	Remote   string `env:"UNIKRAFT_BUILD_URL" placeholder:"url" help:"URL of the build service that manages the builder. Defaults to the build_url of the profile, or https://controlplane.unikraft.com."`
	Insecure bool   `help:"Skip the TLS verification of the build service."`
	Metro    string `placeholder:"metro" help:"Metro of the builder, by name or API URL. Defaults to the first metro that your builds may run in."`
}

func (BuilderDuCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Show how much cache the builder of remote builds holds",
			Commands:    []string{"unikraft builder du --remote https://build.example.com"},
		},
	}
}

type BuilderPruneCmd struct {
	Name     string `arg:"" optional:"" default:"default" help:"Name of the builder."`
	Remote   string `env:"UNIKRAFT_BUILD_URL" placeholder:"url" help:"URL of the build service that manages the builder. Defaults to the build_url of the profile, or https://controlplane.unikraft.com."`
	Insecure bool   `help:"Skip the TLS verification of the build service."`
	Metro    string `placeholder:"metro" help:"Metro of the builder, by name or API URL. Defaults to the first metro that your builds may run in."`
}

func (BuilderPruneCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Free the cache of the builder of remote builds",
			Commands:    []string{"unikraft builder prune --remote https://build.example.com"},
		},
	}
}

func (c *BuilderCreateCmd) Run(ctx context.Context, cfg *config.Config) error {
	client, err := builderClient(cfg, c.Remote, c.Insecure)
	if err != nil {
		return err
	}
	b := buildapi.Builder{Name: &c.Name}
	if c.VCPUs != 0 {
		b.Vcpus = &c.VCPUs
	}
	if c.Memory != 0 {
		b.MemoryMb = new(int64(c.Memory))
	}
	if c.Cache != 0 {
		b.CacheMb = new(int64(c.Cache))
	}
	if _, err := client.CreateBuilder(ctx, b, buildapi.CreateBuilderOptions{Metro: builderMetro(c.Metro)}); err != nil {
		return err
	}
	log.G(ctx).Info().Str("name", c.Name).Msg("builder ready")
	return nil
}

func (c *BuilderDuCmd) Run(ctx context.Context, cfg *config.Config, stdio xstdio.Stdio) error {
	client, err := builderClient(cfg, c.Remote, c.Insecure)
	if err != nil {
		return err
	}
	u, err := client.GetBuilderUsage(ctx, c.Name, buildapi.GetBuilderUsageOptions{Metro: builderMetro(c.Metro)})
	if err != nil {
		return builderError(err, c.Name, c.Metro)
	}
	_, err = fmt.Fprintf(stdio.Stdout, "Reclaimable: %s\nTotal:       %s\n", units.BytesSize(float64(u.ReclaimableBytes)), units.BytesSize(float64(u.TotalBytes)))
	return err
}

func (c *BuilderPruneCmd) Run(ctx context.Context, cfg *config.Config) error {
	client, err := builderClient(cfg, c.Remote, c.Insecure)
	if err != nil {
		return err
	}
	resp, err := client.PruneBuilder(ctx, c.Name, buildapi.PruneBuilderOptions{Metro: builderMetro(c.Metro)})
	if err != nil {
		return builderError(err, c.Name, c.Metro)
	}
	log.G(ctx).Info().Str("freed", units.BytesSize(float64(resp.FreedBytes))).Msg("pruned the builder's cache")
	return nil
}

// builderClient returns the client of the build service at url, as the current profile.
func builderClient(cfg *config.Config, url string, insecure bool) (*buildapi.Client, error) {
	profile, err := cfg.CurrentProfile()
	if err != nil {
		return nil, err
	}
	url = cmp.Or(url, profile.BuildURL, buildapi.DefaultServer)
	if err := checkBuildURL(url); err != nil {
		return nil, err
	}
	return buildapi.New(url, buildapi.WithToken(profile.Token), buildapi.WithHTTPClient(httpclient.GetClient(profile.Insecure || insecure)))
}

func checkBuildURL(remote string) error {
	u, err := url.Parse(remote)
	if err != nil {
		return err
	}
	if u.Scheme == "http" {
		return fmt.Errorf("the build service %s must be https", remote)
	}
	return nil
}

// builderClientOf returns the client of the build service in ctx, and the current profile.
func builderClientOf(ctx context.Context) (*buildapi.Client, *config.Profile, error) {
	cfg := config.G(ctx)
	url, _ := ctx.Value(builderRemoteKey{}).(string)
	insecure, _ := ctx.Value(builderInsecureKey{}).(bool)
	client, err := builderClient(cfg, url, insecure)
	if err != nil {
		return nil, nil, err
	}
	profile, err := cfg.CurrentProfile()
	return client, profile, err
}

// builderError tells how to create the named builder when the service has none.
func builderError(err error, name, metro string) error {
	if apiErr, ok := errors.AsType[*buildapi.APIError](err); ok && apiErr.Code == buildapi.ErrorCodeNotFound {
		if metro != "" {
			return fmt.Errorf("there is no builder %s in metro %s: create it with unikraft builder create %s --metro %s", name, metro, name, metro)
		}
		return fmt.Errorf("there is no builder %s: create it with unikraft builder create %s", name, name)
	}
	return err
}
