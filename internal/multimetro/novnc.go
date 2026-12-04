// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package multimetro

import (
	"net/http"
	"slices"

	"unikraft.com/cloud/plugins/novnc"
	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/x/version"
)

// NovncClient is the noVNC plugin client of a metro, with the options of each call.
type NovncClient struct {
	Client *novnc.Client
	Opts   []novnc.Option
}

// Novnc returns the client of this metro for the noVNC plugin named plugin, or the default name if empty.
func (c MetroClient) Novnc(plugin string) NovncClient {
	if c.novnc == nil {
		return NovncClient{}
	}

	nc := NovncClient{Client: c.novnc.Client, Opts: slices.Clone(c.novnc.Opts)}
	if plugin != "" {
		nc.Opts = append(nc.Opts, novnc.WithPluginName(plugin))
	}
	return nc
}

// newNovncClient builds the noVNC client of a metro from the options of its platform client.
func newNovncClient(copts []platform.ClientOption, httpClient *http.Client) *NovncClient {
	nc := &NovncClient{Client: novnc.NewClient(copts...)}
	nc.Opts = append(nc.Opts, novnc.WithUserAgent(version.UserAgent()))
	if httpClient != nil {
		nc.Opts = append(nc.Opts, novnc.WithHTTPClient(httpClient))
	}
	return nc
}
