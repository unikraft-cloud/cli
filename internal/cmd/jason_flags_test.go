// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cloud/sdk/platform"

	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	"unikraft.com/cli/pkg/model/patch"
	"unikraft.com/cli/pkg/types"
)

func TestJasonFlags(t *testing.T) {
	for _, tt := range []struct {
		name         string
		args         []string
		wantScale    InstanceScaleToZero
		wantAutokill InstanceAutokill
	}{
		{
			name:      "shorthand",
			args:      []string{"--scale-to-zero", "on"},
			wantScale: InstanceScaleToZero{Policy: "on"},
		},
		{
			name:      "csv",
			args:      []string{"--scale-to-zero", "policy=idle,stateful=true,cooldown-time=300"},
			wantScale: InstanceScaleToZero{Policy: "idle", Stateful: true, CooldownTime: 300},
		},
		{
			name:      "json",
			args:      []string{"--scale-to-zero", `{"policy":"on","notify-time":"1s"}`},
			wantScale: InstanceScaleToZero{Policy: "on", NotifyTime: 1000},
		},
		{
			name:      "items",
			args:      []string{"--scale-to-zero", "policy=idle", "stateful=true", "cooldown-time=300ms"},
			wantScale: InstanceScaleToZero{Policy: "idle", Stateful: true, CooldownTime: 300},
		},
		{
			name:         "items for several flags",
			args:         []string{"--scale-to-zero", "policy=on", "cooldown-time=5s", "--autokill", "time=1m", "num-requests=3"},
			wantScale:    InstanceScaleToZero{Policy: "on", CooldownTime: 5000},
			wantAutokill: InstanceAutokill{TimeMs: types.DurationMS(60_000), NumRequests: 3},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var cli UnikraftCLI
			parser, err := NewParser(&cli)
			require.NoError(t, err)

			args := append([]string{"instance", "create", "--image", "nginx:latest"}, tt.args...)
			_, err = parser.Parse(append(args, "--name", "my-instance"))
			require.NoError(t, err)

			spec := patch.PatchSpec{Create: true}
			require.NoError(t, cli.Instances.Create.GeneratedFlags().Apply(&spec))
			if tt.wantScale != (InstanceScaleToZero{}) {
				assert.Equal(t, tt.wantScale, spec.SetTyped["scale-to-zero"])
			}
			if tt.wantAutokill != (InstanceAutokill{}) {
				assert.Equal(t, tt.wantAutokill, spec.SetTyped["autokill"])
			}
		})
	}
}

func TestJasonCollectionFlags(t *testing.T) {
	parse := func(t *testing.T, args ...string) *cmd.FlagSet {
		t.Helper()
		var cli UnikraftCLI
		parser, err := NewParser(&cli)
		require.NoError(t, err)
		kctx, err := parser.Parse(args)
		require.NoError(t, err)
		creator, ok := kctx.Selected().Target.Addr().Interface().(interface{ GeneratedFlags() *cmd.FlagSet })
		require.True(t, ok)
		return creator.GeneratedFlags()
	}
	typed := func(t *testing.T, set *cmd.FlagSet) map[string]any {
		t.Helper()
		spec := patch.PatchSpec{Create: true}
		require.NoError(t, set.Apply(&spec))
		return spec.SetTyped
	}

	t.Run("instance", func(t *testing.T) {
		got := typed(t, parse(
			t, "instance", "create", "--image", "nginx:latest",
			"-e", "A=1", "B=x,y", "-e", "C=2",
			"--annotation", "x=1", "y=2",
			"--volume", "name=data", "at=/data", "readonly=true", "--volume", "logs:/logs:ro",
			"--volume", "cache:/cache:size=10GiB",
			"--rom", "image=r:1", "at=/mnt/x", "--rom", "dir=./rom", "at=/mnt/y",
			"--plugin", "name=p", "image=i", `config:={"a":1}`,
			"--service", "name=sg", "soft-limit=5",
			"-p", "source=443", "destination=8080", "handlers[]=http", "handlers[]=tls", "-p", "80:8080/http",
			"--domain", "fqdn=a.com", "certificate=c",
		))

		assert.Equal(t, map[string]string{"A": "1", "B": "x,y", "C": "2"}, got["runtime.env"])
		assert.Equal(t, map[string]string{"x": "1", "y": "2"}, got["annotations"])
		assert.Equal(t, []*InstanceVolume{
			{Name: "data", At: "/data", Readonly: true},
			{Name: "logs", At: "/logs", Readonly: true},
			{Name: "cache", At: "/cache", Size: 10 * 1024},
		}, got["volumes"])
		assert.Equal(t, []*InstanceRom{
			{Name: "mnt-x", Image: "r:1", At: "/mnt/x"},
			{Name: "mnt-y", Dir: "./rom", At: "/mnt/y"},
		}, got["roms"])
		assert.Equal(t, []*InstancePlugin{{Name: "p", Image: "i", Config: `{"a":1}`}}, got["plugins"])
		assert.Equal(t, &InstanceService{Name: "sg", SoftLimit: 5}, got["service"])
		assert.Equal(t, []*Service{
			{Source: 443, Destination: 8080, Handlers: []platform.ConnectionHandler{"http", "tls"}},
			{Source: 80, Destination: 8080, Handlers: []platform.ConnectionHandler{"http"}},
		}, got["service.services"])
		assert.Equal(t, []Domain{{FQDN: "a.com", Certificate: TextLink[Certificate]{Name: "c"}}}, got["service.domains"])
	})

	t.Run("service", func(t *testing.T) {
		got := typed(t, parse(
			t, "service", "create",
			"--service", "source=443", "destination=8080", "handlers[]=tls",
			"--domain", "fqdn=a.com", "--domain", "b.com",
			"--autokill", "time=5m",
		))

		assert.Equal(t, []*Service{{Source: 443, Destination: 8080, Handlers: []platform.ConnectionHandler{"tls"}}}, got["services"])
		assert.Equal(t, []Domain{{FQDN: "a.com"}, {FQDN: "b.com"}}, got["domains"])
		assert.Equal(t, Autokill{TimeMs: 300_000}, got["autokill"])
	})
}

func TestJasonFlagsRejectUnknownKeys(t *testing.T) {
	for _, args := range [][]string{
		{"--scale-to-zero", "polciy=on"},
		{"--scale-to-zero", "policy=on", "polciy=on"},
		{"--volume", "name=data", "att=/data"},
		{"--set", "scale-to-zero", "policy=on", "polciy=on"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var cli UnikraftCLI
			parser, err := NewParser(&cli)
			require.NoError(t, err)

			_, err = parser.Parse(append([]string{"instance", "create", "--image", "nginx:latest"}, args...))
			if err == nil {
				spec := patch.PatchSpec{Create: true}
				require.NoError(t, cli.Instances.Create.GeneratedFlags().Apply(&spec))
				require.NoError(t, cli.Instances.Create.Apply(&spec))
				fields, ferr := Instance{}.Fields(t.Context())
				require.NoError(t, ferr)
				_, err = patch.PatchedFields(t.Context(), fields, spec)
			}
			require.Error(t, err)
		})
	}
}

func TestCloneSetValue(t *testing.T) {
	parse := func(t *testing.T, args ...string) patch.PatchSpec {
		t.Helper()
		var cli UnikraftCLI
		parser, err := NewParser(&cli)
		require.NoError(t, err)
		_, err = parser.Parse(append([]string{"volume", "clone", "src"}, args...))
		require.NoError(t, err)
		var spec patch.PatchSpec
		require.NoError(t, cli.Volumes.Clone.Apply(&spec))
		return spec
	}

	tags, err := cloneSetValue[[]string](parse(t, "--set", "tags", "[]=a", "[]=b"), "tags")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, tags)

	tags, err = cloneSetValue[[]string](parse(t, "--set", "tags=a", "--set", "tags=b"), "tags")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, tags)

	_, err = cloneSetValue[[]string](parse(t, "--set", "tags=a", "--set", "tags", "[]=b"), "tags")
	require.ErrorContains(t, err, "cannot mix")
}

// fakeInstanceCreate serves one metro, fra, and records the body of the
// instance create request, which it then fails.
func fakeInstanceCreate(t *testing.T) (context.Context, *map[string]any) {
	t.Helper()
	var body map[string]any
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/metros":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{
				"metros": []map[string]any{{"name": "fra", "endpoint": srv.URL, "iata_code": "FRA"}},
			}})
		case "/v1/instances":
			data, _ := io.ReadAll(r.Body)
			assert.NoError(t, json.Unmarshal(data, &body))
			http.Error(w, "stop", http.StatusTeapot)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{Profiles: map[string]config.Profile{
		config.DefaultProfile: {Name: config.DefaultProfile, ControlPlane: srv.URL},
	}}
	cfg.OverrideCurrentProfile(config.DefaultProfile)
	return config.WithConfig(t.Context(), cfg), &body
}

func TestInstanceCreateServiceItems(t *testing.T) {
	ctx, body := fakeInstanceCreate(t)

	var cli UnikraftCLI
	parser, err := NewParser(&cli)
	require.NoError(t, err)
	_, err = parser.Parse([]string{
		"instance", "create", "--image", "nginx:latest", "--metro", "fra",
		"--service", "name=sg", "soft-limit=5", "hard-limit=9", "services[0][source]=443", "services[0][destination]=8080", "domains[0][fqdn]=a.com",
	})
	require.NoError(t, err)
	spec := patch.PatchSpec{Create: true}
	require.NoError(t, cli.Instances.Create.GeneratedFlags().Apply(&spec))
	fields, err := Instance{}.Fields(ctx)
	require.NoError(t, err)
	patched, err := patch.PatchedFields(ctx, fields, spec)
	require.NoError(t, err)

	_, _ = Instance{}.Create(ctx, patched)
	assert.Equal(t, map[string]any{
		"name":       "sg",
		"soft_limit": float64(5),
		"hard_limit": float64(9),
		"services":   []any{map[string]any{"port": float64(443), "destination_port": float64(8080)}},
		"domains":    []any{map[string]any{"name": "a.com."}},
	}, (*body)["service_group"])
}

func TestRunAutostart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "autostart")
	require.NoError(t, os.WriteFile(file, []byte("false"), 0o600))

	for _, tt := range []struct {
		args []string
		want bool
	}{
		{args: nil, want: true},
		{args: []string{"--autostart=false"}, want: false},
		{args: []string{"--set", "autostart=false"}, want: false},
		{args: []string{"--set-file", "autostart=" + file}, want: false},
	} {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			ctx, body := fakeInstanceCreate(t)

			var cli UnikraftCLI
			parser, err := NewParser(&cli)
			require.NoError(t, err)
			_, err = parser.Parse(append([]string{"run", "--image", "nginx:latest", "--metro", "fra"}, tt.args...))
			require.NoError(t, err)

			_ = cli.Run.Run(ctx, testStdio(), &model.Partition{})
			assert.Equal(t, tt.want, (*body)["autostart"])
		})
	}
}
