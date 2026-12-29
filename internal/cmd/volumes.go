// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/alecthomas/kong"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/cloud/sdk/platform/volimport"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"
	"unikraft.com/x/ptr"

	"unikraft.com/cli/internal/mirror"
	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/jason"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	"unikraft.com/cli/pkg/model/patch"
	"unikraft.com/cli/pkg/model/value"
	xstdio "unikraft.com/x/stdio"
)

type VolumesCmd struct {
	cmd.ModelCmd[Volume]
	cmd.GettableModelCmd[Volume]
	cmd.WaitableModelCmd[Volume]
	cmd.ListableModelCmd[Volume]
	cmd.BulkDeletableModelCmd[Volume]

	Create   cmd.ModelCreateCmd[Volume] `cmd:"" help:"Create a volume."`
	Edit     cmd.ModelEditCmd[Volume]   `cmd:"" help:"Edit a volume."`
	Template VolumeTemplatesCmd         `cmd:"" group:"cmd-templates" help:"Manage volume templates." aliases:"templates" set:"name=volume-template" set:"names=volume-templates"`

	Clone  VolumesCloneCmd `cmd:"" help:"Clone a volume."`
	Attach VolumeAttachCmd `cmd:"" help:"Attach a volume to an instance."`
	Detach VolumeDetachCmd `cmd:"" help:"Detach a volume from an instance."`
	Import VolumeImportCmd `cmd:"" help:"Import data into a volume."`
}

type VolumesCloneCmd struct {
	Source string `arg:"" completion-predictor:"resource-key-volume" help:"Name or UUID of the volume to clone."`

	Name string   `group:"flag-clone" short:"n" help:"New volume name." placeholder:"name"`
	Tag  []string `group:"flag-clone" sep:"none" help:"Volume tag." placeholder:"tag" example:"env-prod"`

	cmd.SetArgs

	cmd.FormatOpts
}

func (VolumesCloneCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Clone a volume with a new name",
			Commands: []string{
				// "unikraft volume clone demo-volume --set name=demo-volume-clone",
				"unikraft volume clone demo-volume --name demo-volume-clone",
			},
		},
	}
}

func cloneSetValue[T any](spec patch.PatchSpec, key string) (T, error) {
	var v T
	if items, ok := spec.SetItems[key]; ok {
		if _, ok := spec.Set[key]; ok {
			return v, fmt.Errorf("failed to unpack set value for %s: cannot mix <name>=<value> with items", key)
		}
		if err := jason.UnmarshalItems(items, &v); err != nil {
			return v, fmt.Errorf("failed to unpack set value for %s: %w", key, err)
		}
		return v, nil
	}
	return value.Parse[T](spec.Set[key])
}

func (c *VolumesCloneCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	spec := patch.PatchSpec{
		Set: make(map[string][]string),
	}
	if err := c.Apply(&spec); err != nil {
		return err
	}
	req := platform.CloneVolumesRequestItem{}
	if c.Name != "" {
		req.VolName = new(c.Name)
	}
	req.Tags = c.Tag
	var unknownFields []string
	for key := range spec.Keys() {
		switch key {
		case "name":
			name, err := cloneSetValue[string](spec, key)
			if err != nil {
				return err
			}
			if name != "" {
				req.VolName = new(name)
			}
		case "tags":
			tags, err := cloneSetValue[[]string](spec, key)
			if err != nil {
				return err
			}
			req.Tags = tags
		default:
			unknownFields = append(unknownFields, key)
		}
	}
	if len(unknownFields) > 0 {
		slices.Sort(unknownFields)
		return fmt.Errorf("unknown fields: %v", unknownFields)
	}

	gettable := partition.WrapGettable(Volume{})
	resources, err := gettable.Get(ctx, []string{c.Source})
	if err != nil {
		return err
	}
	if len(resources) == 0 {
		return fmt.Errorf("volume not found: %s", c.Source)
	}
	if len(resources) > 1 {
		var keys []string
		for _, res := range resources {
			keys = append(keys, res.Key().String())
		}
		return fmt.Errorf("ambiguous volume: %s (found %v)", c.Source, keys)
	}

	volume, ok := resources[0].(Volume)
	if !ok {
		return fmt.Errorf("unexpected resource type %T", resources[0])
	}
	if volume.UUID == "" {
		return fmt.Errorf("volume %q is missing a UUID", volume.Name)
	}
	if volume.Metro == "" {
		return fmt.Errorf("volume %q has no metro information", volume.Name)
	}

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	req.Uuid = ptr.NilIfZero(volume.key.UUID)
	if req.Uuid == nil {
		req.Name = ptr.NilIfZero(volume.key.Name)
	}
	keys, opErr := group.CollectMetro(ctx, g, string(volume.Metro), func(ctx context.Context, client multimetro.MetroClient) (multimetro.Keys, error) {
		log.G(ctx).Trace().Msg("cloning volume")
		resp, err := client.CloneVolumes(ctx, []platform.CloneVolumesRequestItem{req})
		if err != nil {
			return nil, err
		}
		if resp == nil || resp.Data == nil || len(resp.Data.Volumes) == 0 {
			return nil, fmt.Errorf("no volumes cloned")
		}
		created := make(multimetro.Keys, 0, len(resp.Data.Volumes))
		for _, vol := range resp.Data.Volumes {
			created = append(created, multimetro.Key{
				Metro: client.Metro.Name,
				UUID:  vol.Uuid,
				Name:  vol.Name,
			})
		}
		return created, nil
	})
	if opErr != nil && len(keys) == 0 {
		return opErr
	}

	results, getErr := Volume{}.Get(ctx, keys.Strings())
	if getErr != nil && len(results) == 0 {
		return errors.Join(opErr, getErr)
	}
	if partition != nil {
		for _, res := range results {
			if err := partition.Add(ctx, res); err != nil {
				return err
			}
		}
	}

	printErr := c.Output.
		WithDefault(cmd.PrinterTypeKeyValue).
		Print(ctx, stdio.Stdout, c.Field, Volume{}, results...)
	if printErr != nil {
		return errors.Join(opErr, getErr, printErr)
	}
	return errors.Join(opErr, getErr)
}

type Volume struct {
	Metro LinkName[Metro] `field:"metro,short" create:"set,required" flag:"metro" help:"Metro to create in. Defaults to the profile's default metro." placeholder:"metro" example:"fra,sfo"`
	Name  string          `mirror:"volume.name" field:",short" create:"set" flag:"name" short:"n" help:"Volume name, unique per metro among volumes and volume templates. Generated when omitted." placeholder:"name"`
	UUID  string          `mirror:"volume.uuid" field:",long" help:"Unique identifier assigned at creation."`
	Node  string          `mirror:"volume.node" field:",long" create:"set" flag:"node" help:"Node to place the volume on." placeholder:"node"`

	Tags []string `mirror:"volume.tags" field:",long" create:"set" edit:"set,add,del" flag:"tag" sep:"none" help:"Tags for grouping and filtering: up to 16, each 1 to 256 characters of letters, digits and -+_.:=. Not visible to the guest." placeholder:"tag" example:"env-prod"`

	State       types.VolumeState                     `mirror:"volume.state" field:",short" help:"Lifecycle state: uninitialized (not yet formatted), initializing (being formatted or cloned), available (not attached), idle (attached, not mounted), mounted (mounted by a running or standby instance), busy (mount, unmount, check, quota change or delete in progress), error (an operation failed) or template."`
	Usage       types.MeterUsage[types.SizeMebibytes] `field:"usage,short" help:"Used space out of the volume size."`
	Free        *types.SizeMebibytes                  `mirror:"volume.free_mb" field:"free,short" help:"Free space."`
	Size        types.SizeMebibytes                   `mirror:"volume.size_mb" field:",short" create:"set" edit:"set" flag:"size" help:"Volume size, within the range the plan allows (see quotas.limits.volume on the metro). Only virtiofs volumes can be resized, and not below their current usage." placeholder:"size" example:"10GiB,100MiB"`
	Filesystem  string                                `mirror:"volume.filesystem" field:",long" create:"set" flag:"filesystem" help:"Filesystem for a new volume: ext4 (default) or virtiofs, depending on what the deployment offers." placeholder:"filesystem" example:"ext4,virtiofs"`
	QuotaPolicy string                                `mirror:"volume.quota_policy" field:"quota-policy,long" create:"set" edit:"set" flag:"quota-policy" help:"How the volume counts against your quota. On edit the volume must not be mounted.\n  static: reserve the full size (default)\n  dynamic: count only used space and allow overcommit, not for ext4 volumes" placeholder:"quota-policy" example:"static,dynamic"`
	Persistent  bool                                  `mirror:"volume.persistent" field:",long" help:"False when the volume belongs to an instance, created inline or cloned with it, in which case it is deleted with that instance. Setting delete-lock makes it persistent."`
	AccessMode  *types.AccessMode                     `mirror:"volume.access_mode" field:",long" create:"set" flag:"access-mode" help:"How instances can mount the volume.\n  rwo: one read-write mount or many read-only mounts (default)\n  rox: read-only mounts only\n  rwx: many read-write mounts, virtiofs only, with guest caching off" placeholder:"access-mode" example:"rwo,rox,rwx"`
	HostPath    *string                               `mirror:"volume.host_path" field:"host-path,long" help:"Host path backing a managed volume, shown only with the right permissions."`
	Template    string                                `field:"template,invisible,valueless" create:"set" flag:"template" help:"Clone a volume template, by name or UUID, instead of creating an empty volume." placeholder:"name"`

	Timestamps struct {
		Created types.RelativeTime `mirror:"volume.created_at" field:",short" help:"Creation time."`
	} `help:"Lifecycle timestamps."`

	AttachedTo []struct {
		Link[Instance]
	} `mirror:"volume.attached_to" help:"Instances the volume is configured on."`

	MountedBy []struct {
		Link[Instance]
		ReadOnly bool `mirror:"readonly" field:",long" help:"Whether the instance mounts the volume read-only."`
	} `mirror:"volume.mounted_by" help:"Instances currently mounting the volume, with their read-only flag."`

	Volume platform.Volume `field:"-" json:"volume"`

	key multimetro.Key

	DeleteLock bool `mirror:"volume.delete_lock" field:"delete-lock,long" edit:"set" flag:"delete-lock" help:"Prevent deletion until the lock is removed."`
}

func (Volume) Type() model.Type {
	return model.Type{
		Name:  "volume",
		Names: "volumes",
	}
}

func (i Volume) Key() model.Key {
	return i.key
}

func (i Volume) Raw() any {
	return i.Volume
}

func (i Volume) Fields(ctx context.Context) ([]model.Field, error) {
	i.Metro = LinkName[Metro](defaultMetro(ctx, string(i.Metro)))
	result, err := model.FieldsFromStruct(i)
	if err != nil {
		return nil, err
	}
	profile, _ := config.G(ctx).CurrentProfile()
	result = linkToConsole(ctx, result, profile, "volumes", string(i.Metro), i.Name)
	return result, nil
}

func (Volume) List(ctx context.Context) ([]model.Model, error) {
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	return group.CollectAllSlices(ctx, g, func(ctx context.Context, c multimetro.MetroClient) ([]model.Model, error) {
		log.G(ctx).Trace().Msg("listing volumes")
		resp, err := c.GetVolumes(ctx, nil, platform.GetVolumesOpts{Details: new(true)})
		if err != nil {
			return nil, err
		}
		if resp == nil || resp.Data == nil {
			return nil, nil
		}
		var results []model.Model
		var errs []error
		for _, volume := range resp.Data.Volumes {
			result, err := Volume{}.load(nil, volume, &c.Metro)
			if err != nil {
				errs = append(errs, err)
			}
			results = append(results, result)
		}
		return results, errors.Join(errs...)
	})
}

func (Volume) Get(ctx context.Context, keys []string) ([]model.Model, error) {
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}

	return group.CollectRefsSlices(ctx, g, multimetro.ParseKeys(keys).Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) ([]model.Model, group.Refs, error) {
		log.G(ctx).Trace().Msg("getting volumes")
		resp, err := c.GetVolumes(ctx, refs.NameOrUUIDs(), platform.GetVolumesOpts{Details: new(true)})
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, nil, err
		}
		var found []group.Ref
		var results []model.Model
		var errs []error
		if resp == nil || resp.Data == nil {
			return nil, nil, nil
		}
		for _, volume := range resp.Data.Volumes {
			if volume.Status == nil || *volume.Status != platform.ResponseStatusSuccess {
				continue
			}

			matchedRef := matchRef(refs, volume.Name, volume.Uuid)
			result, err := Volume{}.load(matchedRef, volume, &c.Metro)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if matchedRef != nil {
				found = append(found, *matchedRef)
			} else {
				found = append(found, group.Ref{Metro: c.Metro.Name, Name: result.Name, UUID: result.UUID})
			}
			results = append(results, result)
		}
		return results, found, errors.Join(errs...)
	})
}

func (Volume) load(ref *group.Ref, volume platform.Volume, metro *config.Metro) (Volume, error) {
	if ref == nil {
		ref = &group.Ref{
			Metro: metro.Name,
			Name:  volume.Name,
			UUID:  volume.Uuid,
		}
	} else {
		ref.Metro = cmp.Or(ref.Metro, metro.Name)
		ref.Name = cmp.Or(ref.Name, volume.Name)
		ref.UUID = cmp.Or(ref.UUID, volume.Uuid)
	}

	result := Volume{
		Volume: volume,
		Metro:  LinkName[Metro](metro.Name),
		key:    multimetro.Key(*ref),
	}
	err := mirror.Mirror(result, &result)
	if err != nil {
		return Volume{}, fmt.Errorf("could not mirror volume data: %w", err)
	}

	if result.Size > 0 && result.Free != nil {
		result.Usage = types.MeterUsage[types.SizeMebibytes]{
			Used:  result.Size - *result.Free,
			Total: result.Size,
		}
	}

	return result, nil
}

func (Volume) Delete(ctx context.Context, keys []string) error {
	parsedKeys := multimetro.ParseKeys(keys)

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	return group.DoRefs(ctx, g, parsedKeys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
		log.G(ctx).Trace().Msg("deleting volumes")
		resp, err := c.DeleteVolumes(ctx, refs.NameOrUUIDs())
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, err
		}
		var deleted []group.Ref
		if resp == nil || resp.Data == nil {
			return nil, nil
		}
		for _, volume := range resp.Data.Volumes {
			if volume.Status != platform.ResponseStatusSuccess {
				continue
			}
			deleted = append(deleted, group.Ref{
				Metro: c.Metro.Name,
				Name:  volume.Name,
				UUID:  volume.Uuid,
			})
		}
		return deleted, nil
	})
}

func (Volume) Create(ctx context.Context, fields []model.Field) ([]model.Model, error) {
	var req platform.CreateVolumeRequest
	var metro string
	for key, field := range model.IterFields(fields) {
		if field.Create.Set != nil {
			switch key.String() {
			case "name":
				name := field.Create.Set.(string)
				req.Name = &name
			case "node":
				req.Node = new(field.Create.Set.(string))
			case "metro":
				metro = string(field.Create.Set.(LinkName[Metro]))
			case "tags":
				req.Tags = field.Create.Set.([]string)
			case "size":
				size := field.Create.Set.(types.SizeMebibytes)
				sizeMb := uint64(size)
				req.SizeMb = &sizeMb
			case "filesystem":
				filesystem := field.Create.Set.(string)
				req.Filesystem = &filesystem
			case "quota-policy":
				quotaPolicy := field.Create.Set.(string)
				req.QuotaPolicy = new(platform.VolumeQuotaPolicy(quotaPolicy))
			case "access-mode":
				accessMode := field.Create.Set.(*types.AccessMode)
				if accessMode != nil {
					req.AccessMode = new(platform.VolumeAccessMode(*accessMode))
				}
			case "template":
				template := field.Create.Set.(string)
				key := multimetro.ParseKey(template)
				if key.Metro != "" && metro != "" && key.Metro != metro {
					return nil, fmt.Errorf("metro mismatch between template (%q) and volume (%q)", key.Metro, metro)
				}
				req.Template = new(key.Ref().NameOrUUID())
			}
		}
	}

	if req.SizeMb == nil && req.Template == nil {
		return nil, fmt.Errorf("either --size or --template must be specified")
	}

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := group.CollectMetro(ctx, g, metro, func(ctx context.Context, c multimetro.MetroClient) (multimetro.Keys, error) {
		log.G(ctx).Trace().Msg("creating volume")
		resp, err := c.CreateVolume(ctx, req)
		if err != nil {
			return nil, err
		}
		if resp == nil || resp.Data == nil || len(resp.Data.Volumes) == 0 {
			return nil, fmt.Errorf("no volumes created")
		}
		created := make(multimetro.Keys, 0, len(resp.Data.Volumes))
		for _, volume := range resp.Data.Volumes {
			key := multimetro.Key{
				Metro: c.Metro.Name,
				UUID:  volume.Uuid,
				Name:  volume.Name,
			}
			created = append(created, key)
		}
		return created, nil
	})
	if err != nil {
		return nil, err
	}
	results, err := Volume{}.Get(ctx, keys.Strings())
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (Volume) Edit(ctx context.Context, key string, fields []model.Field) error {
	parsedKeys := multimetro.ParseKeys([]string{key})
	patches, err := patchRequests(fields, volumePatchSpec)
	if err != nil {
		return err
	}

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	return group.DoRefs(ctx, g, parsedKeys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
		reqs := make([]platform.UpdateVolumesRequestItem, 0, len(refs)*len(patches))
		for _, ref := range refs {
			for _, patch := range patches {
				req := platform.UpdateVolumesRequestItem{
					Op:    new(platform.MutableVolumeOperation(patch.Op)),
					Prop:  patch.Prop,
					Value: new(patch.Value),
				}
				if ref.UUID != "" {
					req.Uuid = &ref.UUID
				} else {
					req.Name = &ref.Name
				}
				reqs = append(reqs, req)
			}
		}
		log.G(ctx).Trace().Msg("updating volume")
		_, err := c.UpdateVolumes(ctx, reqs)
		if err != nil {
			if platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
				return nil, nil
			}
			return nil, err
		}
		return refs, nil
	})
}

func (Volume) Examples() map[cmd.CmdType][]kingkong.Example {
	return map[cmd.CmdType][]kingkong.Example{
		cmd.CmdTypeGet: {
			{
				Description: "Inspect a volume by name or UUID",
				Commands:    []string{"unikraft volume get demo-volume"},
			},
		},
		cmd.CmdTypeList: {
			{
				Description: "List all volumes",
				Commands:    []string{"unikraft volume list"},
			},
		},
		cmd.CmdTypeCreate: {
			{
				Description: "Create a new volume",
				Commands: []string{
					// `unikraft volume create \
					//   --set name=demo-volume \
					//   --set size=10 \
					//   --set metro=fra`,
					`unikraft volume create \
	  --name demo-volume \
	  --size 10 \
	  --metro fra`,
				},
			},
		},
		cmd.CmdTypeEdit: {
			{
				Description: "Resize a volume",
				Commands: []string{
					// "unikraft volume edit demo-volume --set size=20",
					"unikraft volume edit demo-volume --size 20",
				},
			},
		},
		cmd.CmdTypeDelete: {
			{
				Description: "Delete a volume by name or UUID",
				Commands:    []string{"unikraft volume delete demo-volume"},
			},
		},
	}
}

func volumePatchSpec(path string, _ patchOp, value any) (platform.MutableVolumeProperty, any, error) {
	var zero platform.MutableVolumeProperty
	switch path {
	case "tags":
		return platform.MutableVolumePropertyTags, value.([]string), nil
	case "size":
		return platform.MutableVolumePropertySizeMb, int64(value.(types.SizeMebibytes)), nil
	case "quota-policy":
		return platform.MutableVolumePropertyQuotaPolicy, value.(string), nil
	case "delete-lock":
		return platform.MutableVolumePropertyDeleteLock, value.(bool), nil
	default:
		return zero, nil, nil
	}
}

// VolumeAttachCmd attaches an existing volume to an instance.
type VolumeAttachCmd struct {
	Volume   string `arg:"" completion-predictor:"resource-key-volume" help:"Name or UUID of the volume to attach."`
	To       string `required:"" completion-predictor:"resource-key-instance" help:"Name or UUID of the instance to attach to." placeholder:"instance"`
	At       string `required:"" help:"Absolute mount path inside the instance." placeholder:"path" example:"/data,/mnt"`
	Readonly bool   `help:"Mount volume as read-only."`

	cmd.FormatOpts
}

func (VolumeAttachCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Attach a volume to a stopped instance",
			Commands:    []string{"unikraft volume attach my-volume --to my-instance --at /data"},
		},
		{
			Description: "Attach a volume read-only",
			Commands:    []string{"unikraft volume attach my-volume --to my-instance --at /data --readonly"},
		},
	}
}

func (c *VolumeAttachCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	vol := &InstanceVolume{At: c.At, Readonly: c.Readonly}
	link, err := ParseLink[Volume]([]byte(c.Volume))
	if err != nil {
		return err
	}
	vol.Link = link
	volStr, err := vol.MarshalText()
	if err != nil {
		return err
	}
	editCmd := &cmd.ModelEditCmd[Instance]{
		Target:     c.To,
		Add:        []map[string]string{{"volumes": string(volStr)}},
		FormatOpts: c.FormatOpts,
	}
	return editCmd.Run(ctx, stdio, partition)
}

// VolumeDetachCmd detaches a volume from an instance.
type VolumeDetachCmd struct {
	Volume string `arg:"" completion-predictor:"resource-key-volume" help:"Name or UUID of the volume to detach."`
	From   string `required:"" completion-predictor:"resource-key-instance" help:"Name or UUID of the instance to detach from." placeholder:"instance"`

	cmd.FormatOpts
}

func (VolumeDetachCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Detach a volume from an instance",
			Commands:    []string{"unikraft volume detach my-volume --from my-instance"},
		},
	}
}

func (c *VolumeDetachCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	editCmd := &cmd.ModelEditCmd[Instance]{
		Target:     c.From,
		Del:        []map[string]string{{"volumes": c.Volume}},
		FormatOpts: c.FormatOpts,
	}
	return editCmd.Run(ctx, stdio, partition)
}

var volumeImportKongVars = kong.Vars{
	"volimport_image": volimport.DefaultImage,
	"volimport_port":  strconv.Itoa(volimport.DefaultPort),
}

// VolumeImportCmd imports data from a local source into a volume by
// temporarily spinning up a volimport instance, streaming a CPIO archive
// over TLS, and cleaning up the instance afterwards.
type VolumeImportCmd struct {
	Volume string `arg:"" completion-predictor:"resource-key-volume" help:"Name or UUID of the volume to import into." create:"set,required"`
	Source string `short:"s" help:"Data source: local directory, CPIO archive, or Dockerfile." placeholder:"path" create:"set,required"`
	Force  bool   `short:"f" help:"Force import even if the data might exceed volume capacity."`
	Port   int    `short:"p" default:"${volimport_port}" help:"Port to connect to the volume import service on." placeholder:"port" hidden:"true"`
	Image  string `default:"${volimport_image}" help:"Volume import image to use." placeholder:"image" hidden:"true"`
}

func (VolumeImportCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Import the current directory into a volume",
			Commands:    []string{"unikraft volume import my-volume --source ."},
		},
		{
			Description: "Import a local directory into a volume",
			Commands:    []string{"unikraft volume import my-volume --source ./data"},
		},
		{
			Description: "Import a CPIO archive into a volume",
			Commands:    []string{"unikraft volume import my-volume --source rootfs.cpio"},
		},
		{
			Description: "Import a Dockerfile context into a volume",
			Commands:    []string{"unikraft volume import my-volume --source ./Dockerfile"},
		},
	}
}
