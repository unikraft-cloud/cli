// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package multimetro

import (
	"context"
	"fmt"
	"strings"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/x/log"
	"unikraft.com/x/ptr"

	"unikraft.com/cli/internal/config"
	"unikraft.com/cli/internal/httpclient"
)

// ErrNoMetros is returned when the profile has no metros to connect to.
type ErrNoMetros struct {
	Profile string
}

func (e ErrNoMetros) Error() string {
	return fmt.Sprintf("profile %q has no metros configured", e.Profile)
}

type MetroClient struct {
	platform.Client
	Metro   config.Metro
	sandbox *SandboxClient
	novnc   *NovncClient
}

func NewClient(ctx context.Context) (*group.Group[MetroClient], error) {
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return nil, err
	}

	metros, err := Metros(ctx, profile)
	if err != nil {
		return nil, err
	}
	if len(metros) == 0 && profile.ControlPlane == "" {
		return nil, ErrNoMetros{Profile: profile.Name}
	}
	g := group.New[MetroClient]().WithNotFound(NotFound)
	for _, metro := range metros {
		httpClient := httpclient.GetClient(ptr.ZeroIfNil(metro.Insecure))
		copts := []platform.ClientOption{
			platform.WithHTTPClient(httpClient),
			platform.WithToken(profile.Token),
			platform.WithDefaultMetro(metro.URL()),
		}
		g = g.WithClient(
			metro.Name,
			MetroClient{
				Client:  platform.NewClient(copts...),
				Metro:   metro,
				sandbox: newSandboxClient(copts, httpClient),
				novnc:   newNovncClient(copts, httpClient),
			},
		)
	}

	g = g.Filter(filterMetrosFromCtx(ctx, g.Names()))
	log.G(ctx).
		Trace().
		Strs("metros", g.Names()).
		Msg("initializing platform clients")

	return g, nil
}

// Metros returns the metros of the profile, or the ones of its control plane
// when it stores none.
func Metros(ctx context.Context, profile *config.Profile) ([]config.Metro, error) {
	if len(profile.Metros) > 0 || profile.ControlPlane == "" {
		return profile.Metros, nil
	}
	return GetMetros(ctx, profile)
}

func GetMetros(ctx context.Context, profile *config.Profile) ([]config.Metro, error) {
	log.G(ctx).Trace().
		Str("controlplane", profile.ControlPlane).
		Msg("fetching metros")

	client, err := NewControlClientFromProfile(profile)
	if err != nil {
		return nil, err
	}

	metroResp, err := client.ListMetros(ctx)
	if err != nil {
		return nil, err
	}
	if metroResp == nil || metroResp.Data == nil {
		return nil, nil
	}

	var metros []config.Metro
	for _, metro := range metroResp.Data.Metros {
		metros = append(metros, config.Metro{
			Name:     metro.Name,
			Endpoint: metro.Endpoint,
			Location: strings.ToLower(metro.IataCode),
		})
	}
	return metros, nil
}
