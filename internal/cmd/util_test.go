// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	buildapi "unikraft.com/cloud/sdk/build"
	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"

	"unikraft.com/cli/internal/images"
	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
)

func TestRecoverCreatedFallsBackToCreateResponse(t *testing.T) {
	metro := config.Metro{Name: "fra", Endpoint: "https://api.fra.unikraft.cloud"}
	ctx := config.WithConfig(t.Context(), &config.Config{
		DefaultProfile: "default",
		Profiles: map[string]config.Profile{
			"default": {
				Type:   config.ProfileTypeCloud,
				Name:   "default",
				Token:  "token",
				Metros: []config.Metro{metro},
			},
		},
	})

	known := multimetro.Key{Metro: "fra", Name: "linuxssh", UUID: "u1"}
	unknown := multimetro.Key{Metro: "fra", Name: "gone", UUID: "u2"}

	createdData := map[string]createdResource[platform.Instance]{
		known.String(): {
			data: platform.Instance{
				Uuid:  "u1",
				Name:  "linuxssh",
				State: platform.InstanceStateStopping,
			},
			metro: metro,
		},
	}

	refs := group.Refs{group.Ref(known), group.Ref(unknown)}
	recovered, missing := recoverCreated(ctx, refs, createdData, InstanceTemplate{}.load)

	require.Len(t, recovered, 1, "the created template should be recovered")
	tmpl, ok := recovered[0].(InstanceTemplate)
	require.True(t, ok, "recovered resource should be an InstanceTemplate")
	assert.Equal(t, "linuxssh", tmpl.Name)
	assert.Equal(t, "u1", tmpl.UUID)
	assert.Equal(t, known.String(), tmpl.Key().String())

	require.Len(t, missing, 1, "a ref with nothing to fall back on stays missing")
	assert.Equal(t, "gone", missing[0].Name)
}

// TestRecoverCreatedWithoutProfileReportsAllMissing ensures a broken config
// cannot silently turn missing resources into recovered ones.
func TestRecoverCreatedWithoutProfileReportsAllMissing(t *testing.T) {
	key := multimetro.Key{Metro: "fra", Name: "linuxssh", UUID: "u1"}
	createdData := map[string]createdResource[platform.Instance]{
		key.String(): {data: platform.Instance{Uuid: "u1", Name: "linuxssh"}},
	}

	recovered, missing := recoverCreated(t.Context(), group.Refs{group.Ref(key)}, createdData, InstanceTemplate{}.load)

	assert.Empty(t, recovered)
	require.Len(t, missing, 1)
	assert.Equal(t, "linuxssh", missing[0].Name)
}

// nameLink returns the hyperlink of the name field.
func nameLink(ctx context.Context, resource model.Model, fields []model.Field) string {
	return fieldLink(ctx, resource, fields, "name")
}

func fieldLink(ctx context.Context, resource model.Model, fields []model.Field, name string) string {
	owner, _ := resource.(model.Hyperlinker)
	for _, link := range model.IterHyperlinks(owner, fields, model.ParseFieldPath(name)) {
		if link != nil {
			return link.Hyperlink(ctx)
		}
	}
	return ""
}

func imageRef(t *testing.T, s string) types.ImageRef {
	t.Helper()
	ref, err := images.ParseRef(s)
	require.NoError(t, err)
	return types.NewImageRef(ref)
}

func TestResourcesLinkToTheConsole(t *testing.T) {
	profile := config.Profile{
		Type:         config.ProfileTypeCloud,
		Name:         "default",
		Token:        "token",
		Organization: "acme",
		ControlPlane: "https://api.unikraft.cloud",
		Metros:       []config.Metro{{Name: "fra", Endpoint: "https://api.fra.unikraft.cloud"}},
	}
	ctx := config.WithConfig(t.Context(), &config.Config{
		DefaultProfile: "default",
		Profiles:       map[string]config.Profile{"default": profile},
	})

	for _, tc := range []struct {
		resource model.Model
		link     string
	}{
		{Instance{Metro: "fra", Name: "web", Profile: &profile}, "https://console.unikraft.cloud/org/acme/instances/fra/web"},
		{InstanceTemplate{Metro: "fra", Name: "base", Profile: &profile}, "https://console.unikraft.cloud/org/acme/instances/templates/fra/base"},
		{Volume{Metro: "fra", Name: "data"}, "https://console.unikraft.cloud/org/acme/volumes/fra/data"},
		{VolumeTemplate{Metro: "fra", Name: "base", Profile: &profile}, "https://console.unikraft.cloud/org/acme/volumes/templates/fra/base"},
		{ServiceGroup{Metro: "fra", Name: "api"}, "https://console.unikraft.cloud/org/acme/services/fra/api"},
		{Metro{Name: "fra"}, "https://console.unikraft.cloud/org/acme/metros/fra"},
		{Certificate{Metro: "fra", Name: "web-cert"}, "https://console.unikraft.cloud/org/acme/certificates/fra/web-cert"},
		{InstanceCheckpoint{Metro: "fra", Name: "web-1"}, "https://console.unikraft.cloud/org/acme/instances/checkpoints/fra/web-1"},
	} {
		fields, err := tc.resource.Fields(ctx)
		require.NoError(t, err)
		assert.Equal(t, tc.link, nameLink(ctx, tc.resource, fields), "%T", tc.resource)

		link := model.GetFieldByPathString(fields, "link")
		require.Len(t, link, 1, "%T", tc.resource)
		assert.Equal(t, tc.link, link[0].Value, "%T", tc.resource)
		assert.Equal(t, model.FieldVerbosityHidden, link[0].Verbosity, "%T", tc.resource)
	}
}

func TestReferencesLinkToTheConsole(t *testing.T) {
	profile := config.Profile{
		Type:         config.ProfileTypeCloud,
		Name:         "default",
		Token:        "token",
		Organization: "acme",
		ControlPlane: "https://api.unikraft.cloud",
		Metros:       []config.Metro{{Name: "fra", Endpoint: "https://api.fra.unikraft.cloud"}},
	}
	ctx := config.WithConfig(t.Context(), &config.Config{
		DefaultProfile: "default",
		Profiles:       map[string]config.Profile{"default": profile},
	})
	const console = "https://console.unikraft.cloud/org/acme"

	instance, err := Instance{}.load(nil, platform.Instance{
		Name:  "web",
		State: platform.InstanceStateRunning,
		ServiceGroup: &platform.InstanceServiceGroup{
			Name:    "api",
			Domains: []platform.ServiceGroupInstanceDomain{{Fqdn: "api.example.com"}},
		},
		Volumes: []platform.InstanceVolume{{Name: "data"}, {Name: "logs"}},
	}, &profile.Metros[0], &profile)
	require.NoError(t, err)

	volume, err := Volume{}.load(nil, platform.Volume{
		Name:       "data",
		State:      platform.VolumeStateAvailable,
		AttachedTo: []platform.VolumeInstanceID{{Name: new("web")}},
	}, &profile.Metros[0])
	require.NoError(t, err)

	for _, tc := range []struct {
		resource model.Model
		path     string
		links    []string
	}{
		{instance, "metro", []string{console + "/metros/fra"}},
		{instance, "name", []string{console + "/instances/fra/web"}},
		{instance, "service.name", []string{console + "/services/fra/api"}},
		{instance, "service.domains.*.fqdn", []string{""}},
		{instance, "service.domains.*.certificate.name", []string{""}},
		{instance, "volumes.*.name", []string{console + "/volumes/fra/data", console + "/volumes/fra/logs"}},
		{instance, "volumes.*.at", []string{"", ""}},
		{volume, "attached-to.*.name", []string{console + "/instances/fra/web"}},
	} {
		fields, err := tc.resource.Fields(ctx)
		require.NoError(t, err)

		owner, _ := tc.resource.(model.Hyperlinker)
		var hyperlinks []string
		for _, link := range model.IterHyperlinks(owner, fields, model.ParseFieldPath(tc.path)) {
			if link == nil {
				hyperlinks = append(hyperlinks, "")
				continue
			}
			hyperlinks = append(hyperlinks, link.Hyperlink(ctx))
		}
		assert.Equal(t, tc.links, hyperlinks, tc.path)

		if !slices.Contains(tc.links, "") && tc.path != "metro" {
			var values []string
			path := model.ParseFieldPath(strings.TrimSuffix(tc.path, "name") + "link")
			for _, link := range model.GetFieldByPath(fields, path) {
				values = append(values, link.Value.(string))
				assert.Equal(t, model.FieldVerbosityHidden, link.Verbosity, tc.path)
			}
			assert.Equal(t, tc.links, values, path.String())
		}
	}

	fields, err := instance.Fields(ctx)
	require.NoError(t, err)
	certificate := model.GetFieldByPathString(fields, "service.domains.*.certificate.link")
	require.Len(t, certificate, 1)
	assert.Empty(t, certificate[0].Value)
}

func TestBuildersLinkToTheConsole(t *testing.T) {
	const endpoint = "https://api.fra.unikraft.cloud"
	builder := func(metro string) Builder {
		var status buildapi.BuilderStatus
		status.Instance.Metro = metro
		return Builder{Name: "ci", Status: status}
	}

	for _, tc := range []struct {
		name     string
		buildURL string
		env      string
		builder  Builder
		link     string
	}{
		{name: "default service", builder: builder(endpoint), link: "https://console.unikraft.cloud/org/acme/builders/ci?metro=https%3A%2F%2Fapi.fra.unikraft.cloud"},
		{name: "no metro", builder: builder(""), link: "https://console.unikraft.cloud/org/acme/builders/ci"},
		{name: "profile build_url", buildURL: "https://build.example.com", builder: builder(endpoint)},
		{name: "env build url", env: "https://build.example.com", builder: builder(endpoint)},
		{name: "local", builder: localBuilder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("UNIKRAFT_BUILD_URL", tc.env)
			ctx := config.WithConfig(t.Context(), &config.Config{
				DefaultProfile: "default",
				Profiles: map[string]config.Profile{
					"default": {Type: config.ProfileTypeCloud, Name: "default", Token: "token", Organization: "acme", ControlPlane: "https://api.unikraft.cloud", BuildURL: tc.buildURL},
				},
			})
			fields, err := tc.builder.Fields(ctx)
			require.NoError(t, err)
			assert.Equal(t, tc.link, nameLink(ctx, tc.builder, fields))

			link := model.GetFieldByPathString(fields, "link")
			require.Len(t, link, 1)
			assert.Equal(t, tc.link, link[0].Value)
		})
	}
}

func TestImagesLinkToTheConsole(t *testing.T) {
	ctx := config.WithConfig(t.Context(), &config.Config{
		DefaultProfile: "default",
		Profiles: map[string]config.Profile{
			"default": {Type: config.ProfileTypeCloud, Name: "default", Token: "token", Organization: "acme", ControlPlane: "https://api.unikraft.cloud"},
		},
	})
	const hex = "0123456789012345678901234567890123456789012345678901234567890123"

	for _, tc := range []struct {
		resource model.Model
		link     string
	}{
		{ImageEntry{Ref: imageRef(t, "acme/app:v1")}, "https://console.unikraft.cloud/org/acme/images/app/tag/v1"},
		{ImageEntry{Ref: imageRef(t, "index.unikraft.io/acme/team/app:v1")}, "https://console.unikraft.cloud/org/acme/images/team/app/tag/v1"},
		{Image{Ref: imageRef(t, "acme/app@sha256:"+hex)}, "https://console.unikraft.cloud/org/acme/images/app/sha256/" + hex},
		{ImageEntry{Ref: imageRef(t, "official/nginx:latest")}, ""},
		{ImageEntry{Ref: imageRef(t, "ghcr.io/acme/app:v1")}, ""},
	} {
		fields, err := tc.resource.Fields(ctx)
		require.NoError(t, err)
		assert.Equal(t, tc.link, fieldLink(ctx, tc.resource, fields, "ref"), "%v", tc.resource)

		link := model.GetFieldByPathString(fields, "link")
		require.Len(t, link, 1, "%v", tc.resource)
		assert.Equal(t, tc.link, link[0].Value, "%v", tc.resource)
	}
}

func TestResourcesWithoutAnOrganizationHaveNoLink(t *testing.T) {
	ctx := config.WithConfig(t.Context(), &config.Config{
		DefaultProfile: "default",
		Profiles: map[string]config.Profile{
			"default": {Type: config.ProfileTypeCloud, Name: "default", Token: "token", ControlPlane: "https://api.unikraft.cloud"},
		},
	})

	volume := Volume{Metro: "fra", Name: "data"}
	fields, err := volume.Fields(ctx)
	require.NoError(t, err)
	assert.Empty(t, nameLink(ctx, volume, fields))
	link := model.GetFieldByPathString(fields, "link")
	require.Len(t, link, 1)
	assert.True(t, link[0].IsEmpty())
}

func TestPatchWireFormat(t *testing.T) {
	// spec gives the PATCH value that instancePatchSpec makes for v at path.
	spec := func(path string, v any) func(t *testing.T) any {
		return func(t *testing.T) any {
			_, value, err := instancePatchSpec(t.Context(), path, patchOpSet, v)
			require.NoError(t, err)
			return value
		}
	}
	tests := []struct {
		name  string
		value func(t *testing.T) any
		want  string
	}{
		{
			name: "image with a pull policy and headers",
			value: func(t *testing.T) any {
				fields := []model.Field{
					{Name: "pull-policy", Edit: &model.Patch{Set: new(platform.PullPolicyAlways)}},
					{Name: "image-headers", Edit: &model.Patch{Set: map[string]string{"X-Foo": "1"}}},
				}
				patches := []patchReq[platform.MutableInstanceProperty]{{
					Op:    patchOpSet,
					Prop:  platform.MutableInstancePropertyImage,
					Value: "nginx:latest",
				}}
				patches, err := setImageOptions(fields, platform.MutableInstancePropertyImage, patches)
				require.NoError(t, err)
				require.Len(t, patches, 1)
				return patches[0].Value
			},
			want: `{"url":"nginx:latest","pull_policy":"always","headers":{"X-Foo":"1"}}`,
		},
		{
			name: "rom with a pull policy and headers",
			value: func(t *testing.T) any {
				roms := []*InstanceRom{{Name: "r", Image: "r:1", PullPolicy: new(platform.PullPolicyNever), Headers: map[string]string{"X-Foo": "1"}}}
				_, value, err := instancePatchSpec(t.Context(), "roms", patchOpSet, roms)
				require.NoError(t, err)
				return value
			},
			want: `[{"name":"r","image":{"url":"r:1","pull_policy":"never","headers":{"X-Foo":"1"}}}]`,
		},
		{
			name: "plugin with a pull policy and headers",
			value: func(t *testing.T) any {
				plugins := []*InstancePlugin{{Name: "p", Image: "p:1", PullPolicy: new(platform.PullPolicyIfNotPresent), Headers: map[string]string{"X-Foo": "1"}}}
				_, value, err := instancePatchSpec(t.Context(), "plugins", patchOpSet, plugins)
				require.NoError(t, err)
				return value
			},
			want: `[{"name":"p","image":{"url":"p:1","pull_policy":"if_not_present","headers":{"X-Foo":"1"}}}]`,
		},
		{
			name:  "no entrypoint restores the entrypoint of the image",
			value: spec("runtime.entrypoint", InstanceArgs(nil)),
			want:  `null`,
		},
		{
			name:  "empty entrypoint",
			value: spec("runtime.entrypoint", InstanceArgs{}),
			want:  `[]`,
		},
		{
			name:  "entrypoint",
			value: spec("runtime.entrypoint", InstanceArgs{"/bin/sh", "-c"}),
			want:  `["/bin/sh","-c"]`,
		},
		{
			name:  "no args restore the cmd of the image",
			value: spec("runtime.args", InstanceArgs(nil)),
			want:  `null`,
		},
		{
			name:  "empty workdir restores the workdir of the image",
			value: spec("runtime.workdir", ""),
			want:  `""`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The SDK encodes the value inside a PATCH item, so the test does too.
			body, err := json.Marshal(platform.UpdateInstancesRequestItem{Value: new(tt.value(t))})
			require.NoError(t, err)
			var item struct {
				Value json.RawMessage `json:"value"`
			}
			require.NoError(t, json.Unmarshal(body, &item))
			assert.JSONEq(t, tt.want, string(item.Value))
		})
	}
}
