// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cloud/sdk/platform"

	"unikraft.com/cli/internal/cmd"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/patch"
	"unikraft.com/cli/pkg/model/value"
)

// TestJSONRoundTrip covers types that accept both a compact text form and a
// full object form from JSON/YAML (the `--load`/`--save` and visual editing
// paths).
//
// Any type implementing UnmarshalText needs its own UnmarshalJSON, because
// encoding/json will only ever feed a TextUnmarshaler a JSON *string* and
// rejects objects/arrays outright. Likewise a type implementing MarshalText
// needs its own MarshalJSON, or encoding/json collapses it to that compact
// string and silently drops every field the text form cannot express.
func TestJSONRoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		object     string
		text       string
		into       func() any
		wantObject any
		wantText   any
		// marshalsToObject asserts the encoded form keeps all fields rather
		// than collapsing to a bare JSON string.
		marshalsToObject bool
	}{
		{
			name:   "InstanceService",
			object: `{"name":"my-group","domains":[{"fqdn":"example.com"}],"soft-limit":5,"hard-limit":10}`,
			text:   `"my-group"`,
			into:   func() any { return &cmd.InstanceService{} },
			wantObject: func() any {
				s := &cmd.InstanceService{
					Domains:   []cmd.Domain{{FQDN: "example.com"}},
					SoftLimit: 5,
					HardLimit: 10,
				}
				s.Name = "my-group"
				return s
			}(),
			wantText: func() any {
				s := &cmd.InstanceService{}
				s.Name = "my-group"
				return s
			}(),
			marshalsToObject: true,
		},
		{
			name:   "InstanceVolume",
			object: `{"name":"my-volume","at":"/data","readonly":true,"size":"1GiB"}`,
			text:   `"my-volume:/data:ro:size=1GiB"`,
			into:   func() any { return &cmd.InstanceVolume{} },
			wantObject: func() any {
				v := &cmd.InstanceVolume{At: "/data", Readonly: true, Size: 1024}
				v.Name = "my-volume"
				return v
			}(),
			wantText: func() any {
				v := &cmd.InstanceVolume{At: "/data", Readonly: true, Size: 1024}
				v.Name = "my-volume"
				return v
			}(),
			marshalsToObject: true,
		},
		{
			name:       "InstanceRom",
			object:     `{"name":"my-rom","image":"myuser/my-rom:latest","at":"/rom"}`,
			text:       `"image=myuser/my-rom:latest,at=/rom,name=my-rom"`,
			into:       func() any { return &cmd.InstanceRom{} },
			wantObject: &cmd.InstanceRom{Name: "my-rom", Image: "myuser/my-rom:latest", At: "/rom"},
			wantText:   &cmd.InstanceRom{Name: "my-rom", Image: "myuser/my-rom:latest", At: "/rom"},
		},
		{
			name:       "InstanceRomDir",
			object:     `{"name":"my-rom","dir":"./mydata","at":"/rom"}`,
			text:       `"name=my-rom,dir=./mydata,at=/rom"`,
			into:       func() any { return &cmd.InstanceRom{} },
			wantObject: &cmd.InstanceRom{Name: "my-rom", Dir: "./mydata", At: "/rom"},
			wantText:   &cmd.InstanceRom{Name: "my-rom", Dir: "./mydata", At: "/rom"},
		},
		{
			name:       "InstancePlugin",
			object:     `{"name":"logger","image":"plugins/logger:latest","config":{"level":"debug"}}`,
			text:       `"name=logger,image=plugins/logger:latest,config={\"level\":\"debug\"}"`,
			into:       func() any { return &cmd.InstancePlugin{} },
			wantObject: &cmd.InstancePlugin{Name: "logger", Image: "plugins/logger:latest", Config: `{"level":"debug"}`},
			wantText:   &cmd.InstancePlugin{Name: "logger", Image: "plugins/logger:latest", Config: `{"level":"debug"}`},
		},
		{
			name:   "InstanceNetwork",
			object: `{"name":"eth1","mac":"aa:bb:cc:dd:ee:ff","tap-name":"tap0","ip":"10.0.0.5/24","autoconfig":false}`,
			text:   `"name=eth1,tap-name=tap0"`,
			into:   func() any { return &cmd.InstanceNetwork{} },
			wantObject: &cmd.InstanceNetwork{
				Name:       "eth1",
				MAC:        "aa:bb:cc:dd:ee:ff",
				TapName:    "tap0",
				IP:         "10.0.0.5/24",
				Autoconfig: new(false),
			},
			wantText:         &cmd.InstanceNetwork{Name: "eth1", TapName: "tap0"},
			marshalsToObject: true,
		},
		{
			name:   "InstanceNetworkRelay",
			object: `{"relay":{"name":"my-router-eth0","uuid":"9f8e-7d6c","dns":false}}`,
			text:   `"relay.name=my-router-eth0"`,
			into:   func() any { return &cmd.InstanceNetwork{} },
			wantObject: &cmd.InstanceNetwork{
				Relay: &cmd.InstanceNetworkRelay{
					Name: "my-router-eth0",
					UUID: "9f8e-7d6c",
					DNS:  new(false),
				},
			},
			wantText:         &cmd.InstanceNetwork{Relay: &cmd.InstanceNetworkRelay{Name: "my-router-eth0"}},
			marshalsToObject: true,
		},
		{
			name:   "InstanceScaleToZero",
			object: `{"policy":"on","stateful":true,"cooldown-time":0.5,"notify-time":0.1}`,
			text:   `"on"`,
			into:   func() any { return &cmd.InstanceScaleToZero{} },
			wantObject: &cmd.InstanceScaleToZero{
				Policy:       "on",
				Stateful:     true,
				CooldownTime: types.DurationMS(500),
				NotifyTime:   types.DurationMS(100),
			},
			wantText:         &cmd.InstanceScaleToZero{Policy: "on"},
			marshalsToObject: true,
		},
		{
			name:       "Service",
			object:     `{"source":443,"destination":8080,"handlers":["tls","http"]}`,
			text:       `"443:8080/tls+http"`,
			into:       func() any { return &cmd.Service{} },
			wantObject: &cmd.Service{Source: 443, Destination: 8080, Handlers: []platform.ConnectionHandler{"tls", "http"}},
			wantText:   &cmd.Service{Source: 443, Destination: 8080, Handlers: []platform.ConnectionHandler{"tls", "http"}},
			// Service.MarshalText renders "443:8080/tls+http"; MarshalJSON must win.
			marshalsToObject: true,
		},
		{
			name:       "Domain",
			object:     `{"fqdn":"example.com"}`,
			text:       `"example.com"`,
			into:       func() any { return &cmd.Domain{} },
			wantObject: &cmd.Domain{FQDN: "example.com"},
			wantText:   &cmd.Domain{FQDN: "example.com"},
		},
		{
			name:   "DomainWithCertificate",
			object: `{"fqdn":"example.com","certificate":"fra/my-cert"}`,
			text:   `"example.com"`,
			into:   func() any { return &cmd.Domain{} },
			wantObject: func() any {
				d := &cmd.Domain{FQDN: "example.com"}
				d.Certificate.Metro = "fra"
				d.Certificate.Name = "my-cert"
				return d
			}(),
			wantText: &cmd.Domain{FQDN: "example.com"},
		},
		{
			// Whitespace around a key belongs to neither the metro nor the name;
			// multimetro.ParseKey would otherwise keep it.
			name:   "TextLinkPadded",
			object: `{"name":"my-cert"}`,
			text:   `"  my-cert  "`,
			into:   func() any { return &cmd.TextLink[cmd.Certificate]{} },
			wantObject: func() any {
				l := &cmd.TextLink[cmd.Certificate]{}
				l.Name = "my-cert"
				return l
			}(),
			wantText: func() any {
				l := &cmd.TextLink[cmd.Certificate]{}
				l.Name = "my-cert"
				return l
			}(),
			marshalsToObject: true,
		},
		{
			// A certificate link keeps both name and uuid through JSON, and
			// accepts either form on the way in - same as InstanceService.
			name:   "TextLink",
			object: `{"metro":"fra","name":"my-cert","uuid":"9f8e-7d6c"}`,
			text:   `"fra/my-cert"`,
			into:   func() any { return &cmd.TextLink[cmd.Certificate]{} },
			wantObject: func() any {
				l := &cmd.TextLink[cmd.Certificate]{}
				l.Metro, l.Name, l.UUID = "fra", "my-cert", "9f8e-7d6c"
				return l
			}(),
			wantText: func() any {
				l := &cmd.TextLink[cmd.Certificate]{}
				l.Metro, l.Name = "fra", "my-cert"
				return l
			}(),
			marshalsToObject: true,
		},
		{
			name:       "InstanceArgs",
			object:     `["--verbose","--port=80"]`,
			text:       `"--verbose --port=80"`,
			into:       func() any { return &cmd.InstanceArgs{} },
			wantObject: &cmd.InstanceArgs{"--verbose", "--port=80"},
			wantText:   &cmd.InstanceArgs{"--verbose", "--port=80"},
		},
		{
			// An empty list, not a missing one, sets an empty entrypoint.
			name:       "InstanceArgsEmpty",
			object:     `[]`,
			text:       `"[]"`,
			into:       func() any { return &cmd.InstanceArgs{} },
			wantObject: &cmd.InstanceArgs{},
			wantText:   &cmd.InstanceArgs{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			t.Run("decode object", func(t *testing.T) {
				got := tt.into()
				require.NoError(t, json.Unmarshal([]byte(tt.object), got))
				assert.Equal(t, tt.wantObject, got)
			})

			t.Run("decode text", func(t *testing.T) {
				got := tt.into()
				require.NoError(t, json.Unmarshal([]byte(tt.text), got))
				assert.Equal(t, tt.wantText, got)
			})

			t.Run("encode round-trip", func(t *testing.T) {
				encoded, err := json.Marshal(tt.wantObject)
				require.NoError(t, err)
				if tt.marshalsToObject {
					assert.NotEqual(t, byte('"'), encoded[0],
						"encoded to a bare string, dropping fields: %s", encoded)
				}

				got := tt.into()
				require.NoError(t, json.Unmarshal(encoded, got))
				assert.Equal(t, tt.wantObject, got)
			})
		})
	}
}

// TestParseTextFields covers the --set path, which reaches these types
// through value.Parse rather than encoding/json. A nested reference such as
// certificate= resolves via that field's own UnmarshalText, so a type that
// only satisfies encoding/json is not enough here.
func TestParseTextFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  cmd.Domain
	}{
		{
			name:  "fqdn only",
			input: "fqdn=example.com",
			want:  cmd.Domain{FQDN: "example.com"},
		},
		{
			name:  "certificate by name",
			input: "fqdn=example.com,certificate=my-cert",
			want: func() cmd.Domain {
				d := cmd.Domain{FQDN: "example.com"}
				d.Certificate.Name = "my-cert"
				return d
			}(),
		},
		{
			name:  "certificate with metro",
			input: "name=demo,certificate=fra/my-cert",
			want: func() cmd.Domain {
				d := cmd.Domain{Name: "demo"}
				d.Certificate.Metro = "fra"
				d.Certificate.Name = "my-cert"
				return d
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := value.Parse[cmd.Domain]([]string{tt.input})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestEditPatches covers the --set/--add/--del paths, where each flag carries
// one element verbatim and multi-value patches come from repeating it.
func TestEditPatches(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		res     model.Model
		spec    patch.PatchSpec
		want    map[string]string
		wantErr string
	}{
		{
			name: "volumes add repeated",
			res:  cmd.Instance{},
			spec: patch.PatchSpec{Add: map[string][]string{"volumes": {"a:/x", "b:/y:ro"}}},
			want: map[string]string{"volumes.add": "[a:/x, b:/y:ro]"},
		},
		{
			name: "volumes del by name",
			res:  cmd.Instance{},
			spec: patch.PatchSpec{Del: map[string][]string{"volumes": {"my-vol"}}},
			want: map[string]string{"volumes.del": `["my-vol"]`},
		},
		{
			// Roms delete by bare name, matching volumes.
			name: "roms del by name",
			res:  cmd.Instance{},
			spec: patch.PatchSpec{Del: map[string][]string{"roms": {"r1", "r2"}}},
			want: map[string]string{"roms.del": `["r1", "r2"]`},
		},
		{
			name: "plugins set with config",
			res:  cmd.Instance{},
			spec: patch.PatchSpec{Set: map[string][]string{"plugins": {`name=logger,image=plugins/logger:latest,config={"level":"debug"}`}}},
			want: map[string]string{"plugins.set": `[name=logger, image=plugins/logger:latest, config={"level":"debug"}]`},
		},
		{
			name: "plugins add",
			res:  cmd.Instance{},
			spec: patch.PatchSpec{Add: map[string][]string{"plugins": {"name=sandbox,image=plugins/sandbox:latest"}}},
			want: map[string]string{"plugins.add": "[name=sandbox, image=plugins/sandbox:latest]"},
		},
		{
			name:    "plugins set without rom rejected",
			res:     cmd.Instance{},
			spec:    patch.PatchSpec{Set: map[string][]string{"plugins": {`config={"level":"debug"}`}}},
			wantErr: "must specify name= for a plugin",
		},
		{
			name: "plugins del by name",
			res:  cmd.Instance{},
			spec: patch.PatchSpec{Del: map[string][]string{"plugins": {"logger", "sandbox"}}},
			want: map[string]string{"plugins.del": `["logger", "sandbox"]`},
		},
		{
			name: "env keeps commas verbatim",
			res:  cmd.Instance{},
			spec: patch.PatchSpec{Set: map[string][]string{"runtime.env": {"A=1", "B=x,y"}}},
			want: map[string]string{"runtime.env.set": "A=1, B=x,y"},
		},
		{
			name: "services set repeated",
			res:  cmd.ServiceGroup{},
			spec: patch.PatchSpec{Set: map[string][]string{"services": {"443:8080/tls", "80:80/http"}}},
			want: map[string]string{"services.set": "[443:8080/tls, 80:80/http]"},
		},
		{
			name: "services add udp",
			res:  cmd.ServiceGroup{},
			spec: patch.PatchSpec{Add: map[string][]string{"services": {"53:53/udp@203.0.113.10"}}},
			want: map[string]string{"services.add": "[53:53/udp@203.0.113.10]"},
		},
		{
			name: "services set explicit tcp",
			res:  cmd.ServiceGroup{},
			spec: patch.PatchSpec{Set: map[string][]string{"services": {"443:8080/TCP+http+tls"}}},
			want: map[string]string{"services.set": "[443:8080/http+tls]"},
		},
		{
			name:    "services bad ip",
			res:     cmd.ServiceGroup{},
			spec:    patch.PatchSpec{Add: map[string][]string{"services": {"53:53/udp@nope"}}},
			wantErr: "invalid IP address",
		},
		{
			name:    "services two protocols",
			res:     cmd.ServiceGroup{},
			spec:    patch.PatchSpec{Add: map[string][]string{"services": {"53:53/udp+tcp@203.0.113.10"}}},
			wantErr: "protocol given more than once",
		},
		{
			name: "domains add with certificate",
			res:  cmd.ServiceGroup{},
			spec: patch.PatchSpec{Add: map[string][]string{"domains": {"fqdn=a.com,certificate=my-cert"}}},
			want: map[string]string{"domains.add": "[fqdn=a.com, certificate=my-cert]"},
		},
		{
			// A comma-joined value must fail loudly rather than silently
			// becoming one mangled element.
			name:    "csv volumes rejected",
			res:     cmd.Instance{},
			spec:    patch.PatchSpec{Add: map[string][]string{"volumes": {"a:/x,b:/y"}}},
			wantErr: "invalid volume option",
		},
		{
			// An instance's service group is create-only; edit it through
			// the service resource instead.
			name:    "instance service not editable",
			res:     cmd.Instance{},
			spec:    patch.PatchSpec{Set: map[string][]string{"service.domains": {"x.com"}}},
			wantErr: "fields not settable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fields, err := tt.res.Fields(t.Context())
			require.NoError(t, err)

			patched, err := patch.PatchedFields(t.Context(), fields, tt.spec)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)

			got := map[string]string{}
			for path, f := range model.IterFields(patched) {
				if f.Edit == nil {
					continue
				}
				for op, v := range map[string]any{"set": f.Edit.Set, "add": f.Edit.Add, "del": f.Edit.Del} {
					if v == nil {
						continue
					}
					s, err := value.Render(v, value.RenderOpts{})
					require.NoError(t, err)
					got[path.String()+"."+op] = s
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestNetworkCreatePatches checks that each --network value sets one network
// interface, and that the read-only keys cannot be set.
func TestNetworkCreatePatches(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		spec    map[string][]string
		want    []*cmd.InstanceNetwork
		wantErr string
	}{
		{
			name:    "dns without a relay target rejected",
			spec:    map[string][]string{"networks": {"name=eth1,relay.dns=false"}},
			wantErr: "relay requires relay.name or relay.uuid",
		},
		{
			name: "repeated builds one interface each",
			spec: map[string][]string{"networks": {
				"relay.name=my-router-eth0",
				"name=eth1,tap-name=tap0,ip=10.0.0.5/24,mac=aa:bb:cc:dd:ee:ff,autoconfig=false",
			}},
			want: []*cmd.InstanceNetwork{
				{Relay: &cmd.InstanceNetworkRelay{Name: "my-router-eth0"}},
				{
					Name:       "eth1",
					TapName:    "tap0",
					IP:         "10.0.0.5/24",
					MAC:        "aa:bb:cc:dd:ee:ff",
					Autoconfig: new(false),
				},
			},
		},
		{
			name:    "read-only keys rejected",
			spec:    map[string][]string{"networks": {"uuid=abc"}},
			wantErr: "unknown fields: [uuid]",
		},
		{
			name: "the json form cannot set read-only keys either",
			spec: map[string][]string{"networks": {`[{"name":"eth1","uuid":"abc","private-ip":"10.0.0.5"}]`}},
			want: []*cmd.InstanceNetwork{{Name: "eth1"}},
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
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)

			var got []*cmd.InstanceNetwork
			for path, f := range model.IterFields(patched) {
				if path.String() != "networks" || f.Create == nil {
					continue
				}
				got = f.Create.Set.([]*cmd.InstanceNetwork)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestLinkCollection guards cross-resource links on list fields.
// resource.FieldsFromStruct harvests the resource.Link interface only from
// ANONYMOUS struct fields, so a list element must stay a struct embedding
// Link. As a bare Link its links vanish from the TUI, partition teardown and
// the JSON "links" output, while the rest of the field tree looks identical.
func TestLinkCollection(t *testing.T) {
	t.Parallel()

	vol := cmd.Volume{}
	vol.AttachedTo = append(vol.AttachedTo, struct {
		cmd.Link[cmd.Instance]
	}{Name: "attached-inst"})
	vol.MountedBy = append(vol.MountedBy, struct {
		cmd.Link[cmd.Instance]
		ReadOnly bool `mirror:"readonly" field:",long" help:"Whether the instance mounts the volume read-only."`
	}{Name: "mounted-inst"})

	sg := cmd.ServiceGroup{}
	sg.Instances = append(sg.Instances, struct {
		cmd.Link[cmd.Instance]
	}{Name: "member-inst"})

	for _, tt := range []struct {
		res  model.Model
		path string
		want string
	}{
		{vol, "attached-to.0", "attached-inst"},
		{vol, "mounted-by.0", "mounted-inst"},
		{sg, "instances.0", "member-inst"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			fields, err := tt.res.Fields(t.Context())
			require.NoError(t, err)

			var got []string
			for path, f := range model.IterFields(fields) {
				if path.String() != tt.path {
					continue
				}
				for _, l := range f.Links {
					_, key, _ := l.Link()
					got = append(got, key.String())
				}
			}
			assert.Equal(t, []string{tt.want}, got, "link not collected for %s", tt.path)
		})
	}
}

// TestVisualNestedShortcuts guards the visual/--load path for shortcut flags
// that target a nested field, such as --publish (service.services) and
// --domain (service.domains). Their patches have to reach the editor at their
// own path: presented one level up they no longer match any field, and the
// reload fails outright or drops them.
func TestVisualNestedShortcuts(t *testing.T) {
	t.Parallel()

	fields, err := cmd.Instance{}.Fields(t.Context())
	require.NoError(t, err)

	pending, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{
		Create: true,
		Set: map[string][]string{
			"metro":            {"fra"},
			"name":             {"my-instance"},
			"image":            {"nginx:latest"},
			"service":          {"my-group"},
			"service.domains":  {"a.com"},
			"service.services": {"443:8080/tls"},
		},
	})
	require.NoError(t, err)

	var shown []byte
	out, err := patch.Create(t.Context(), cmd.Instance{}, fields, pending,
		func(_ context.Context, data []byte) ([]byte, error) {
			shown = data
			return data, nil
		})
	require.NoError(t, err)

	assert.Equal(t, `# instance
image: nginx
metro: fra
name: my-instance
service:
  domains:
  - fqdn: a.com
  name: my-group
  services:
  - destination: 8080
    handlers:
    - tls
    source: 443
`, string(shown))

	got := map[string]string{}
	for path, f := range model.IterFields(out) {
		if f.Create == nil || f.Create.Set == nil {
			continue
		}
		rendered, err := value.Render(f.Create.Set, value.RenderOpts{})
		require.NoError(t, err)
		got[path.String()] = rendered
	}
	assert.Equal(t, map[string]string{
		"metro":            "fra",
		"name":             "my-instance",
		"image":            "nginx",
		"service":          "my-group",
		"service.domains":  "[fqdn=a.com]",
		"service.services": "[443:8080/tls]",
	}, got)

	// Consuming the ancestor last must still leave unmatched keys behind for
	// the unknown-field check.
	_, err = patch.Create(t.Context(), cmd.Instance{}, fields, pending,
		func(_ context.Context, data []byte) ([]byte, error) {
			return append(data, []byte("bogus: 1\n")...), nil
		})
	require.ErrorContains(t, err, "unknown fields: [bogus]")
}

func TestVisualResources(t *testing.T) {
	t.Parallel()

	fields, err := cmd.Instance{}.Fields(t.Context())
	require.NoError(t, err)

	pending, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{
		Create: true,
		Set: map[string][]string{
			"metro":                {"fra"},
			"name":                 {"my-instance"},
			"image":                {"nginx:latest"},
			"resources.memory":     {"512MiB"},
			"resources.memory.max": {"1GiB"},
			"resources.vcpus":      {"2"},
		},
	})
	require.NoError(t, err)

	var shown []byte
	out, err := patch.Create(t.Context(), cmd.Instance{}, fields, pending,
		func(_ context.Context, data []byte) ([]byte, error) {
			shown = data
			return data, nil
		})
	require.NoError(t, err)

	assert.Equal(t, `# instance
image: nginx
metro: fra
name: my-instance
resources:
  memory:
    current: 512MiB
    max: 1GiB
  vcpus:
    current: 2
`, string(shown))

	got := map[string]any{}
	for path, f := range model.IterFields(out) {
		if f.Create != nil && f.Create.Set != nil {
			got[path.String()] = f.Create.Set
		}
	}
	assert.Equal(t, cmd.InstanceMemory{Current: 512}, got["resources.memory"])
	assert.Equal(t, types.SizeMebibytes(1024), got["resources.memory.max"])
	assert.Equal(t, cmd.InstanceVCPUs{Current: 2}, got["resources.vcpus"])
}

func TestVisualEditResources(t *testing.T) {
	t.Parallel()

	sample := cmd.Instance{Metro: "fra", Name: "my-instance"}
	sample.Resources.Memory = cmd.InstanceMemory{Current: 768, Min: 256, Max: 1024}
	sample.Resources.VCPUs = cmd.InstanceVCPUs{Current: 4, Min: 1, Max: 4}
	fields, err := sample.Fields(t.Context())
	require.NoError(t, err)

	var shown []byte
	out, err := patch.Edit(t.Context(), sample, fields, nil,
		func(_ context.Context, data []byte) ([]byte, error) {
			shown = data
			return data, nil
		})
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Equal(t, `# instance
resources:
  memory:
    current: 768MiB
  vcpus:
    current: 4
`, string(shown))

	fields, err = sample.Fields(t.Context())
	require.NoError(t, err)
	out, err = patch.Edit(t.Context(), sample, fields, nil,
		func(_ context.Context, data []byte) ([]byte, error) {
			return []byte("resources:\n  memory: 1GiB\n  vcpus:\n    current: 2\n"), nil
		})
	require.NoError(t, err)
	got := map[string]any{}
	for path, f := range model.IterFields(out) {
		if f.Edit != nil && f.Edit.Set != nil {
			got[path.String()] = f.Edit.Set
		}
	}
	assert.Equal(t, map[string]any{
		"resources.memory": cmd.InstanceMemory{Current: 1024},
		"resources.vcpus":  cmd.InstanceVCPUs{Current: 2},
	}, got)
}

func TestVisualEditResourceBounds(t *testing.T) {
	t.Parallel()

	sample := cmd.Instance{Metro: "fra", Name: "my-instance"}
	sample.Resources.Memory = cmd.InstanceMemory{Current: 768, Min: 256, Max: 1024}
	fields, err := sample.Fields(t.Context())
	require.NoError(t, err)

	_, err = patch.Edit(t.Context(), sample, fields, nil,
		func(_ context.Context, data []byte) ([]byte, error) {
			return []byte("resources:\n  memory:\n    current: 768MiB\n    min: 512MiB\n"), nil
		})
	require.ErrorContains(t, err, `unknown field "min"`)
}

func TestVisualRomDir(t *testing.T) {
	t.Parallel()

	fields, err := cmd.Instance{}.Fields(t.Context())
	require.NoError(t, err)

	pending, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{
		Create: true,
		Set: map[string][]string{
			"metro": {"fra"},
			"name":  {"my-instance"},
			"image": {"nginx:latest"},
			"roms":  {"name=data,dir=./mydata,at=/rom"},
		},
	})
	require.NoError(t, err)

	out, err := patch.Create(t.Context(), cmd.Instance{}, fields, pending,
		func(_ context.Context, data []byte) ([]byte, error) {
			return data, nil
		})
	require.NoError(t, err)

	for path, f := range model.IterFields(out) {
		if path.String() == "roms" {
			assert.Equal(t, []*cmd.InstanceRom{{Name: "data", Dir: "./mydata", At: "/rom"}}, f.Create.Set)
			return
		}
	}
	t.Fatal("roms not set")
}

func TestVisualNestedDurations(t *testing.T) {
	t.Parallel()

	fields, err := cmd.Instance{}.Fields(t.Context())
	require.NoError(t, err)

	pending, err := patch.PatchedFields(t.Context(), fields, patch.PatchSpec{
		Create: true,
		Set: map[string][]string{
			"metro":         {"fra"},
			"name":          {"my-instance"},
			"image":         {"nginx:latest"},
			"scale-to-zero": {"policy=on,cooldown-time=1500ms"},
		},
	})
	require.NoError(t, err)

	for _, tt := range []struct {
		name   string
		edited string
		want   cmd.InstanceScaleToZero
	}{
		{"unchanged", "", cmd.InstanceScaleToZero{Policy: "on", CooldownTime: 1500}},
		{"with unit", "scale-to-zero:\n  policy: \"on\"\n  cooldown-time: 2s\n", cmd.InstanceScaleToZero{Policy: "on", CooldownTime: 2000}},
		{"bare number", "scale-to-zero:\n  policy: \"on\"\n  cooldown-time: 500\n", cmd.InstanceScaleToZero{Policy: "on", CooldownTime: 500}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var shown []byte
			out, err := patch.Create(t.Context(), cmd.Instance{}, fields, pending,
				func(_ context.Context, data []byte) ([]byte, error) {
					shown = data
					if tt.edited == "" {
						return data, nil
					}
					return []byte("metro: fra\nname: my-instance\nimage: nginx\n" + tt.edited), nil
				})
			require.NoError(t, err)
			assert.Contains(t, string(shown), "  cooldown-time: 1.5s\n")

			for path, f := range model.IterFields(out) {
				if path.String() == "scale-to-zero" {
					assert.Equal(t, tt.want, f.Create.Set)
					return
				}
			}
			t.Fatal("scale-to-zero not set")
		})
	}
}

func TestInstanceMemoryUnit(t *testing.T) {
	t.Parallel()

	var m cmd.InstanceMemory
	require.NoError(t, json.Unmarshal([]byte(`536870912`), &m))
	assert.Equal(t, cmd.InstanceMemory{Current: 512}, m)

	text, err := m.MarshalText()
	require.NoError(t, err)
	assert.Equal(t, "512MiB", string(text))
	assert.Equal(t, "bytes", m.Unit())
}
