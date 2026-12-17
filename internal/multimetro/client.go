// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package multimetro

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/x/log"
	"unikraft.com/x/ptr"

	"unikraft.com/cli/internal/httpclient"
	"unikraft.com/cli/pkg/config"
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
}

// clientKey is how G finds the scope in a context.Context.
type clientKey struct{}

// scope holds the client that all calls to G in one scope share.
type scope struct {
	mu     sync.Mutex
	config *config.Config
	group  *group.Group[MetroClient]
}

// WithClient returns ctx with a new scope, in which all calls to G share one
// client.
func WithClient(ctx context.Context) context.Context {
	return context.WithValue(ctx, clientKey{}, &scope{})
}

// G returns the client of the scope of ctx, for the metros that ctx selects.
// It makes a new client when ctx has no scope or a different configuration.
func G(ctx context.Context) (*group.Group[MetroClient], error) {
	s, ok := ctx.Value(clientKey{}).(*scope)
	if !ok {
		s = &scope{}
	}
	cfg := config.G(ctx)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.group == nil || s.config != cfg {
		profile, err := cfg.CurrentProfile()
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
		warn := NewWarningHandler()
		for _, metro := range metros {
			httpClient := httpclient.GetClient(ptr.ZeroIfNil(metro.Insecure))
			copts := []platform.ClientOption{
				platform.WithHTTPClient(httpClient),
				platform.WithToken(profile.Token),
				platform.WithDefaultMetro(metro.URL()),
				platform.WithWarningHandler(warn),
			}
			g = g.WithClient(
				metro.Name,
				MetroClient{
					Client:  platform.NewClient(copts...),
					Metro:   metro,
					sandbox: newSandboxClient(copts, httpClient),
				},
			)
		}
		log.G(ctx).
			Trace().
			Strs("metros", g.Names()).
			Msg("initializing platform clients")
		s.config, s.group = cfg, g
	}

	return s.group.Filter(filterMetrosFromCtx(ctx, s.group.Names())), nil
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
