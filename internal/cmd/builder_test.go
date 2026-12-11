// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"unikraft.com/cli/internal/config"
)

func TestBuilderBuildURL(t *testing.T) {
	t.Setenv("UNIKRAFT_BUILD_URL", "")

	list := func(buildURL, remote string) error {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("profile: a\nprofiles:\n  a: {type: cloud, token: a, build_url: "+buildURL+"}\n"), 0o600))
		cfg, err := loadConfig(path, "")
		require.NoError(t, err)
		ctx := context.WithValue(config.WithConfig(t.Context(), cfg), builderRemoteKey{}, remote)
		_, err = Builder{}.List(ctx)
		return err
	}

	require.ErrorContains(t, list("http://profile.invalid", ""), "the build service http://profile.invalid must be https")
	require.ErrorContains(t, list("http://profile.invalid", "http://flag.invalid"), "the build service http://flag.invalid must be https")

	t.Setenv("UNIKRAFT_BUILD_URL", "http://env.invalid")
	require.ErrorContains(t, list("http://profile.invalid", ""), "the build service http://env.invalid must be https")
	require.ErrorContains(t, list("http://profile.invalid", "http://flag.invalid"), "the build service http://flag.invalid must be https")
}

func TestBuilderInsecureProfile(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"builders": []}`)
	}))
	t.Cleanup(srv.Close)

	list := func(insecure bool) error {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, "profile: a\nprofiles:\n  a: {type: cloud, token: a, build_url: %s, controlplane_insecure: %t}\n", srv.URL, insecure), 0o600))
		cfg, err := loadConfig(path, "")
		require.NoError(t, err)
		_, err = Builder{}.List(config.WithConfig(t.Context(), cfg))
		return err
	}

	require.NoError(t, list(true))
	require.ErrorContains(t, list(false), "failed to verify certificate")
}
