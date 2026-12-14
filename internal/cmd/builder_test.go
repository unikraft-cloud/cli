// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"unikraft.com/cli/internal/config"
	"unikraft.com/cli/pkg/model"
	xstdio "unikraft.com/x/stdio"
)

func TestBuilderBuildURL(t *testing.T) {
	list := func(buildURL, env string) error {
		t.Setenv("UNIKRAFT_BUILD_URL", env)
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("profile: a\nprofiles:\n  a: {type: cloud, token: a, build_url: "+buildURL+"}\n"), 0o600))
		cfg, err := loadConfig(path, "")
		require.NoError(t, err)
		_, err = Builder{}.List(config.WithConfig(t.Context(), cfg))
		return err
	}

	require.ErrorContains(t, list("http://profile.invalid", ""), "the build service http://profile.invalid must be https")
	require.ErrorContains(t, list("http://profile.invalid", "http://env.invalid"), "the build service http://env.invalid must be https")
}

func TestBuilderInsecureProfile(t *testing.T) {
	t.Setenv("UNIKRAFT_BUILD_URL", "")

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

func TestBuilderLocal(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"builders": []}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("UNIKRAFT_BUILD_URL", srv.URL)

	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("profile: a\nprofiles:\n  a: {type: cloud, token: a, controlplane_insecure: true}\n"), 0o600))
	cfg, err := loadConfig(path, "")
	require.NoError(t, err)
	ctx := config.WithConfig(t.Context(), cfg)

	listed, err := Builder{}.List(ctx)
	require.NoError(t, err)
	require.Equal(t, []model.Model{localBuilder}, listed)

	got, err := Builder{}.Get(ctx, []string{"local"})
	require.NoError(t, err)
	require.Equal(t, []model.Model{localBuilder}, got)

	require.ErrorIs(t, Builder{}.Delete(ctx, []string{"local"}), errLocalBuilder)
	require.ErrorIs(t, (&BuilderCreateCmd{Name: "local"}).Run(ctx, cfg), errLocalBuilder)
	require.ErrorIs(t, (&BuilderDuCmd{Name: "local"}).Run(ctx, cfg, xstdio.Stdio{}), errLocalBuilder)
	require.ErrorIs(t, (&BuilderPruneCmd{Name: "local"}).Run(ctx, cfg), errLocalBuilder)
}
