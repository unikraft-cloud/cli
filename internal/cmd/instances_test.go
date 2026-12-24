// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cloud/sdk/platform"

	"unikraft.com/cli/internal/cmd"
	"unikraft.com/cli/internal/mirror"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/patch"
)

func TestInstancePluginUnmarshalText(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    cmd.InstancePlugin
		wantErr string
	}{
		{
			name: "name and image",
			in:   "name=sandbox,image=plugins/sandbox:latest",
			want: cmd.InstancePlugin{Name: "sandbox", Image: "plugins/sandbox:latest"},
		},
		{
			name: "deprecated rom alias",
			in:   "name=sandbox,rom=plugins/sandbox:latest",
			want: cmd.InstancePlugin{Name: "sandbox", Image: "plugins/sandbox:latest"},
		},
		{
			name:    "rom and image together are rejected",
			in:      "name=sandbox,rom=plugins/sandbox:latest,image=plugins/sandbox:latest",
			wantErr: "must specify only one of rom= and image=",
		},
		{
			name: "object config",
			in:   `name=logger,image=plugins/logger:latest,config={"level":"debug"}`,
			want: cmd.InstancePlugin{Name: "logger", Image: "plugins/logger:latest", Config: `{"level":"debug"}`},
		},
		{
			name: "config keeps its own commas",
			in:   `name=logger,image=r:1,config={"a":1,"tags":["x","y"],"msg":"p,q"}`,
			want: cmd.InstancePlugin{Name: "logger", Image: "r:1", Config: `{"a":1,"tags":["x","y"],"msg":"p,q"}`},
		},
		{
			name: "scalar config",
			in:   "name=logger,image=r:1,config=5",
			want: cmd.InstancePlugin{Name: "logger", Image: "r:1", Config: "5"},
		},
		{
			name: "pull policy",
			in:   "name=logger,image=r:1,pull-policy=never",
			want: cmd.InstancePlugin{Name: "logger", Image: "r:1", PullPolicy: new(platform.PullPolicyNever)},
		},
		{
			name: "headers",
			in:   "name=logger,image=r:1,headers.Authorization=Bearer x,headers.X-Foo=1",
			want: cmd.InstancePlugin{Name: "logger", Image: "r:1", Headers: map[string]string{"Authorization": "Bearer x", "X-Foo": "1"}},
		},
		{
			name:    "missing name is rejected",
			in:      "image=plugins/logger:latest",
			wantErr: "must specify name= for a plugin",
		},
		{
			name:    "missing image is rejected",
			in:      "name=logger",
			wantErr: `must specify image= for plugin "logger"`,
		},
		{
			name:    "config alone is rejected",
			in:      `config={"level":"debug"}`,
			wantErr: "must specify name= for a plugin",
		},
		{
			name:    "empty is rejected",
			in:      "",
			wantErr: "must specify name= for a plugin",
		},
		{
			name:    "truncated config is reported by the splitter",
			in:      "name=logger,image=r:1,config={oops",
			wantErr: `missing "}"`,
		},
		{
			name:    "malformed config is rejected at parse time",
			in:      "name=logger,image=r:1,config={oops}",
			wantErr: "not valid JSON",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got cmd.InstancePlugin
			err := got.UnmarshalText([]byte(tt.in))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestInstancePluginJSONRequiresFields(t *testing.T) {
	for _, in := range []string{
		`{"config":{"level":"debug"}}`,
		`{"name":"logger"}`,
		`{"image":"plugins/logger:latest"}`,
		`"config={\"level\":\"debug\"}"`,
	} {
		var p cmd.InstancePlugin
		assert.ErrorContains(t, json.Unmarshal([]byte(in), &p), "must specify", "input %s", in)
	}
}

func TestInstancePluginConfigMirror(t *testing.T) {
	tests := []struct {
		name       string
		config     any
		wantConfig cmd.PluginConfig
	}{
		{"object serialized by the platform", `{"level":"debug"}`, `{"level":"debug"}`},
		{"array serialized by the platform", "[1,2]", "[1,2]"},
		{"number serialized by the platform", "30", "30"},
		{"string serialized by the platform", `"debug"`, `"debug"`},
		{"structured object", map[string]any{"level": "debug"}, `{"level":"debug"}`},
		{"absent", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := platform.InstancePlugin{
				Name:  "logger",
				Image: "plugins/logger:latest",
			}
			if tt.config != nil {
				cfg := tt.config
				plugin.Config = &cfg
			}
			result := cmd.Instance{Instance: platform.Instance{
				Name:    "demo-instance",
				Uuid:    "instance-uuid-1234",
				State:   platform.InstanceStateRunning,
				Image:   "nginx:latest",
				Plugins: []platform.InstancePlugin{plugin},
			}}

			require.NoError(t, mirror.Mirror(result, &result))
			require.Len(t, result.Plugins, 1)
			assert.Equal(t, "logger", result.Plugins[0].Name)
			assert.Equal(t, "plugins/logger:latest", result.Plugins[0].Image)
			assert.Equal(t, tt.wantConfig, result.Plugins[0].Config)
		})
	}
}

func TestInstancePluginJSONRomAlias(t *testing.T) {
	var p cmd.InstancePlugin
	require.NoError(t, json.Unmarshal([]byte(`{"name":"sandbox","rom":"plugins/sandbox:latest"}`), &p))
	assert.Equal(t, cmd.InstancePlugin{Name: "sandbox", Image: "plugins/sandbox:latest"}, p)

	err := json.Unmarshal([]byte(`{"name":"sandbox","rom":"a:1","image":"b:1"}`), &p)
	assert.ErrorContains(t, err, "must specify only one of rom= and image=")
}

func TestInstanceRomName(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantName string
		wantErr  string
	}{
		{name: "explicit name", in: "name=my-rom,image=r:1,at=/data", wantName: "my-rom"},
		{name: "derived from at", in: "image=r:1,at=/mnt/my_data.v2", wantName: "mnt-mydatav2"},
		{name: "explicit name without at", in: "name=raw,image=r:1", wantName: "raw"},
		{name: "neither name nor at", in: "image=r:1", wantErr: "a ROM must specify at least one of name= or at="},
		{name: "at yields no name", in: "image=r:1,at=/", wantErr: `cannot derive a ROM name from at="/"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got cmd.InstanceRom
			err := got.UnmarshalText([]byte(tt.in))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantName, got.Name)
		})
	}
}

func TestInstanceCreateRejectsImageOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		spec    map[string][]string
		wantErr string
	}{
		{
			name: "pull policy without an image",
			spec: map[string][]string{
				"template":    {"my-template"},
				"pull-policy": {"always"},
			},
			wantErr: "--pull-policy and --image-header need --image",
		},
		{
			name: "image header without an image",
			spec: map[string][]string{
				"template":      {"my-template"},
				"image-headers": {"X-Foo=1"},
			},
			wantErr: "--pull-policy and --image-header need --image",
		},
		{
			name: "pull policy on a directory rom",
			spec: map[string][]string{
				"image": {"nginx:latest"},
				"roms":  {"name=r,dir=./does-not-exist,pull-policy=always"},
			},
			wantErr: "pull-policy= and headers= need image= in a ROM",
		},
		{
			name: "headers on a directory rom",
			spec: map[string][]string{
				"image": {"nginx:latest"},
				"roms":  {"name=r,dir=./does-not-exist,headers.X-Foo=1"},
			},
			wantErr: "pull-policy= and headers= need image= in a ROM",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fields, err := cmd.Instance{}.Fields(t.Context())
			require.NoError(t, err)

			patched, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{
				Create: true,
				Set:    tt.spec,
			})
			require.NoError(t, err)

			_, err = cmd.Instance{}.Create(t.Context(), patched)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestInstanceEditRejectsImageOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		target  model.EditableModel
		spec    map[string][]string
		wantErr string
	}{
		{
			name:    "pull policy without an image",
			target:  cmd.Instance{},
			spec:    map[string][]string{"pull-policy": {"always"}},
			wantErr: "--pull-policy and --image-header need --image in the same edit",
		},
		{
			name:    "template pull policy without an image",
			target:  cmd.InstanceTemplate{},
			spec:    map[string][]string{"pull-policy": {"always"}},
			wantErr: "--pull-policy and --image-header need --image in the same edit",
		},
		{
			name:    "image header without an image",
			target:  cmd.Instance{},
			spec:    map[string][]string{"image-headers": {"X-Foo=1"}},
			wantErr: "--pull-policy and --image-header need --image in the same edit",
		},
		{
			name:    "empty image headers without an image",
			target:  cmd.Instance{},
			spec:    map[string][]string{"image-headers": {"{}"}},
			wantErr: "--pull-policy and --image-header need --image in the same edit",
		},
		{
			name:    "pull policy on a directory rom",
			target:  cmd.Instance{},
			spec:    map[string][]string{"roms": {"name=r,dir=./does-not-exist,pull-policy=always"}},
			wantErr: "pull-policy= and headers= need image= in a ROM",
		},
		{
			name:    "headers on a directory rom",
			target:  cmd.Instance{},
			spec:    map[string][]string{"roms": {"name=r,dir=./does-not-exist,headers.X-Foo=1"}},
			wantErr: "pull-policy= and headers= need image= in a ROM",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fields, err := tt.target.Fields(t.Context())
			require.NoError(t, err)
			patched, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{Set: tt.spec})
			require.NoError(t, err)

			require.ErrorContains(t, tt.target.Edit(t.Context(), "x", patched), tt.wantErr)
		})
	}
}

func TestInstanceEditOfAHostedServerRefusesADirectoryRom(t *testing.T) {
	t.Parallel()

	fields, err := cmd.Instance{}.Fields(t.Context())
	require.NoError(t, err)
	patched, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{Set: map[string][]string{"roms": {"name=r,dir=" + t.TempDir()}}})
	require.NoError(t, err)

	require.ErrorContains(t, cmd.Instance{}.Edit(cmd.WithHosted(t.Context()), "x", patched), "does not send its own files")
}

// TestInstanceCreateRejectsNetworks checks that create stops a bad --network
// before it sends a request.
func TestInstanceCreateRejectsNetworks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		spec    map[string][]string
		wantErr string
	}{
		{
			name: "relay without a target in the json form",
			spec: map[string][]string{
				"image":    {"nginx:latest"},
				"networks": {`[{"relay":{"dns":false}}]`},
			},
			wantErr: "relay requires relay.name or relay.uuid",
		},
		{
			name: "null interface in the json form",
			spec: map[string][]string{
				"image":    {"nginx:latest"},
				"networks": {`[null]`},
			},
			wantErr: "network interface cannot be null",
		},
		{
			name: "replicas with a named interface",
			spec: map[string][]string{
				"image":    {"nginx:latest"},
				"networks": {"name=my-relay"},
				"replicas": {"2"},
			},
			wantErr: "--replicas cannot be used with a --network",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fields, err := cmd.Instance{}.Fields(t.Context())
			require.NoError(t, err)

			patched, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{
				Create: true,
				Set:    tt.spec,
			})
			require.NoError(t, err)

			_, err = cmd.Instance{}.Create(t.Context(), patched)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestInstanceMemoryUnmarshalText(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    cmd.InstanceMemory
		wantErr string
	}{
		{name: "size", in: "512MiB", want: cmd.InstanceMemory{Current: 512}},
		{name: "min and max", in: "256MiB-1GiB", want: cmd.InstanceMemory{Min: 256, Max: 1024}},
		{name: "min, size and max", in: "256MiB-512MiB-1GiB", want: cmd.InstanceMemory{Current: 512, Min: 256, Max: 1024}},
		{name: "min only", in: "256MiB-", want: cmd.InstanceMemory{Min: 256}},
		{name: "max only", in: "-1GiB", want: cmd.InstanceMemory{Max: 1024}},
		{name: "no bounds", in: "-", wantErr: "expected VALUE, MIN-MAX or MIN-VALUE-MAX"},
		{name: "too many parts", in: "1-2-3-4", wantErr: "expected VALUE, MIN-MAX or MIN-VALUE-MAX"},
		{name: "empty size in the middle", in: "256MiB--1GiB", wantErr: "invalid size"},
		{name: "zero in a range", in: "0MiB-1GiB", wantErr: "a range cannot contain 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got cmd.InstanceMemory
			err := got.UnmarshalText([]byte(tt.in))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestInstanceVCPUsUnmarshalText(t *testing.T) {
	var got cmd.InstanceVCPUs
	require.NoError(t, got.UnmarshalText([]byte("1-2-4")))
	assert.Equal(t, cmd.InstanceVCPUs{Current: 2, Min: 1, Max: 4}, got)

	require.ErrorContains(t, got.UnmarshalText([]byte("1-x")), "invalid syntax")
}

func TestInstanceCreateSendsMemoryAndVCPUs(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	ctx := config.WithConfig(t.Context(), &config.Config{
		DefaultProfile: "default",
		Profiles: map[string]config.Profile{
			"default": {
				Type:   config.ProfileTypeCloud,
				Name:   "default",
				Token:  "token",
				Metros: []config.Metro{{Name: "fra", Endpoint: srv.URL}},
			},
		},
	})
	request := func(memory, vcpus string) string {
		fields, err := cmd.Instance{}.Fields(ctx)
		require.NoError(t, err)
		patched, err := patch.PatchedFields(ctx, fields, patch.PatchSpec{
			Create: true,
			Set: map[string][]string{
				"image":            {"nginx:latest"},
				"resources.memory": {memory},
				"resources.vcpus":  {vcpus},
			},
		})
		require.NoError(t, err)

		_, err = cmd.Instance{}.Create(ctx, patched)
		require.Error(t, err)
		return body
	}

	assert.JSONEq(t, `{"image":"unikraft.io/official/nginx:latest","memory_mb":512,"vcpus":2}`, request("512MiB", "2"))
	assert.JSONEq(t, `{"image":"unikraft.io/official/nginx:latest","min_memory_mb":256,"max_memory_mb":1024,"min_vcpus":1,"vcpus":2,"max_vcpus":4}`, request("256MiB-1GiB", "1-2-4"))
	assert.JSONEq(t, `{"image":"unikraft.io/official/nginx:latest","min_memory_mb":256,"max_vcpus":4}`, request("256MiB-", "-4"))
	assert.JSONEq(t, `{"image":"unikraft.io/official/nginx:latest","memory_mb":0,"vcpus":0}`, request("0MiB", "0"))
}

func TestInstanceCreateRejectsBoundsGivenTwice(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		spec    map[string][]string
		wantErr string
	}{
		{
			name: "min memory",
			spec: map[string][]string{
				"image":                {"nginx:latest"},
				"resources.memory":     {"256MiB-1GiB"},
				"resources.memory.min": {"128MiB"},
			},
			wantErr: "--min-memory cannot be used with a minimum in --memory",
		},
		{
			name: "max vcpus",
			spec: map[string][]string{
				"image":               {"nginx:latest"},
				"resources.vcpus":     {"-4"},
				"resources.vcpus.max": {"2"},
			},
			wantErr: "--max-vcpus cannot be used with a maximum in --vcpus",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fields, err := cmd.Instance{}.Fields(t.Context())
			require.NoError(t, err)

			patched, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{
				Create: true,
				Set:    tt.spec,
			})
			require.NoError(t, err)

			_, err = cmd.Instance{}.Create(t.Context(), patched)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestInstanceEditRejectsRanges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		spec    map[string][]string
		wantErr string
	}{
		{
			name:    "memory",
			spec:    map[string][]string{"resources.memory": {"256MiB-1GiB"}},
			wantErr: "the memory range is set on create and cannot change",
		},
		{
			name:    "vcpus",
			spec:    map[string][]string{"resources.vcpus": {"1-2-4"}},
			wantErr: "the vCPU range is set on create and cannot change",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fields, err := cmd.Instance{}.Fields(t.Context())
			require.NoError(t, err)
			patched, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{Set: tt.spec})
			require.NoError(t, err)

			require.ErrorContains(t, cmd.Instance{}.Edit(t.Context(), "x", patched), tt.wantErr)
		})
	}
}

func TestInstanceRolloutUnmarshalText(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    cmd.InstanceRollout
		wantErr string
	}{
		{
			name: "empty",
			in:   "",
			want: cmd.InstanceRollout{},
		},
		{
			name: "every key",
			in:   "type=rolling,by=tags,target=env-prod,batch=3,healthy-after=30s,drain-timeout=5s",
			want: cmd.InstanceRollout{Type: cmd.RolloutRolling, By: cmd.RolloutByTags, Target: []string{"env-prod"}, Batch: 3, HealthyAfter: types.DurationS(30), DrainTimeout: new(types.DurationMS(5000))},
		},
		{
			name: "drain-timeout zero turns off the drain",
			in:   "drain-timeout=0",
			want: cmd.InstanceRollout{DrainTimeout: new(types.DurationMS(0))},
		},
		{
			name: "target list",
			in:   `by=tags,target=["app=web","env-prod"]`,
			want: cmd.InstanceRollout{By: cmd.RolloutByTags, Target: []string{"app=web", "env-prod"}},
		},
		{
			name: "empty target",
			in:   "target=",
			want: cmd.InstanceRollout{Target: []string{}},
		},
		{
			name: "json",
			in:   `{"type":"rolling","healthy-after":"1m"}`,
			want: cmd.InstanceRollout{Type: cmd.RolloutRolling, HealthyAfter: types.DurationS(60)},
		},
		{
			name:    "unknown type",
			in:      "type=sideways",
			wantErr: `unknown rollout type "sideways"`,
		},
		{
			name:    "unknown selector",
			in:      "by=sideways",
			wantErr: `unknown rollout by "sideways"`,
		},
		{
			name:    "negative healthy-after",
			in:      "healthy-after=-30s",
			wantErr: "healthy-after cannot be negative",
		},
		{
			name:    "negative drain-timeout",
			in:      "drain-timeout=-1s",
			wantErr: "drain-timeout cannot be negative",
		},
		{
			name:    "negative batch",
			in:      "batch=-1",
			wantErr: "batch cannot be negative",
		},
		{
			name:    "batch with recreate",
			in:      "type=recreate,batch=2",
			wantErr: `batch cannot be used with "recreate"`,
		},
		{
			name:    "type without its key",
			in:      "rolling",
			wantErr: `invalid value "rolling": expected <key>=<value>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got cmd.InstanceRollout
			err := got.UnmarshalText([]byte(tt.in))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestInstanceEnvFlagReadsLocalEnvironment(t *testing.T) {
	t.Setenv("UNIKRAFT_TEST_HOST", "from-host")

	var cli cmd.UnikraftCLI
	parser, err := cmd.NewParser(&cli)
	require.NoError(t, err)

	_, err = parser.Parse([]string{"instance", "create", "--image", "nginx:latest", "-e", "UNIKRAFT_TEST_HOST", "-e", "A=1"})
	require.NoError(t, err)

	spec := patch.PatchSpec{Create: true}
	require.NoError(t, cli.Instances.Create.GeneratedFlags().Apply(&spec))
	assert.Equal(t, map[string]string{"UNIKRAFT_TEST_HOST": "from-host", "A": "1"}, spec.SetTyped["runtime.env"])
}

func TestInstanceRomNameFromJSON(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantName string
	}{
		{name: "explicit name", in: `{"name":"my-rom","at":"/data"}`, wantName: "my-rom"},
		{name: "derived from at", in: `{"image":"r:1","at":"/mnt/my_data.v2"}`, wantName: "mnt-mydatav2"},
		{name: "neither name nor at", in: `{"image":"r:1"}`, wantName: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got cmd.InstanceRom
			require.NoError(t, json.Unmarshal([]byte(tt.in), &got))
			assert.Equal(t, tt.wantName, got.Name)
		})
	}
}
