// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/cloud/sdk/platform/timeouts"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"
	"unikraft.com/x/ptr"

	"unikraft.com/cli/internal/mirror"
	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	xstdio "unikraft.com/x/stdio"
)

type InstanceTemplatesCmd struct {
	cmd.ModelCmd[InstanceTemplate]
	cmd.GettableModelCmd[InstanceTemplate]
	cmd.ListableModelCmd[InstanceTemplate]
	cmd.BulkDeletableModelCmd[InstanceTemplate]

	Create  cmd.ModelCreateCmd[InstanceTemplate] `cmd:"" help:"Create an instance template."`
	Edit    cmd.ModelEditCmd[InstanceTemplate]   `cmd:"" help:"Edit an instance template."`
	History InstanceTemplateHistoryCmd           `cmd:"" help:"Show the lineage of an instance template."`
}

type InstanceTemplate struct {
	Metro LinkName[Metro] `json:"metro" field:"metro,short" help:"Metro the template is in."`
	Name  string          `mirror:"instance.name" field:",short,hyperlink" help:"Template name, unique per metro."`
	UUID  string          `mirror:"instance.uuid" field:",long" help:"Unique identifier assigned at creation."`
	Node  string          `mirror:"instance.node" field:",long" help:"Node the template is on."`

	Tags        []string          `mirror:"instance.tags" field:",long" edit:"set,add,del" flag:"tag" sep:"none" help:"Tags for grouping and filtering: up to 16, each 1 to 256 characters of letters, digits and -+_.:=. Not visible to the guest." placeholder:"tag" example:"env-dev"`
	Annotations map[string]string `mirror:"instance.annotations" field:",long" help:"Key-value metadata: up to 256 entries with Kubernetes-style [prefix/]name keys. Unlike tags, annotations reach the guest in its start data."`
	DeleteLock  bool              `mirror:"instance.delete_lock" field:"delete-lock,long" edit:"set" flag:"delete-lock" help:"Prevent deletion until the lock is removed. Also pauses autokill."`

	Autokill Autokill `field:",embed" mirror:"instance.template_autokill" create:"set" edit:"set" flag:"autokill" help:"Autokill options.\n  time: time since the template was last cloned before it is deleted, such as 24h, 0 disables" placeholder:"<key>=<value>" example:"time=24h"`

	State        types.InstanceState    `mirror:"instance.state" field:",short" help:"Lifecycle state: stopped, starting, running, draining (finishing requests before a stop), stopping, standby (scaled to zero, woken by traffic), template, checkpoint or deleted."`
	Image        types.ImageRef         `mirror:"instance.image" field:",short" edit:"set" flag:"image" help:"Image of the template, as an OCI reference or a full registry URL." placeholder:"<name>:<tag>" example:"nginx:latest,my-app:v1.2.3"`
	PullPolicy   *platform.PullPolicy   `mirror:"-" field:"pull-policy,invisible,valueless" edit:"set" flag:"pull-policy" help:"When to pull the image relative to the node's cache: always, if_not_present or never. Needs image in the same edit. Each image edit replaces the pull policy and headers, so set both again." placeholder:"policy" example:"always,if_not_present,never"`
	ImageHeaders map[string]string      `mirror:"-" field:"image-headers,invisible,valueless" edit:"set" flag:"image-header" sep:"none" mapsep:"none" help:"HTTP header sent when fetching the image, as KEY=value, up to 16. Needs image in the same edit. Each image edit replaces the pull policy and headers, so set both again." placeholder:"<key>=<value>" example:"Authorization=Bearer <token>"`
	Type_        *platform.InstanceType `mirror:"instance.type" field:"type,long" help:"Virtual machine type.\n  micro: Firecracker microVM (default)\n  full: QEMU virtual machine with GPU support, needs a plan with full VM support and has no branching, checkpoints, vertical scaling, annotations or virtiofs volumes"`

	Runtime struct {
		Entrypoint InstanceArgs      `mirror:"instance.entrypoint" field:",long" help:"Entrypoint of the instance, which replaces the Entrypoint of the image."`
		Args       InstanceArgs      `mirror:"instance.args" field:",short" help:"Command-line arguments passed to the instance at start. They replace the Cmd of the image."`
		Workdir    string            `mirror:"instance.workdir" field:",long" help:"Working directory of the instance, which replaces the WorkingDir of the image."`
		Env        map[string]string `mirror:"instance.env" field:",long" help:"Environment variable as KEY=value."`
	} `help:"Runtime configuration passed to the instance."`

	Resources struct {
		Memory types.SizeMebibytes `mirror:"instance.memory_mb" field:",short" help:"Memory for the instance."`
		VCPUs  int                 `mirror:"instance.vcpus" field:"vcpus,short" help:"Number of vCPUs."`
	} `help:"Compute resources of the instance."`

	Volumes []InstanceTemplateVolume `mirror:"instance.volumes" field:",embed" help:"Volumes attached to the instance."`

	Snapshot struct {
		UUID string `mirror:"instance.snapshot.uuid" field:",long" help:"Unique identifier of the snapshot."`
	} `help:"Snapshot holding the memory state."`

	Timestamps struct {
		Created types.RelativeTime `mirror:"instance.created_at" field:",short" help:"Creation time."`
	} `help:"Lifecycle timestamps."`

	Timing struct {
		BootTime     *types.DurationUS `mirror:"instance.boot_time_us" field:",long" help:"Time the guest took to boot on the last start."`
		NetTime      *types.DurationUS `mirror:"instance.net_time_us" help:"Time from start until the application listened on a non-localhost port."`
		TemplateTime *types.DurationUS `mirror:"instance.template_time_us" field:",long" help:"Time the instance took to reach the template state after the template was requested."`
	} `help:"Start-up and template time measurements."`

	ScaleToZero InstanceScaleToZero `field:",embed" mirror:"instance.scale_to_zero" help:"Scale-to-zero options. Traffic through a service or to the private IP wakes the instance.\n  policy: on | idle (also while open TCP connections are idle, needs stateful=true) | off\n  cooldown-time: ms of inactivity before scaling to zero\n  notify-time: ms the instance is warned beforehand, 0 disables and the value must be below cooldown-time\n  stateful: true keeps RAM in a snapshot and resumes from it, false restarts from scratch"`

	Restart struct {
		Policy string `mirror:"instance.restart_policy" help:"Restart policy. Restarts back off from immediate up to 5m. Cannot be combined with the delete-on-stop feature.\n  never: never restart (default)\n  always: restart whenever the instance exits or crashes\n  on-failure: restart only after a crash or a non-zero exit code"`
	} `help:"Restart policy."`

	InstanceRef string `field:"instance,invisible,valueless" create:"set,required" flag-arg:"instance" completion-predictor:"resource-key-instance" help:"Instance to turn into a template, by name or UUID. A running instance is suspended into a snapshot first and becomes the template itself."`

	Instance platform.Instance `field:"-" json:"instance"`
	Profile  *config.Profile   `field:"-" json:"profile"`

	key multimetro.Key
}

func (InstanceTemplate) Type() model.Type {
	return model.Type{
		Name:  "instance-template",
		Names: "instance-templates",
	}
}

func (i InstanceTemplate) Key() model.Key {
	return i.key
}

func (i InstanceTemplate) Raw() any {
	return i.Instance
}

func (i InstanceTemplate) Fields(ctx context.Context) ([]model.Field, error) {
	return fieldsOf(ctx, i)
}

func (InstanceTemplate) List(ctx context.Context) ([]model.Model, error) {
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return nil, err
	}
	return group.CollectAllSlices(ctx, g, func(ctx context.Context, c multimetro.MetroClient) ([]model.Model, error) {
		log.G(ctx).Trace().Msg("listing instance templates")
		resp, err := c.GetTemplateInstances(ctx, nil, platform.GetTemplateInstancesOpts{Details: new(true)})
		if err != nil {
			return nil, err
		}
		var results []model.Model
		var errs []error
		if resp == nil || resp.Data == nil {
			return nil, nil
		}
		for _, instance := range resp.Data.Instances {
			result, err := InstanceTemplate{}.load(nil, instance, &c.Metro, profile)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			results = append(results, result)
		}
		return results, errors.Join(errs...)
	})
}

func (InstanceTemplate) Get(ctx context.Context, keys []string) ([]model.Model, error) {
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return nil, err
	}
	return group.CollectRefsSlices(ctx, g, multimetro.ParseKeys(keys).Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) ([]model.Model, group.Refs, error) {
		log.G(ctx).Trace().Msg("getting instance templates")
		resp, err := c.GetTemplateInstances(ctx, refs.NameOrUUIDs(), platform.GetTemplateInstancesOpts{Details: new(true)})
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, nil, err
		}
		var found []group.Ref
		var results []model.Model
		var errs []error
		if resp == nil || resp.Data == nil {
			return nil, nil, nil
		}
		for _, instance := range resp.Data.Instances {
			if instance.Status == nil || *instance.Status != platform.ResponseStatusSuccess {
				continue
			}
			matchedRef := matchRef(refs, instance.Name, instance.Uuid)
			result, err := InstanceTemplate{}.load(matchedRef, instance, &c.Metro, profile)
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

func (InstanceTemplate) load(ref *group.Ref, instance platform.Instance, metro *config.Metro, profile *config.Profile) (InstanceTemplate, error) {
	if ref == nil {
		ref = &group.Ref{
			Metro: metro.Name,
			Name:  instance.Name,
			UUID:  instance.Uuid,
		}
	} else {
		ref.Metro = cmp.Or(ref.Metro, metro.Name)
		ref.Name = cmp.Or(ref.Name, instance.Name)
		ref.UUID = cmp.Or(ref.UUID, instance.Uuid)
	}

	result := InstanceTemplate{
		Instance: instance,
		Metro:    LinkName[Metro](metro.Name),
		Profile:  profile,
		key:      multimetro.Key(*ref),
	}
	err := mirror.Mirror(result, &result)
	if err != nil {
		return InstanceTemplate{}, fmt.Errorf("could not mirror instance template data: %w", err)
	}
	return result, nil
}

func (InstanceTemplate) Delete(ctx context.Context, keys []string) error {
	parsedKeys := multimetro.ParseKeys(keys)

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	return group.DoRefs(ctx, g, parsedKeys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
		log.G(ctx).Trace().Msg("deleting instance templates")
		templates, err := c.DeleteTemplateInstances(ctx, refs.NameOrUUIDs())
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, err
		}
		var deleted []group.Ref
		for _, template := range templates.Data.Instances {
			status := template.Status
			if status != "" && status != platform.ResponseStatusSuccess {
				continue
			}
			deleted = append(deleted, group.Ref{
				Metro: c.Metro.Name,
				Name:  template.Name,
				UUID:  template.Uuid,
			})
		}
		return deleted, nil
	})
}

func (InstanceTemplate) Edit(ctx context.Context, key string, fields []model.Field) error {
	parsedKeys := multimetro.ParseKeys([]string{key})
	patches, err := patchRequests(fields, instanceTemplatePatchSpec)
	if err != nil {
		return err
	}
	patches, err = setImageOptions(fields, platform.MutableTemplateInstancePropertyImage, patches)
	if err != nil {
		return err
	}

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	return group.DoRefs(ctx, g, parsedKeys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
		reqs := make([]platform.UpdateTemplateInstancesRequestItem, 0, len(refs)*len(patches))
		for _, ref := range refs {
			for _, patch := range patches {
				req := platform.UpdateTemplateInstancesRequestItem{
					Op:    platform.MutableTemplateInstanceOperation(patch.Op),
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
		log.G(ctx).Trace().Msg("updating instance template")
		_, err := c.UpdateTemplateInstances(ctx, reqs)
		if err != nil {
			if platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
				return nil, nil
			}
			return nil, err
		}
		return refs, nil
	})
}

func instanceTemplatePatchSpec(path string, op patchOp, value any) (platform.MutableTemplateInstanceProperty, any, error) {
	var zero platform.MutableTemplateInstanceProperty
	switch path {
	case "tags":
		return platform.MutableTemplateInstancePropertyTags, value.([]string), nil
	case "image":
		ref := value.(types.ImageRef)
		if ref.Reference().IsZero() {
			return zero, nil, fmt.Errorf("image cannot be empty")
		}
		return platform.MutableTemplateInstancePropertyImage, ref.String(), nil
	case "autokill":
		autokill := value.(Autokill)
		req := map[string]any{}
		if autokill.TimeMs > 0 {
			req["time_ms"] = uint64(autokill.TimeMs)
		}
		return platform.MutableTemplateInstancePropertyAutokill, req, nil
	case "delete-lock":
		if value == nil {
			return zero, nil, nil
		}
		switch v := value.(type) {
		case bool:
			return platform.MutableTemplateInstancePropertyDeleteLock, v, nil
		case *bool:
			return platform.MutableTemplateInstancePropertyDeleteLock, *v, nil
		}
		return zero, nil, nil
	default:
		return zero, nil, nil
	}
}

func (InstanceTemplate) Create(ctx context.Context, fields []model.Field) ([]model.Model, error) {
	var instance string
	var autokill Autokill
	for key, field := range model.IterFields(fields) {
		if field.Create == nil || field.Create.Set == nil {
			continue
		}
		switch key.String() {
		case "instance":
			instance = field.Create.Set.(string)
		case "autokill":
			autokill = field.Create.Set.(Autokill)
		}
	}
	if instance == "" {
		return nil, fmt.Errorf("no instance provided")
	}

	// First, get the instance to verify it exists and to fully resolve its key
	foundInstances, getErr := Instance{}.Get(ctx, []string{instance})
	if getErr != nil && len(foundInstances) == 0 {
		return nil, getErr
	}
	if len(foundInstances) == 0 {
		return nil, fmt.Errorf("no instance found")
	}

	inst := foundInstances[0].(Instance)
	if inst.key.Metro == "" {
		return nil, fmt.Errorf("instance key %q not fully resolved", inst.key.String())
	}
	ref := inst.key.Ref()
	refStr := cmp.Or(ref.Name, ref.UUID)

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}

	createdData := make(map[string]createdResource[platform.Instance])
	created, err := group.CollectMetro(ctx, g, inst.key.Metro, func(ctx context.Context, c multimetro.MetroClient) (multimetro.Keys, error) {
		var reqItem platform.CreateTemplateInstancesRequestItem
		if ref.Name != "" {
			reqItem.Name = new(ref.Name)
		} else {
			reqItem.Uuid = new(ref.UUID)
		}
		if autokill.TimeMs > 0 {
			t := uint64(autokill.TimeMs)
			reqItem.Autokill = &platform.ItemAutokill{TimeMs: &t}
		}
		log.G(ctx).Trace().Str("ref", refStr).Msg("creating instance template")
		reqItem.TimeoutS = new(int64(-1))
		resp, err := timeouts.TryWithFallback(
			ctx,
			[]platform.CreateTemplateInstancesRequestItem{reqItem},
			c.CreateTemplateInstances,
		)
		if _, err = timeouts.Tolerate(ctx, resp, err, "template create did not complete"); err != nil {
			return nil, fmt.Errorf("failed to create template for %s: %w", refStr, err)
		}
		if resp == nil || resp.Data == nil || len(resp.Data.Instances) == 0 {
			return nil, fmt.Errorf("no template created for %s", refStr)
		}
		var created multimetro.Keys
		var errs []error
		for _, tmpl := range resp.Data.Instances {
			name := cmp.Or(tmpl.Name, tmpl.Uuid)
			status := tmpl.Status
			failed := status != "" && status != platform.ResponseStatusSuccess
			// A UUID means the template exists
			if tmpl.Uuid == "" && failed {
				message := ptr.ZeroIfNil(tmpl.Message)
				if message == "" {
					message = "unknown error"
				}
				errs = append(errs, fmt.Errorf("template create failed for %s: %s", name, message))
				continue
			}
			if failed {
				log.G(ctx).Warn().
					Str("template", name).
					Str("state", string(tmpl.State)).
					Str("reason", ptr.ZeroIfNil(tmpl.Message)).
					Msg("template has not reached the template state yet")
			}
			key := multimetro.Key{
				Metro: c.Metro.Name,
				UUID:  tmpl.Uuid,
				Name:  tmpl.Name,
			}
			createdData[key.String()] = createdResource[platform.Instance]{
				data: platform.Instance{
					Uuid:  tmpl.Uuid,
					Name:  tmpl.Name,
					State: tmpl.State,
				},
				metro: c.Metro,
			}
			created = append(created, key)
		}
		return created, errors.Join(errs...)
	})
	if err != nil && len(created) == 0 {
		return nil, err
	}
	if len(created) == 0 {
		return nil, fmt.Errorf("no template created for %s", refStr)
	}

	var errs []error
	if err != nil {
		errs = append(errs, err)
	}

	results, err := InstanceTemplate{}.Get(ctx, created.Strings())
	if refs, ok := multimetro.NotFoundRefs(err); ok {
		recovered, missing := recoverCreated(ctx, refs, createdData, InstanceTemplate{}.load)
		results = append(results, recovered...)
		if len(missing) > 0 {
			errs = append(errs, multimetro.NotFound(group.ErrRefNotFound{Refs: missing}))
		}
	} else if err != nil {
		errs = append(errs, err)
	}
	return results, errors.Join(errs...)
}

func (InstanceTemplate) Examples() map[cmd.CmdType][]kingkong.Example {
	return map[cmd.CmdType][]kingkong.Example{
		cmd.CmdTypeGet: {
			{
				Description: "Inspect an instance template by name or UUID",
				Commands:    []string{"unikraft instance template get demo-template"},
			},
		},
		cmd.CmdTypeList: {
			{
				Description: "List instance templates across metros",
				Commands:    []string{"unikraft instance template list"},
			},
		},
		cmd.CmdTypeCreate: {
			{
				Description: "Convert an instance into a template",
				Commands:    []string{"unikraft instance template create demo-instance"},
			},
		},
		cmd.CmdTypeEdit: {
			{
				Description: "Update template tags",
				Commands: []string{
					"unikraft instance template edit demo-template --set tags=env-dev",
				},
			},
			{
				Description: "Change the template image and always pull it",
				Commands: []string{
					"unikraft instance template edit demo-template --image my-app:v2 --pull-policy always",
				},
			},
		},
		cmd.CmdTypeDelete: {
			{
				Description: "Delete an instance template",
				Commands:    []string{"unikraft instance template delete demo-template"},
			},
		},
	}
}

// InstanceTemplateHistoryCmd shows the lineage of an instance template.
type InstanceTemplateHistoryCmd struct {
	Targets []string `arg:"" name:"target" completion-predictor:"resource-key-instance-template" help:"Target templates to show the lineage of."`

	InstanceHistoryOpts
}

func (cmd InstanceTemplateHistoryCmd) Help() string {
	return "Show the whole lineage tree of an instance template: every instance, template and checkpoint in it." + lineageHelp
}

func (cmd InstanceTemplateHistoryCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Show the lineage of a template",
			Commands:    []string{"unikraft instance template history my-template"},
		},
		{
			Description: "Show the lineage with the UUID of each node",
			Commands:    []string{"unikraft instance template history my-template -f +uuid"},
		},
	}
}

func (c *InstanceTemplateHistoryCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	found, err := InstanceTemplate{}.Get(ctx, c.Targets)
	return runInstanceHistory(ctx, stdio, c.InstanceHistoryOpts, c.Targets, found, err)
}

func (InstanceTemplate) consolePath(k multimetro.Key) []string {
	return []string{"instances", "templates", k.Metro, k.Name}
}

func (i InstanceTemplate) Hyperlink(ctx context.Context) string {
	return consoleLink(ctx, i.Profile, i.consolePath(multimetro.Key{Metro: string(i.Metro), Name: i.Name})...)
}
