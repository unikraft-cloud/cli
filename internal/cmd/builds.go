// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"context"
	"fmt"

	buildapi "unikraft.com/cloud/sdk/build"

	"unikraft.com/cli/internal/config"
	"unikraft.com/cli/internal/mirror"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/model"
)

type Build struct {
	ID       string             `mirror:"record.id" field:",short" help:"ID of the build."`
	Status   string             `mirror:"record.status" field:",short" help:"State of the build: waiting, running, succeeded, failed or cancelled."`
	Builder  string             `mirror:"record.builder" field:",short" help:"Builder the build runs on."`
	Metro    string             `mirror:"record.metro" field:",long" help:"Metro the build runs in."`
	Images   []string           `mirror:"record.output.#.image" field:",short" help:"Images that the build pushes."`
	Digests  []string           `mirror:"record.result.images.#.digest" field:",long" help:"Digests of the pushed images, once the build has succeeded."`
	Error    string             `mirror:"record.error.message" field:",short" help:"Why the build failed or was cancelled."`
	Created  types.RelativeTime `mirror:"record.created_at" field:",short" help:"Creation time."`
	Started  types.RelativeTime `mirror:"record.started_at" field:",long" help:"When the build started on its builder."`
	Finished types.RelativeTime `mirror:"record.finished_at" field:",long" help:"When the build reached a final state."`

	Record buildapi.Build `field:"-" json:"record"`
}

func (Build) Type() model.Type {
	return model.Type{
		Name:  "build",
		Names: "builds",
	}
}

func (b Build) Key() model.Key {
	return model.StringKey(b.ID)
}

func (b Build) Raw() any {
	return b.Record
}

func (b Build) Fields(ctx context.Context) ([]model.Field, error) {
	return model.FieldsFromStruct(b)
}

func (Build) Get(ctx context.Context, keys []string) ([]model.Model, error) {
	client, profile, err := builderClientOf(ctx)
	if err != nil {
		return nil, err
	}
	var results []model.Model
	for _, id := range keys {
		r, err := client.GetBuild(ctx, id)
		if err != nil {
			return results, err
		}
		b, err := buildOf(profile, *r)
		if err != nil {
			return results, err
		}
		results = append(results, b)
	}
	return results, nil
}

func (Build) List(ctx context.Context) ([]model.Model, error) {
	client, profile, err := builderClientOf(ctx)
	if err != nil {
		return nil, err
	}
	var results []model.Model
	opts := buildapi.ListBuildsOptions{Limit: new(int32(50))}
	for {
		resp, err := client.ListBuilds(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, r := range resp.Builds {
			b, err := buildOf(profile, r)
			if err != nil {
				return nil, err
			}
			results = append(results, b)
		}
		if resp.Next == nil {
			return results, nil
		}
		opts.After = resp.Next
	}
}

func buildOf(profile *config.Profile, r buildapi.Build) (Build, error) {
	b := Build{Record: r}
	if err := mirror.Mirror(b, &b); err != nil {
		return Build{}, fmt.Errorf("could not mirror build data: %w", err)
	}
	for _, metro := range profile.Metros {
		if metro.Endpoint == b.Metro {
			b.Metro = metro.Name
		}
	}
	return b, nil
}
