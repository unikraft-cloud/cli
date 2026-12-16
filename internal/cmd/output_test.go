// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd_test

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"

	integ "unikraft.com/cli/internal/integration"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/lineage"

	"unikraft.com/cli/internal/cmd"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/model"
	modelcmd "unikraft.com/cli/pkg/model/cmd"
)

// sectionHeader returns a header line centered within 80 characters.
func sectionHeader(name string) string {
	const width = 80
	middle := " " + name + " "
	pad := width - len(middle)
	left := pad / 2
	right := pad - left
	return strings.Repeat("=", left) + middle + strings.Repeat("=", right)
}

// dumpResource renders a resource using kv, kv-all, table, and debug printers
// and returns the concatenated output.
func dumpResource(t *testing.T, res model.Model) string {
	t.Helper()
	var output strings.Builder

	type section struct {
		name       string
		format     modelcmd.PrinterType
		fieldSpecs []string
	}

	sections := []section{
		{"kv", modelcmd.PrinterTypeKeyValue, nil},
		{"kv-all", modelcmd.PrinterTypeKeyValue, []string{"all"}},
		{"table", modelcmd.PrinterTypeTable, nil},
		{"debug", modelcmd.PrintTypeDebug, nil},
	}

	for _, s := range sections {
		printer := modelcmd.Printer{Type: s.format}

		var buf bytes.Buffer
		err := printer.Print(t.Context(), &buf, s.fieldSpecs, res, res)
		require.NoError(t, err)

		rendered := ansi.Strip(buf.String())
		rendered = strings.TrimRightFunc(rendered, unicode.IsSpace)

		output.WriteString(sectionHeader(s.name) + "\n")
		output.WriteString(rendered)
		output.WriteString("\n\n")
	}

	return strings.TrimRightFunc(output.String(), unicode.IsSpace) + "\n"
}

// TestOutput runs printer/output tests for all resource types.
// They construct static sample data and verify that rendering through
// kv/kv-all/table/debug printers is stable.
func TestOutput(t *testing.T) {
	t.Parallel()

	run := func(name string, fn func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t)
		})
	}

	run("instances", instancesOutputTests)
	run("instance-templates", instanceTemplatesOutputTests)
	run("instance-checkpoints", instanceCheckpointsOutputTests)
	run("instance-history", instanceHistoryOutputTests)
	run("graph-sample", graphSampleOutputTests)
	run("volumes", volumesOutputTests)
	run("volume-templates", volumeTemplatesOutputTests)
	run("services", servicesOutputTests)
	run("certificates", certificatesOutputTests)
	run("images", imagesOutputTests)
	run("instances-http-oci", instancesHTTPOCIOutputTests)
	run("instances-vscaling", instancesVScalingOutputTests)
}

func instancesOutputTests(t *testing.T) {
	sample := cmd.Instance{
		Metro: "fra",
		Name:  "my-instance",
		UUID:  "7b79b250-0658-4d10-8dc0-d854399d7e74",
		Tags:  []string{"env-prod", "team-core"},
		Annotations: map[string]string{
			"env":              "production",
			"example.com/team": "platform",
		},
		State: types.InstanceState(platform.InstanceStateRunning),
		Service: &cmd.InstanceService{
			Name: "my-service",
			UUID: "a1b2c3d4-e5f6-7890-abcd-ef1234567890",
			Services: []*cmd.Service{
				{Source: 443, Destination: 8080, Handlers: []platform.ConnectionHandler{"tls", "http"}},
			},
			Domains: []cmd.Domain{
				{FQDN: "example.unikraft.app"},
			},
		},
		Volumes: []*cmd.InstanceVolume{
			{Name: "my-volume", At: "/data", Readonly: true},
		},
		Roms: []*cmd.InstanceRom{
			{Name: "my-rom", Image: "myuser/my-rom:latest", At: "/rom"},
		},
		Plugins: []*cmd.InstancePlugin{
			{Name: "sandbox", Image: "plugins/sandbox:latest", Config: `{"timeout":30}`},
		},
		ScaleToZero: cmd.InstanceScaleToZero{
			Policy:       "on",
			Stateful:     true,
			CooldownTime: 500,
			NotifyTime:   100,
		},
	}
	sample.Runtime.Args = cmd.InstanceArgs{"arg1", "arg2"}
	sample.Runtime.Env = map[string]string{"KEY1": "val1", "KEY2": "val2"}
	sample.Resources.Memory.Current = 256
	sample.Resources.VCPUs.Current = 2
	sample.PrivateFQDN = "my-instance.internal"
	sample.Networks = []*cmd.InstanceNetwork{
		{
			Name:      "my-instance-eth0",
			UUID:      "net-uuid-1234",
			PrivateIP: "192.168.1.10",
			MAC:       "aa:bb:cc:dd:ee:ff",
			Relay: &cmd.InstanceNetworkRelay{
				Name: "my-router-eth0",
				UUID: "net-uuid-5678",
				DNS:  new(true),
				Instance: &struct{ cmd.Link[cmd.Instance] }{
					cmd.Link[cmd.Instance]{Name: "my-router", UUID: "inst-uuid-5678"},
				},
			},
		},
		{
			Name:      "my-instance-eth1",
			UUID:      "net-uuid-9abc",
			PrivateIP: "192.168.1.11",
			MAC:       "aa:bb:cc:dd:ee:00",
			TapName:   "tap0",
		},
	}
	vmType := platform.InstanceTypeFull
	sample.Type_ = &vmType
	sample.Gpus = []cmd.InstanceGpu{
		{UUID: "gpu-uuid-1234", Model: "10de:1eb8"},
	}
	sample.Resources.GPUs = len(sample.Gpus)
	sample.Timing.Uptime = new(types.DurationMS(1500))
	sample.Timing.BootTime = new(types.DurationUS(250000))
	sample.Timing.NetTime = new(types.DurationUS(100000))
	sample.Timing.StartPrereqTime = new(types.DurationUS(0))
	sample.Timing.VmmPrestartTime = new(types.DurationUS(3000))
	sample.Timing.VmmStartTime = new(types.DurationUS(5000))
	sample.Timing.VmmLoadTime = new(types.DurationUS(20000))
	sample.Timing.VmmReadyTime = new(types.DurationUS(30000))
	sample.Restart.Policy = "always"
	sample.Restart.StartCount = 3
	sample.Restart.RestartCount = 1
	schedPriority := platform.SchedPriorityHigh
	sample.SchedPriority = &schedPriority
	sample.Stop.Reason = "crashed"
	sample.Stop.Origin = "kernel"
	exitCode := uint32(1)
	sample.Stop.ExitCode = &exitCode
	require.NoError(t, sample.Image.UnmarshalText([]byte("nginx:latest")))

	integ.Gild[model.Model](t, dumpResource, sample)
}

// Every other sample carries a registry reference, so nothing exercises how an
// OCI layout served over HTTP renders.
func instancesHTTPOCIOutputTests(t *testing.T) {
	sample := cmd.Instance{
		Metro: "fra",
		Name:  "my-instance",
		UUID:  "a1b2c3d4-e5f6-7890-abcd-ef1234567890",
		State: types.InstanceState(platform.InstanceStateRunning),
	}
	sample.Resources.Memory.Current = 256
	sample.Resources.VCPUs.Current = 1
	require.NoError(t, sample.Image.UnmarshalText([]byte(
		"https+oci://cdn.example.com/me/app/@sha256:"+
			"43d3d758e6fba7d4734ac142cfdbf8aa786fcbbfd828017eecaadc5140a4b190")))

	integ.Gild[model.Model](t, dumpResource, sample)
}

func instancesVScalingOutputTests(t *testing.T) {
	sample := cmd.Instance{
		Metro: "fra",
		Name:  "my-instance",
		UUID:  "c3d4e5f6-a7b8-9012-cdef-0123456789ab",
		State: types.InstanceState(platform.InstanceStateRunning),
		Type_: new(platform.InstanceTypeMicro),
	}
	sample.Resources.Memory = cmd.InstanceMemory{Current: 768, Min: 256, Max: 1024}
	sample.Resources.VCPUs = cmd.InstanceVCPUs{Current: 4, Min: 1, Max: 4}
	require.NoError(t, sample.Image.UnmarshalText([]byte("nginx:latest")))

	integ.Gild[model.Model](t, dumpResource, sample)
}

func instanceTemplatesOutputTests(t *testing.T) {
	sample := cmd.InstanceTemplate{
		Metro: "fra",
		Name:  "my-template",
		UUID:  "d4e5f6a7-b8c9-0123-def0-123456789abc",
		Tags:  []string{"env-staging"},
		Annotations: map[string]string{
			"env": "staging",
		},
		State: types.InstanceState(platform.InstanceStateTemplate),
		Type_: new(platform.InstanceTypeMicro),
	}
	sample.Resources.Memory = 128
	sample.Resources.VCPUs = 1
	sample.Snapshot.UUID = "1b2c3d4e-5f6a-7890-bcde-f1234567890a"
	sample.Timing.BootTime = new(types.DurationUS(12000))
	sample.Timing.NetTime = new(types.DurationUS(34000))
	sample.Timing.TemplateTime = new(types.DurationUS(56000))
	require.NoError(t, sample.Image.UnmarshalText([]byte("nginx:latest")))

	integ.Gild[model.Model](t, dumpResource, sample)
}

func instanceCheckpointsOutputTests(t *testing.T) {
	sample := cmd.InstanceCheckpoint{
		MetroName: "fra",
		Name:      "my-checkpoint",
		UUID:      "f6a7b8c9-d0e1-2345-f012-3456789abcde",
		Tags:      []string{"env-prod", "team-core"},
		Annotations: map[string]string{
			"env":              "production",
			"example.com/team": "platform",
		},
		DeleteLock: true,
		State:      types.InstanceState(platform.InstanceStateCheckpoint),
		Type_:      new(platform.InstanceTypeMicro),
		Volumes: []cmd.InstanceTemplateVolume{
			{Name: "my-volume", At: "/data", Readonly: true},
		},
	}
	sample.Runtime.Args = cmd.InstanceArgs{"arg1", "arg2"}
	sample.Runtime.Env = map[string]string{"KEY1": "val1", "KEY2": "val2"}
	sample.Resources.Memory = 256
	sample.Resources.VCPUs = 2
	sample.Restart.Policy = "always"
	sample.Snapshot.UUID = "2c3d4e5f-6a7b-8901-cdef-1234567890ab"
	sample.Timing.BootTime = new(types.DurationUS(12000))
	sample.Timing.NetTime = new(types.DurationUS(34000))
	sample.Timing.CheckpointTime = new(types.DurationUS(78000))
	require.NoError(t, sample.Image.UnmarshalText([]byte("nginx:latest")))

	integ.Gild[model.Model](t, dumpResource, sample)
}

func instanceHistoryOutputTests(t *testing.T) {
	sample := cmd.InstanceHistoryEntry{
		Metro:    "fra",
		Name:     "my-fork",
		Kind:     lineage.KindInstance,
		State:    new(types.InstanceState(platform.InstanceStateRunning)),
		UUID:     "f6a7b8c9-d0e1-2345-f012-3456789abcde",
		Parent:   "my-checkpoint",
		Relation: lineage.RelationForkedFrom,
		Target:   "fra/my-fork",
		// Created is left nil so it renders deterministically instead of
		// as a wall-clock-relative string.
	}

	integ.Gild[model.Model](t, dumpResource, sample)
}

func graphSampleOutputTests(t *testing.T) {
	sample := modelcmd.GraphSample{
		Time:     modelcmd.GraphTime(time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)),
		Metro:    "fra",
		Target:   "my-instance",
		Field:    "cpu",
		Value:    modelcmd.NewGraphValue(0.125),
		Unit:     "ratio",
		UUID:     "6f1f9e6e-3c34-4d07-9e0a-3b2d7f1c2a10",
		Resource: "fra/my-instance",
	}
	zero, small, missing, text := sample, sample, sample, sample
	zero.Value = modelcmd.NewGraphValue(0)
	small.Value = modelcmd.NewGraphValue(0.00025)
	missing.Value = modelcmd.GraphValue{}
	text.Field, text.Value, text.Unit = "state", modelcmd.NewGraphText("running"), ""

	integ.Gild[model.Model](t, dumpResource, sample, zero, small, missing, text)
}

func volumesOutputTests(t *testing.T) {
	sample := cmd.Volume{
		Metro: "fra",
		Name:  "my-volume",
		UUID:  "a1b2c3d4-e5f6-7890-abcd-ef1234567890",
		Node:  "node-1",
		Tags:  []string{"env-prod"},
		State: types.VolumeState(platform.VolumeStateAvailable),
		Size:  50,
		Free:  new(types.SizeMebibytes(10)),
		Usage: types.MeterUsage[types.SizeMebibytes]{
			Used:  40,
			Total: 50,
		},
		Filesystem:  "ext4",
		QuotaPolicy: "hard",
		Persistent:  true,
		AccessMode:  new(types.AccessMode(platform.VolumeAccessModeRwo)),
	}

	integ.Gild[model.Model](t, dumpResource, sample)
}

func volumeTemplatesOutputTests(t *testing.T) {
	sample := cmd.VolumeTemplate{
		Metro:      "fra",
		Name:       "my-vol-template",
		UUID:       "e5f6a7b8-c9d0-1234-ef01-23456789abcd",
		Tags:       []string{"env-staging"},
		State:      types.VolumeState(platform.VolumeStateAvailable),
		Size:       20,
		Filesystem: "ext4",
		Persistent: true,
	}

	integ.Gild[model.Model](t, dumpResource, sample)
}

func servicesOutputTests(t *testing.T) {
	sample := cmd.ServiceGroup{
		Metro:      "fra",
		Name:       "my-service",
		UUID:       "b2c3d4e5-f6a7-8901-bcde-f12345678901",
		Persistent: true,
		Autoscale:  true,
		Services: []*cmd.Service{
			{
				Source:      443,
				Destination: 8080,
				Protocol:    "tcp",
				Handlers:    []platform.ConnectionHandler{"tls", "http"},
			},
			{
				Source:      80,
				Destination: 443,
				Protocol:    "tcp",
				Handlers:    []platform.ConnectionHandler{"http", "redirect"},
			},
			{
				Source:      53,
				Destination: 53,
				Protocol:    "udp",
				IP:          "203.0.113.10",
			},
		},
		Domains: []cmd.Domain{
			{FQDN: "example.unikraft.app"},
		},
	}
	sample.Limits.Soft = 5
	sample.Limits.Hard = 50

	integ.Gild[model.Model](t, dumpResource, sample)
}

func certificatesOutputTests(t *testing.T) {
	sample := cmd.Certificate{
		Metro:        "fra",
		Name:         "my-cert",
		UUID:         "c3d4e5f6-a7b8-9012-cdef-123456789012",
		CommonName:   "example.unikraft.app",
		Subject:      "CN=example.unikraft.app",
		Issuer:       "CN=Test CA",
		SerialNumber: "1234567890",
		State:        types.CertificateState(platform.CertificateStateValid),
	}

	integ.Gild[model.Model](t, dumpResource, sample)
}

func imagesOutputTests(t *testing.T) {
	sample := &cmd.Image{
		Digest: digest.Digest("sha256:a3ed95caeb02ffe68cdd9fd84406680ae93d633cb16422d00e8a7c22955b46d4"),
		Config: cmd.ImageConfig{
			Cmd: []string{"/usr/sbin/nginx", "-g", "daemon off;"},
			Env: map[string]string{"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
		},
		Metadata: cmd.ImageMetadata{
			Author: "unikraft.io",
		},
		Kernel: &cmd.ImageFile{
			Digest:    digest.Digest("sha256:b3ed95caeb02ffe68cdd9fd84406680ae93d633cb16422d00e8a7c22955b46d4"),
			MediaType: "application/vnd.unikraft.kernel.v1",
			Size:      types.SizeBytes(4194304),
		},
		Initrd: &cmd.ImageFile{
			Digest:    digest.Digest("sha256:c3ed95caeb02ffe68cdd9fd84406680ae93d633cb16422d00e8a7c22955b46d4"),
			MediaType: "application/vnd.unikraft.initrd.v1",
			Size:      types.SizeBytes(1048576),
		},
		KernelDebug: &cmd.ImageFile{
			Digest:    digest.Digest("sha256:d3ed95caeb02ffe68cdd9fd84406680ae93d633cb16422d00e8a7c22955b46d4"),
			MediaType: "application/vnd.unikraft.kernel.v1",
			Size:      types.SizeBytes(8388608),
		},
		Roms: []cmd.ImageFile{
			{
				Digest:    digest.Digest("sha256:e3ed95caeb02ffe68cdd9fd84406680ae93d633cb16422d00e8a7c22955b46d4"),
				MediaType: "application/vnd.unikraft.rom.v1",
				Size:      types.SizeBytes(524288),
			},
		},
	}
	require.NoError(t, sample.Ref.UnmarshalText([]byte("nginx:latest")))
	require.NoError(t, sample.Config.Platform.UnmarshalText([]byte("linux/amd64")))

	integ.Gild[model.Model](t, dumpResource, sample)
}
