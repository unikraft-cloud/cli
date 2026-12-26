// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/MakeNowJust/heredoc"
	"github.com/go-json-experiment/json/jsontext"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/cloud/sdk/platform/stop"
	"unikraft.com/cloud/sdk/platform/timeouts"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"
	"unikraft.com/x/ptr"

	"unikraft.com/cli/internal/mirror"
	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/internal/types"
	wshell "unikraft.com/cli/internal/w/shell"
	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	"unikraft.com/cli/pkg/model/value"
	xstdio "unikraft.com/x/stdio"
)

type InstancesCmd struct {
	cmd.ModelCmd[Instance]
	cmd.GettableModelCmd[Instance]
	cmd.GraphableModelCmd[Instance]
	cmd.WaitableModelCmd[Instance]
	cmd.ListableModelCmd[Instance]
	cmd.BulkDeletableModelCmd[Instance]

	Create     InstanceCreateCmd          `cmd:"" aliases:"new" help:"Create an instance."`
	Run        InstanceRunCmd             `cmd:"" help:"Create an instance and optionally follow its logs."`
	Edit       cmd.ModelEditCmd[Instance] `cmd:"" help:"Edit an instance."`
	Template   InstanceTemplatesCmd       `cmd:"" group:"cmd-templates" help:"Manage instance templates." aliases:"templates" set:"name=instance-template" set:"names=instance-templates"`
	Checkpoint InstanceCheckpointsCmd     `cmd:"" group:"cmd-checkpoints" help:"Manage instance checkpoints." aliases:"checkpoints" set:"name=instance-checkpoint" set:"names=instance-checkpoints"`

	Logs    InstancesLogsCmd    `cmd:"" help:"Fetch and display instance logs."`
	Start   InstancesStartCmd   `cmd:"" help:"Start one or more instances."`
	Stop    InstancesStopCmd    `cmd:"" help:"Stop one or more instances."`
	Suspend InstancesSuspendCmd `cmd:"" help:"Suspend one or more instances."`
	Restart InstancesRestartCmd `cmd:"" help:"Restart one or more instances."`
	Tunnel  InstancesTunnelCmd  `cmd:"" aliases:"port-forward" help:"Forward a local port to an unexposed instance."`
	History InstanceHistoryCmd  `cmd:"" help:"Show the lineage of an instance."`

	Shell ShellSandboxInstanceCmd `cmd:"" aliases:"sh" help:"Open an interactive shell on a sandbox instance."`
	Exec  ExecSandboxInstanceCmd  `cmd:"" help:"Execute a command on a sandbox instance."`
	Copy  CopySandboxInstanceCmd  `cmd:"" aliases:"cp" help:"Copy a file to or from a sandbox instance."`
	Write WriteSandboxInstanceCmd `cmd:"" help:"Write a file to a sandbox instance."`
	Read  ReadSandboxInstanceCmd  `cmd:"" help:"Read a file from a sandbox instance."`
}

// InstanceCreateCmd extends the generic resource create command with flags
// that do not map onto a single schema field.
type InstanceCreateCmd struct {
	cmd.ModelCreateCmd[Instance]

	DeleteOnStop bool             `group:"flag-create" name:"rm" help:"Automatically delete the instance when it stops."`
	Rollout      *InstanceRollout `group:"flag-create" name:"rollout" type:"optional" help:"Replace every instance the rollout selects with a new one and delete the old ones. Requires --autostart.\n  type: rolling (default) | recreate\n  by: service (default) | tags\n  target: the new instance's service, or a subset of its tags, to select by (default: all of them)\n  batch: instances that a rolling rollout replaces at a time (default: 1)\n  healthy-after: time each new batch must keep running before the rollout goes on\n  drain-timeout: time an instance gets to finish its connections before the rollout stops it (default: 30s, 0 to not drain)" placeholder:"<key>=<value>" example:"type=recreate,batch=2\\,healthy-after=30s,by=tags\\,target=env-prod"`
}

func (c *InstanceCreateCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	_, err := c.RunModels(ctx, stdio, partition)
	return err
}

func (c *InstanceCreateCmd) RunModels(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) ([]model.Model, error) {
	if c.DeleteOnStop {
		c.Set = append(c.Set, map[string]string{"features": string(platform.InstanceFeatureDeleteOnStop)})
	}
	flags := c.GeneratedFlags()
	if flags.IsSet("service") {
		if flags.IsSet("service.services") {
			return nil, fmt.Errorf("--publish cannot be used with --service")
		}
		if flags.IsSet("service.domains") {
			return nil, fmt.Errorf("--domain cannot be used with --service")
		}
	}
	if c.Rollout != nil {
		if c.Save == "" {
			return c.runRollout(ctx, stdio, partition)
		}
		log.G(ctx).Info().Msg("--save only saves the fields, so --rollout has no effect")
	}
	return c.ModelCreateCmd.RunModels(ctx, stdio, partition)
}

type Instance struct {
	Metro LinkName[Metro] `field:"metro,short" create:"set,required" flag:"metro" help:"Metro to deploy in. Defaults to the profile's default metro." placeholder:"metro" example:"fra,sfo"`
	Name  string          `mirror:"instance.name" field:",short" create:"set" flag:"name" short:"n" help:"Instance name, unique per metro. Generated when omitted." placeholder:"name"`
	UUID  string          `mirror:"instance.uuid" field:",long" help:"Unique identifier assigned at creation."`
	Node  string          `mirror:"instance.node" field:",long" create:"set" flag:"node" help:"Node to place the instance on." placeholder:"node"`

	Tags        []string          `mirror:"instance.tags" field:",long" create:"set" edit:"set,add,del" flag:"tag" sep:"none" help:"Tags for grouping and filtering: up to 16, each 1 to 256 characters of letters, digits and -+_.:=. Not visible to the guest." placeholder:"tag" example:"env-prod"`
	Annotations map[string]string `mirror:"instance.annotations" field:",long" create:"set" edit:"set,add,del=keys" flag:"annotation" sep:"none" mapsep:"none" help:"Key-value metadata: up to 256 entries with Kubernetes-style [prefix/]name keys. Unlike tags, annotations reach the guest in its start data." placeholder:"<key>=<value>" example:"env=production,example.com/team=platform"`

	State types.InstanceState `mirror:"instance.state" field:",short" edit:"set" help:"Lifecycle state: stopped, starting, running, draining (finishing requests before a stop), stopping, standby (scaled to zero, woken by traffic), template, checkpoint or deleted. Setting stopped on edit stops a running instance." example:"stopped"`

	Image        types.ImageRef         `mirror:"instance.image" field:",short" create:"set" edit:"set" flag:"image" help:"Image to deploy, as an OCI reference or a full registry URL. On create, required unless template, branch or checkpoint is given, and cannot be combined with them." placeholder:"<name>:<tag>" example:"nginx:latest,my-app:v1.2.3"`
	PullPolicy   *platform.PullPolicy   `mirror:"-" field:"pull-policy,invisible,valueless" create:"set" edit:"set" flag:"pull-policy" help:"When to pull the image relative to the node's cache: always, if_not_present or never. Needs image in the same create or edit. Each image edit replaces the pull policy and headers, so set both again." placeholder:"policy" example:"always,if_not_present,never"`
	ImageHeaders map[string]string      `mirror:"-" field:"image-headers,invisible,valueless" create:"set" edit:"set" flag:"image-header" sep:"none" mapsep:"none" help:"HTTP header sent when fetching the image, as KEY=value, up to 16. Needs image in the same create or edit. Each image edit replaces the pull policy and headers, so set both again." placeholder:"<key>=<value>" example:"Authorization=Bearer <token>"`
	Type_        *platform.InstanceType `mirror:"instance.type" field:"type,long" create:"set" flag:"type" help:"Virtual machine type.\n  micro: Firecracker microVM (default)\n  full: QEMU virtual machine with GPU support, needs a plan with full VM support and has no branching, checkpoints, vertical scaling, annotations or virtiofs volumes" placeholder:"type" example:"micro,full"`

	Runtime struct {
		Entrypoint InstanceArgs      `mirror:"instance.entrypoint" field:",long" create:"set" edit:"set" flag:"entrypoint" help:"Entrypoint of the instance. It replaces the Entrypoint of the image and drops its Cmd, so that only args follow it. Give all its strings in one value, for example '/bin/sh -c'. [] gives an empty entrypoint." placeholder:"arg" example:"/app/server,[]"`
		Args       InstanceArgs      `mirror:"instance.args" field:",short" create:"set" edit:"set" flag:"args" help:"Command-line arguments passed to the instance at start. They replace the Cmd of the image. An empty value or [] uses the Cmd of the image." placeholder:"arg" example:"--port=8080"`
		Workdir    string            `mirror:"instance.workdir" field:",long" create:"set" edit:"set" flag:"workdir" help:"Working directory of the instance, as an absolute path. It replaces the WorkingDir of the image." placeholder:"path" example:"/app"`
		Env        map[string]string `mirror:"instance.env" field:",long" create:"set" edit:"set,add,del=keys" flag:"env" short:"e" type:"hostenv" help:"Environment variable as KEY=value. With -e, a KEY with no value takes it from the local environment." placeholder:"<key>[=<value>]" example:"DEBUG=true"`
	} `help:"Runtime configuration passed to the instance."`

	Resources struct {
		Memory InstanceMemory `field:",short,embed" create:"set" edit:"set" flag:"memory" short:"m" help:"Memory for the instance, within the range the plan allows (see quotas.limits.memory on the metro). Defaults to 128MiB on create. On create, MIN-MAX or MIN-SIZE-MAX also sets min-memory and max-memory, which turns on vertical scaling, and SIZE is the start allocation, which defaults to MIN. Leave out MIN or MAX, as in 256MiB-, for its default." placeholder:"size" example:"128MiB,1GiB,256MiB-1GiB,256MiB-512MiB-1GiB"`
		VCPUs  InstanceVCPUs  `field:"vcpus,short,embed" create:"set" edit:"set" flag:"vcpus" help:"Number of vCPUs, within the range the plan allows (see quotas.limits.vcpus on the metro). Defaults to 1 on create. On create, MIN-MAX or MIN-N-MAX also sets min-vcpus and max-vcpus, which turns on vertical scaling, and N is the start count, which defaults to MIN. Leave out MIN or MAX, as in 1-, for its default." placeholder:"n" example:"1,2,4,1-4,1-2-4"`
		GPUs   int            `field:"gpus,long" create:"set" flag:"gpus" help:"Number of GPUs to attach, 0 or 1. Requires type full and a plan with GPU support. The instance holds a GPU only while it runs, and gets one of the same model on each start. Cannot be combined with template, branch or checkpoint." placeholder:"n" example:"0,1"`
	} `help:"Compute resources of the instance."`

	Service *InstanceService  `mirror:"instance.service_group" field:",embed" create:"set" flag:"service" help:"Service group to join, by name or UUID. Leave unset and give service.services or service.domains to create a group owned by the instance. Without any service the instance is reachable only privately." placeholder:"name"`
	Volumes []*InstanceVolume `mirror:"instance.volumes" field:",embed" create:"set" edit:"add,del=strings" flag:"volume" short:"v" sep:"none" help:"Volume to attach as NAME:/MOUNT[:ro], where the mount path is absolute and outside /uk. On create, leave NAME empty and add :size=SIZE, as in :/data:size=1GiB, to make a new volume with a generated name." placeholder:"[<name>]:<path>[:<options>]" example:"my-vol:/data,cache:/tmp:ro,:/data:size=1GiB"`
	Roms    []*InstanceRom    `mirror:"instance.roms" field:",embed" create:"set" edit:"set,add,del=strings" flag:"rom" sep:"none" help:"Read-only ROM device from an image or a local directory. The name uses letters, digits, - and _, and appears as /dev/ukp_rom_NAME in the guest. Add pull-policy=always|if_not_present|never to control when the image is pulled. Add headers.KEY=value for each HTTP header sent when fetching the image; for a value with a comma, use headers={\"KEY\":\"a,b\"}." placeholder:"name=<name>,image=<ref>[,pull-policy=<policy>][,headers.<key>=<value>],at=<path>" example:"name=my-rom\\,image=myuser/my-rom:latest\\,at=/rom0,name=mydata\\,dir=./mydata\\,at=/rom"`
	Plugins []*InstancePlugin `mirror:"instance.plugins" field:",embed" create:"set" edit:"set,add,del=strings" flag:"plugin" sep:"none" help:"Plugin loaded from an image, with an optional JSON config passed to it on start. Up to 8 per instance. Add pull-policy=always|if_not_present|never to control when the image is pulled. Add headers.KEY=value for each HTTP header sent when fetching the image; for a value with a comma, use headers={\"KEY\":\"a,b\"}." placeholder:"name=<name>,image=<ref>[,pull-policy=<policy>][,headers.<key>=<value>][,config=<json>]" example:"name=sandbox\\,image=plugins/sandbox:latest,name=sandbox\\,image=plugins/sandbox:latest\\,config={\"persist_path\":\"/data\"}"`

	PrivateFQDN string             `mirror:"instance.private_fqdn" field:"private-fqdn,long" help:"Private hostname, reachable only from your other instances in the metro."`
	Networks    []*InstanceNetwork `mirror:"instance.network_interfaces" field:",embed" create:"set" flag:"network" sep:"none" help:"Network interface to attach, one per flag and up to 4. The first one is the primary interface. Needs the net_manager permission.\n  name: interface name, unique in the account. Set it on a relay, so that other instances can refer to it. While its clients run, the relay instance stops only with --force and cannot be deleted\n  relay.name: name of the interface, not of the instance, that gets all the traffic of this one. It must be a platform interface of another instance, with no relay of its own\n  relay.uuid: the same, by UUID\n  relay.dns: false sends DNS requests to the platform's DNS server instead of the relay (default true)\n  tap-name: host TAP device, to bring your own interface\n  ip: address in CIDR notation, needs tap-name\n  mac: unicast MAC address, needs tap-name\n  autoconfig: whether the platform configures the interface inside the guest" placeholder:"<key>=<value>" example:"name=my-relay,relay.name=my-relay,relay.name=my-relay\\,relay.dns=false,name=my-vpc\\,tap-name=tap0\\,ip=10.0.0.5/24"`
	Gpus        []InstanceGpu      `mirror:"instance.gpus" field:"gpus,embed" help:"GPUs attached to the instance, only for type full."`

	Timestamps struct {
		Created types.RelativeTime `mirror:"instance.created_at" field:",short" help:"Creation time."`
		Started types.RelativeTime `mirror:"instance.started_at" help:"When the instance last started."`
		Stopped types.RelativeTime `mirror:"instance.stopped_at" help:"When the instance last stopped. Empty while it is running."`
	} `help:"Lifecycle timestamps."`

	ScaleToZero InstanceScaleToZero `field:",embed" mirror:"instance.scale_to_zero" create:"set" edit:"set" flag:"scale-to-zero" help:"Scale-to-zero options. Traffic through a service or to the private IP wakes the instance.\n  policy: on | idle (also while open TCP connections are idle, needs stateful=true) | off\n  cooldown-time: ms of inactivity before scaling to zero\n  notify-time: ms the instance is warned beforehand, 0 disables and the value must be below cooldown-time\n  stateful: true keeps RAM in a snapshot and resumes from it, false restarts from scratch" placeholder:"<key>=<value>" example:"on,policy=on\\,cooldown-time=300,policy=on\\,stateful=true\\,cooldown-time=500\\,notify-time=100"`
	Autokill    InstanceAutokill    `field:",embed" mirror:"instance.autokill" create:"set" edit:"set" flag:"autokill" help:"Autokill options.\n  time: time after the instance stops before it is deleted, such as 5s or 24h, 0 disables\n  num-requests: delete the instance after it has served this many requests or connections" placeholder:"<key>=<value>" example:"time=5s,num-requests=100,time=5s\\,num-requests=100"`

	Timing struct {
		Uptime *types.DurationMS `mirror:"instance.uptime_ms" help:"Total time the instance has been running."`

		StartPrereqTime *types.DurationUS `mirror:"instance.start_prereq_time_us" field:"start-prereq-time,long" help:"Time from the start request until the kernel, image, volumes and template the VM needs were ready."`
		VmmPrestartTime *types.DurationUS `mirror:"instance.vmm_prestart_time_us" field:"vmm-prestart-time,long" help:"Time from the start request until the VMM process was spawned. For debugging."`
		VmmStartTime    *types.DurationUS `mirror:"instance.vmm_start_time_us" field:"vmm-start-time,long" help:"Time from the controller handing over until the VMM began executing. For debugging."`
		VmmLoadTime     *types.DurationUS `mirror:"instance.vmm_load_time_us" field:"vmm-load-time,long" help:"Time the VMM took to load the kernel and initramfs into memory. For debugging."`
		VmmReadyTime    *types.DurationUS `mirror:"instance.vmm_ready_time_us" field:"vmm-ready-time,long" help:"Time from the VMM starting until it was ready to run the instance. For debugging."`
		BootTime        *types.DurationUS `mirror:"instance.boot_time_us" field:",long" help:"Time the guest took to boot on the last start."`
		NetTime         *types.DurationUS `mirror:"instance.net_time_us" help:"Time from start until the application listened on a non-localhost port."`
	} `help:"Start-up and run time measurements."`

	Restart struct {
		Policy       string `mirror:"instance.restart_policy" create:"set" flag:"restart" help:"Restart policy. Restarts back off from immediate up to 5m. Cannot be combined with the delete-on-stop feature.\n  never: never restart (default)\n  always: restart whenever the instance exits or crashes\n  on-failure: restart only after a crash or a non-zero exit code" placeholder:"policy" example:"always,on-failure,never"`
		StartCount   int    `mirror:"instance.start_count" help:"Number of times the instance has started."`
		RestartCount int    `mirror:"instance.restart_count" help:"Number of times the instance has been restarted automatically."`
	} `help:"Restart policy and counters."`

	SchedPriority *platform.SchedPriority `mirror:"instance.sched_priority" field:"sched-priority,long" create:"set" edit:"set" flag:"sched-priority" help:"Scheduling priority: normal (default), medium, high or admin. Requires the override_vm_priority permission." placeholder:"priority" example:"normal,medium,high,admin"`
	Autostart     bool                    `field:"autostart,invisible,valueless" create:"set" flag:"autostart" help:"Start the instance right after creation. When false it stays stopped, except that scale-to-zero puts it in standby, where incoming traffic starts it."`
	Replicas      int64                   `field:"replicas,invisible,valueless" create:"set" flag:"replicas" help:"Additional identical instances to create, so replicas=2 creates three in total." placeholder:"n" example:"1,3"`
	Features      []string                `field:"features,invisible,valueless" create:"set" flag:"feature" sep:"none" help:"Instance feature to enable.\n  delete-on-stop: delete the instance when it stops, not with a restart policy or delete-lock\n  nested-virt: expose virtualization extensions to the guest, needs the nested_virt permission" placeholder:"feature" example:"delete-on-stop"`
	Template      string                  `field:"template,invisible,valueless" create:"set" flag:"template" help:"Create from an instance template, by name or UUID. The clone inherits its configuration and, when the template has a snapshot, its memory state. Cannot be combined with image, branch, checkpoint, type, gpus, or, when the template has a snapshot, entrypoint, args, workdir, env, memory or vcpus." placeholder:"name"`
	Branch        multimetro.Key          `field:"branch,invisible,valueless" create:"set" flag:"branch" help:"Clone an existing instance, by name or UUID. A running source is snapshotted asynchronously and keeps running. Cannot be combined with image, entrypoint, args, workdir, env, memory, vcpus, type or gpus." placeholder:"instance"`
	Checkpoint    multimetro.Key          `field:"checkpoint,invisible,valueless" create:"set" flag:"checkpoint" help:"Create from a checkpoint, by name or UUID, restoring its memory and disk. Cannot be combined with image, entrypoint, args, workdir, env, memory, vcpus, type or gpus." placeholder:"checkpoint"`

	// NOTE: not supported on prod-staging/prod-stable
	// this needs a custom platform build
	Vsock bool `field:"vsock,invisible,valueless" create:"set" edit:"set" help:"Enable the virtio socket (vsock) device for the instance."`

	Stop struct {
		Reason string     `field:",long" help:"Why the instance last stopped."`
		Origin string     `field:"origin,hidden" help:"Who stopped it: user, platform (such as scale-to-zero), app (the application exited), kernel (the guest kernel stopped, usually a crash) or unknown."`
		Errno  stop.Errno `field:"errno,hidden" help:"Linux errno from the guest kernel's stop code at the last stop, such as ENOMEM when it ran out of memory."`

		ExitCode *uint32 `mirror:"instance.exit_code" field:"exit-code,long" help:"Exit code of the guest's last run."`
	} `field:",long" help:"Details of the last stop."`

	Instance platform.Instance `field:"-" json:"instance"`
	Profile  *config.Profile   `field:"-" json:"profile"`

	key multimetro.Key

	DeleteLock bool `mirror:"instance.delete_lock" field:"delete-lock,long" edit:"set" flag:"delete-lock" help:"Prevent deletion until the lock is removed. Also pauses autokill."`
}

type InstanceMemory struct {
	Current types.SizeMebibytes `json:"current" mirror:"instance.memory_mb" field:",long"`
	Min     types.SizeMebibytes `json:"-" mirror:"instance.min_memory_mb" field:",long" create:"set" flag:"min-memory" help:"Lower bound of memory vertical scaling. Setting it or max-memory turns on vertical scaling, only for type micro. The image must support vertical scaling. The instance boots with min-memory. Cannot be combined with branch, checkpoint or a template that has a snapshot." placeholder:"size" example:"256MiB"`
	Max     types.SizeMebibytes `json:"-" mirror:"instance.max_memory_mb" field:",long" create:"set" flag:"max-memory" help:"Upper bound of memory vertical scaling. Setting it or min-memory turns on vertical scaling, only for type micro. The image must support vertical scaling. Must be above min-memory, and defaults to the maximum the plan allows (see quotas.limits.memory on the metro). Cannot be combined with branch, checkpoint or a template that has a snapshot." placeholder:"size" example:"2GiB"`
}

func (m InstanceMemory) Value() any {
	return types.Gauge[types.SizeMebibytes]{Current: m.Current, Min: m.Min, Max: m.Max}
}

// MarshalText gives the current value, the only part that create and edit
// take from it.
func (m InstanceMemory) MarshalText() ([]byte, error) {
	return m.Current.MarshalText()
}

func (m InstanceMemory) MarshalJSON() ([]byte, error) {
	type memory InstanceMemory
	return json.Marshal(memory(m))
}

// UnmarshalJSON reads {"current": ...} or just the current value. Min and
// max are left to their own fields, which only create can set.
func (m *InstanceMemory) UnmarshalJSON(data []byte) error {
	switch {
	case len(data) != 0 && data[0] == '{':
		type memory InstanceMemory
		*m = InstanceMemory{}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		return dec.Decode((*memory)(m))
	case len(data) != 0 && data[0] == '"':
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return m.UnmarshalText([]byte(text))
	}
	*m = InstanceMemory{}
	return json.Unmarshal(data, &m.Current)
}

func (m *InstanceMemory) UnmarshalText(text []byte) (err error) {
	m.Current, m.Min, m.Max, err = parseRange(text, (*types.SizeMebibytes).UnmarshalText)
	return err
}

type InstanceVCPUs struct {
	Current int `json:"current" mirror:"instance.vcpus" field:",long"`
	Min     int `json:"-" mirror:"instance.min_vcpus" field:",long" create:"set" flag:"min-vcpus" help:"Lower bound of vCPU vertical scaling. Setting it or max-vcpus turns on vertical scaling, only for type micro and not yet on arm64. The image must support vertical scaling. The instance boots with min-vcpus. Cannot be combined with branch, checkpoint or a template that has a snapshot." placeholder:"n" example:"1"`
	Max     int `json:"-" mirror:"instance.max_vcpus" field:",long" create:"set" flag:"max-vcpus" help:"Upper bound of vCPU vertical scaling. Setting it or min-vcpus turns on vertical scaling, only for type micro and not yet on arm64. The image must support vertical scaling. Must be above min-vcpus, and defaults to the maximum the plan allows (see quotas.limits.vcpus on the metro). Cannot be combined with branch, checkpoint or a template that has a snapshot." placeholder:"n" example:"4"`
}

func (v InstanceVCPUs) Value() any {
	return types.Gauge[int]{Current: v.Current, Min: v.Min, Max: v.Max}
}

// MarshalText gives the current value, the only part that create and edit
// take from it.
func (v InstanceVCPUs) MarshalText() ([]byte, error) {
	return []byte(strconv.Itoa(v.Current)), nil
}

func (v InstanceVCPUs) MarshalJSON() ([]byte, error) {
	type vcpus InstanceVCPUs
	return json.Marshal(vcpus(v))
}

// UnmarshalJSON reads {"current": ...} or just the current value. Min and
// max are left to their own fields, which only create can set.
func (v *InstanceVCPUs) UnmarshalJSON(data []byte) error {
	switch {
	case len(data) != 0 && data[0] == '{':
		type vcpus InstanceVCPUs
		*v = InstanceVCPUs{}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		return dec.Decode((*vcpus)(v))
	case len(data) != 0 && data[0] == '"':
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return v.UnmarshalText([]byte(text))
	}
	*v = InstanceVCPUs{}
	return json.Unmarshal(data, &v.Current)
}

func (v *InstanceVCPUs) UnmarshalText(text []byte) (err error) {
	v.Current, v.Min, v.Max, err = parseRange(text, func(n *int, text []byte) (err error) {
		*n, err = strconv.Atoi(strings.TrimSpace(string(text)))
		return err
	})
	return err
}

// parseRange parses VALUE, MIN-MAX or MIN-VALUE-MAX. An empty bound, as in
// 256MiB- or -1GiB, stays zero so that the platform picks its default.
func parseRange[T comparable](text []byte, parse func(*T, []byte) error) (current, low, high T, err error) {
	parts := bytes.Split(text, []byte("-"))
	var zero T
	var dsts []*T
	switch {
	case len(parts) == 1:
		dsts = []*T{&current}
	case len(parts) == 2 && string(text) != "-":
		dsts = []*T{&low, &high}
	case len(parts) == 3:
		dsts = []*T{&low, &current, &high}
	default:
		return current, low, high, fmt.Errorf("expected VALUE, MIN-MAX or MIN-VALUE-MAX, got %q", text)
	}
	for i, part := range parts {
		if len(part) == 0 && dsts[i] != &current {
			continue
		}
		if err := parse(dsts[i], part); err != nil {
			return current, low, high, err
		}
		if len(parts) > 1 && *dsts[i] == zero {
			return current, low, high, fmt.Errorf("a range cannot contain 0, got %q", text)
		}
	}
	return current, low, high, nil
}

type InstanceNetwork struct {
	Name      string `name:"name" mirror:"name" json:"name,omitempty" field:",long" help:"Interface name, unique in the account. Other instances use it as their relay."`
	UUID      string `name:"-" mirror:"uuid" json:"-" field:",long" help:"Unique identifier of the network interface."`
	PrivateIP string `name:"-" mirror:"private_ip" json:"-" field:",long" help:"Private IP address, reachable only from your other instances in the metro."`
	MAC       string `name:"mac" mirror:"mac" json:"mac,omitempty" field:",long" help:"MAC address of the network interface."`
	TapName   string `name:"tap-name" mirror:"tap_name" json:"tap-name,omitempty" field:"tap-name,long" help:"Host TAP device of an interface that you bring yourself."`

	Relay *InstanceNetworkRelay `name:"relay" mirror:"relay" json:"relay,omitempty" field:",embed" help:"Interface that all traffic of this interface goes through."`

	IP         string `name:"ip" json:"ip,omitempty" field:"ip,invisible" help:"Interface address in CIDR notation. Needs tap-name."`
	Autoconfig *bool  `name:"autoconfig" mirror:"autoconfig" json:"autoconfig,omitempty" field:",long" help:"Whether the platform configures the interface inside the guest."`
}

// InstanceNetworkRelay is the interface of another instance that gets all the
// traffic of a network interface.
type InstanceNetworkRelay struct {
	Name string `name:"name" mirror:"name" json:"name,omitempty" field:",long" help:"Name of the relay interface."`
	UUID string `name:"uuid" mirror:"uuid" json:"uuid,omitempty" field:",long" help:"Unique identifier of the relay interface."`
	// The API names this member relay_dns, inside the relay object itself.
	DNS      *bool `name:"dns" mirror:"relay_dns" json:"dns,omitempty" field:",long" help:"Whether DNS requests go through the relay. Defaults to true."`
	Instance *struct {
		Link[Instance]
	} `name:"-" mirror:"instance" json:"-" field:",long" help:"Instance that owns the relay interface."`
}

func (n *InstanceNetwork) Validate() error {
	if n == nil {
		return fmt.Errorf("network interface cannot be null")
	}
	if n.Relay != nil && n.Relay.Name == "" && n.Relay.UUID == "" {
		return fmt.Errorf("relay requires relay.name or relay.uuid")
	}
	return nil
}

func (n *InstanceNetwork) UnmarshalText(data []byte) error {
	type alias InstanceNetwork
	parsed, err := value.Parse[alias]([]string{string(data)})
	if err != nil {
		return err
	}
	*n = InstanceNetwork(parsed)
	return n.Validate()
}

func (n *InstanceNetwork) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return n.UnmarshalText([]byte(text))
	}
	type networkJSON InstanceNetwork // alias to avoid recursion
	return json.Unmarshal(data, (*networkJSON)(n))
}

type InstanceGpu struct {
	UUID  string `mirror:"uuid" field:",long" help:"Unique identifier of the GPU."`
	Model string `mirror:"model" field:",long" help:"GPU model, as its PCI vendor:device ID."`
}

type InstanceService struct {
	Link[ServiceGroup]
	Services  []*Service `mirror:"services" json:"services,omitempty" field:",invisible,valueless" create:"set" flag:"publish" short:"p" sep:"none" help:"Published port as SOURCE:DESTINATION[/OPTIONS][@IP], with options joined by +. TCP port 80 must use http, port 443 http+tls, and any other port tls only. UDP ports take no handlers and need an IP.\n  http: load balance per HTTP request instead of per TCP connection\n  tls: terminate TLS at the platform\n  redirect: redirect HTTP on port 80 to HTTPS, as in 80:443/http+redirect\n  tcp: publish a TCP port, the default\n  udp: publish a UDP port instead of TCP, as in 53:53/udp@203.0.113.10\n  @IP: public IP assigned to you on the group's node" placeholder:"<src>:<dest>[/<options>][@<ip>]" example:"443:8080/http+tls,80:443/http+redirect,53:53/udp@203.0.113.10"`
	Domains   []Domain   `mirror:"domains" json:"domains,omitempty" field:",short,embed" create:"set" flag:"domain" sep:"none" help:"Domain for the group.\n  myapp: a bare label becomes a subdomain of the metro\n  example.com: a dotted name is a custom domain, with a certificate issued automatically unless given as fqdn=example.com,certificate=my-cert" placeholder:"fqdn" example:"example.com,myapp"`
	SoftLimit uint32     `json:"soft-limit,omitempty" field:"soft-limit,invisible,valueless" create:"set" help:"Concurrent requests per instance before the load balancer wakes a standby instance of the group. Between 1 and 65535, defaults to 1."`
	HardLimit uint32     `json:"hard-limit,omitempty" field:"hard-limit,invisible,valueless" create:"set" help:"Maximum concurrent requests per instance. Between 1 and 65535, defaults to 65535, and at least the soft limit. Excess requests go to another instance or fail."`
}

// UnmarshalText only links to a service group by name/key - use
// --set service.domains=... etc. for nested fields.
func (i *InstanceService) UnmarshalText(data []byte) error {
	link, err := ParseLink[ServiceGroup](data)
	if err != nil {
		return err
	}
	i.Link = link
	return nil
}

// MarshalText renders the service group link, matching UnmarshalText.
// Domains/Services/limits have no compact text form - use MarshalJSON or the
// dotted-path fields for those.
func (i InstanceService) MarshalText() ([]byte, error) {
	return FormatLink(i.Link)
}

// MarshalJSON outputs the struct form (not the short text form).
// This takes precedence over MarshalText for JSON/YAML serialization.
func (i InstanceService) MarshalJSON() ([]byte, error) {
	type instanceServiceJSON InstanceService // alias to avoid recursion
	return json.Marshal(instanceServiceJSON(i))
}

// UnmarshalJSON parses both the struct form and the short text form.
// This takes precedence over UnmarshalText for JSON/YAML deserialization.
func (i *InstanceService) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return i.UnmarshalText([]byte(text))
	}
	type instanceServiceJSON InstanceService // alias to avoid recursion
	return json.Unmarshal(data, (*instanceServiceJSON)(i))
}

// InstanceTemplateVolume is the read-only view of a volume attached to an
// instance template or checkpoint. Converting an instance turns its volumes
// into volume templates, so the link targets that type rather than Volume.
type InstanceTemplateVolume struct {
	Link[VolumeTemplate]
	At       string `name:"at" mirror:"at" json:"at" field:",long" help:"Mount path inside the instance."`
	Readonly bool   `name:"readonly" mirror:"readonly" json:"readonly,omitempty" field:",long" help:"Mounted read-only."`
}

type InstanceVolume struct {
	Link[Volume]
	At       string `name:"at" mirror:"at" json:"at" field:",long" help:"Mount path inside the instance."`
	Readonly bool   `name:"readonly" mirror:"readonly" json:"readonly,omitempty" field:",long" help:"Mounted read-only."`

	Size types.SizeMebibytes `name:"size" json:"size,omitempty" field:"size,invisible,valueless" create:"set" help:"Size of a new volume created together with the instance."`
}

func (v *InstanceVolume) MarshalText() ([]byte, error) {
	volKey, err := FormatLink(v.Link)
	if err != nil {
		return nil, err
	}
	parts := []string{string(volKey)}
	if v.At != "" || v.Readonly || v.Size > 0 {
		parts = append(parts, v.At)
	}
	if v.Readonly {
		parts = append(parts, "ro")
	}
	if v.Size > 0 {
		s, err := value.Render(v.Size, value.RenderOpts{})
		if err != nil {
			return nil, err
		}
		parts = append(parts, fmt.Sprintf("size=%s", s))
	}
	return []byte(strings.Join(parts, ":")), nil
}

// MarshalJSON outputs the struct form (not the short text form).
// This takes precedence over MarshalText for JSON/YAML serialization.
func (v *InstanceVolume) MarshalJSON() ([]byte, error) {
	type volumeJSON InstanceVolume // alias to avoid recursion
	return json.Marshal((*volumeJSON)(v))
}

// UnmarshalJSON parses both the struct form and the short text form.
// This takes precedence over UnmarshalText for JSON/YAML deserialization.
func (v *InstanceVolume) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return v.UnmarshalText([]byte(text))
	}
	type volumeJSON InstanceVolume // alias to avoid recursion
	return json.Unmarshal(data, (*volumeJSON)(v))
}

func (v *InstanceVolume) UnmarshalText(data []byte) error {
	str := string(data)
	parts := strings.Split(str, ":")

	if len(parts) < 2 {
		return fmt.Errorf("invalid volume format, expected NAME:AT, got %q", str)
	}
	name, at, parts := parts[0], parts[1], parts[2:]
	readonly := false
	size := types.SizeMebibytes(0)

	var err error
	for _, part := range parts {
		k, v, ok := strings.Cut(part, "=")
		switch k {
		case "ro":
			if ok {
				readonly, err = strconv.ParseBool(v)
				if err != nil {
					return err
				}
			} else {
				readonly = true
			}
		case "size":
			size, err = value.Parse[types.SizeMebibytes]([]string{v})
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("invalid volume option: %q", k)
		}
	}

	link, err := ParseLink[Volume]([]byte(name))
	if err != nil {
		return err
	}
	v.Link = link
	v.At = at
	v.Readonly = readonly
	v.Size = size

	return nil
}

// InstanceRom represents a ROM blob attached to an instance.
// Parsed via value.Parse as comma-separated key=value pairs:
//
//	name=<name>,image=<ref>,at=<path>
//	name=<name>,dir=<localpath>,at=<path>
//
// name= may be omitted when at= is given; it is then derived from the mount path.
type InstanceRom struct {
	Name       string               `name:"name" mirror:"name" json:"name,omitempty" field:",long" help:"ROM name of letters, digits, - and _, which appears as /dev/ukp_rom_NAME in the guest."`
	Image      string               `name:"image" mirror:"image" json:"image,omitempty" field:",long" help:"Image the ROM is loaded from. Cannot be combined with dir."`
	PullPolicy *platform.PullPolicy `name:"pull-policy" mirror:"-" json:"pull-policy,omitempty" field:"pull-policy,invisible,long" help:"When to pull the image relative to the node's cache: always, if_not_present or never."`
	Headers    map[string]string    `name:"headers" mirror:"-" json:"headers,omitempty" field:"headers,invisible,long" help:"HTTP headers sent when fetching the image, as headers.KEY=value, up to 16."`
	Dir        string               `name:"dir" json:"dir,omitempty" field:"dir,invisible,long" help:"Local directory packed into the ROM instead of an image."`
	At         string               `name:"at" mirror:"at" json:"at,omitempty" field:",long" help:"Path the ROM is mounted at inside the instance. When omitted, the guest mounts the raw device itself."`
}

func (r *InstanceRom) UnmarshalText(data []byte) error {
	type alias InstanceRom
	parsed, err := value.Parse[alias]([]string{string(data)})
	if err != nil {
		return err
	}
	*r = InstanceRom(parsed)
	if r.Name == "" {
		if r.At == "" {
			return fmt.Errorf("a ROM must specify at least one of name= or at=")
		}
		name := strings.TrimLeft(r.At, "/")
		name = strings.ReplaceAll(name, "/", "-")
		var b strings.Builder
		for _, c := range name {
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
				b.WriteRune(c)
			}
		}
		if b.Len() == 0 {
			return fmt.Errorf("cannot derive a ROM name from at=%q, must specify name=", r.At)
		}
		r.Name = b.String()
	}
	return nil
}

func (r *InstanceRom) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return r.UnmarshalText([]byte(text))
	}
	type romJSON InstanceRom // alias to avoid recursion
	return json.Unmarshal(data, (*romJSON)(r))
}

// PluginConfig is a plugin's arbitrary JSON configuration, carried as raw JSON
type PluginConfig string

func (c PluginConfig) Validate() error {
	if c == "" || json.Valid([]byte(c)) {
		return nil
	}
	return fmt.Errorf("config is not valid JSON: %s", string(c))
}

func (c *PluginConfig) UnmarshalJSON(data []byte) error {
	v := PluginConfig(data)
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		v = PluginConfig(text)
	}
	if err := v.Validate(); err != nil {
		return err
	}
	*c = v
	return nil
}

func (c PluginConfig) MarshalJSON() ([]byte, error) {
	if c == "" {
		return []byte("null"), nil
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return []byte(c), nil
}

// InstancePlugin represents a plugin loaded into an instance.
// Parsed via value.Parse as comma-separated key=value pairs:
//
//	name=<name>,image=<ref>[,config=<json>]
//
// rom= is accepted as a deprecated alias for image=.
type InstancePlugin struct {
	Name       string               `name:"name" mirror:"name" json:"name" field:",long" help:"Plugin name: up to 63 letters, digits, - and _. The plugin is mounted at /uk/plugins/NAME."`
	Image      string               `name:"image" mirror:"image" json:"image" field:",long" help:"Image the plugin is loaded from. Its init program runs when the plugin starts."`
	PullPolicy *platform.PullPolicy `name:"pull-policy" mirror:"-" json:"pull-policy,omitempty" field:"pull-policy,invisible,long" help:"When to pull the image relative to the node's cache: always, if_not_present or never."`
	Headers    map[string]string    `name:"headers" mirror:"-" json:"headers,omitempty" field:"headers,invisible,long" help:"HTTP headers sent when fetching the image, as headers.KEY=value, up to 16."`
	Rom        string               `name:"rom" mirror:"-" json:"rom,omitempty" field:"-"`
	Config     PluginConfig         `name:"config" mirror:"config" json:"config,omitempty" field:",long" help:"JSON configuration passed to the plugin init program on stdin."`
}

func (p *InstancePlugin) Validate() error {
	if p.Name == "" {
		return fmt.Errorf("must specify name= for a plugin")
	}
	if p.Rom != "" {
		if p.Image != "" {
			return fmt.Errorf("must specify only one of rom= and image= for plugin %q", p.Name)
		}
		p.Image, p.Rom = p.Rom, ""
	}
	if p.Image == "" {
		return fmt.Errorf("must specify image= for plugin %q", p.Name)
	}
	if err := p.Config.Validate(); err != nil {
		return fmt.Errorf("plugin %q: %w", p.Name, err)
	}
	return nil
}

func (p *InstancePlugin) UnmarshalText(data []byte) error {
	type alias InstancePlugin
	parsed, err := value.Parse[alias]([]string{string(data)})
	if err != nil {
		return err
	}
	*p = InstancePlugin(parsed)
	return p.Validate()
}

func (p *InstancePlugin) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return p.UnmarshalText([]byte(text))
	}
	type pluginJSON InstancePlugin
	if err := json.Unmarshal(data, (*pluginJSON)(p)); err != nil {
		return err
	}
	return p.Validate()
}

// imageSource returns url as a plain reference, or as an image object
// when policy or headers are set.
func imageSource(url string, policy *platform.PullPolicy, headers map[string]string) platform.ImageSource {
	if policy == nil && len(headers) == 0 {
		return platform.ImageReference(url)
	}
	return platform.ImageSpec{Url: url, PullPolicy: policy, Headers: headers}
}

// inlineFilesFromDir walks a local directory and returns its contents as
// base64-encoded InlineFile entries suitable for the platform API.
func inlineFilesFromDir(ctx context.Context, dir string) ([]platform.InlineFile, error) {
	if hosted(ctx) {
		return nil, errors.New("the server does not send its own files, use image=")
	}
	var files []platform.InlineFile
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("non-regular file %q not allow in ROM directory", path)
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		enc := platform.InlineDataEncodingBase64
		files = append(files, platform.InlineFile{
			Path:     "/" + filepath.ToSlash(rel),
			Encoding: &enc,
			Data:     base64.StdEncoding.EncodeToString(data),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("directory %q is empty", dir)
	}
	return files, nil
}

type InstanceScaleToZero struct {
	Enabled      bool             `name:"-" json:"-" mirror:"enabled" field:",long" help:"Whether scale-to-zero is enabled."`
	Policy       string           `name:"policy" json:"policy,omitempty" mirror:"policy" field:",long" help:"Scale-to-zero policy: on, idle (also while open TCP connections are idle, needs stateful) or off."`
	Stateful     bool             `name:"stateful" json:"stateful,omitempty" mirror:"stateful" field:",long" help:"Keep RAM in a snapshot and resume from it, instead of restarting from scratch."`
	CooldownTime types.DurationMS `name:"cooldown-time" json:"cooldown-time,omitempty" mirror:"cooldown_time_ms" field:",long" help:"Inactivity before scaling to zero."`
	NotifyTime   types.DurationMS `name:"notify-time" json:"notify-time,omitempty" mirror:"notify_time_ms" field:",long" help:"How long the instance is warned before scaling to zero. 0 disables, and it must be below cooldown-time."`
}

func (s *InstanceScaleToZero) UnmarshalText(data []byte) error {
	str := strings.TrimSpace(string(data))
	if str == "" {
		return nil
	}

	lower := strings.ToLower(str)
	if lower == "on" || lower == "off" || lower == "idle" {
		s.Policy = lower
		return nil
	}

	type scaleToZeroAlias InstanceScaleToZero
	parsed, err := value.Parse[scaleToZeroAlias]([]string{str})
	if err != nil {
		return err
	}
	*s = InstanceScaleToZero(parsed)
	return nil
}

func (s *InstanceScaleToZero) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return s.UnmarshalText([]byte(text))
	}
	type scaleToZeroJSON InstanceScaleToZero
	return json.Unmarshal(data, (*scaleToZeroJSON)(s))
}

func (s InstanceScaleToZero) MarshalText() ([]byte, error) {
	var parts []string
	if s.Policy != "" {
		parts = append(parts, fmt.Sprintf("policy=%s", s.Policy))
	}
	if s.Stateful {
		parts = append(parts, "stateful=true")
	}
	if s.CooldownTime > 0 {
		parts = append(parts, fmt.Sprintf("cooldown-time=%s", s.CooldownTime))
	}
	if s.NotifyTime > 0 {
		parts = append(parts, fmt.Sprintf("notify-time=%s", s.NotifyTime))
	}
	return []byte(strings.Join(parts, ",")), nil
}

func (s InstanceScaleToZero) MarshalJSON() ([]byte, error) {
	type scaleToZeroJSON InstanceScaleToZero
	return json.Marshal(scaleToZeroJSON(s))
}

type InstanceAutokill struct {
	TimeMs      types.DurationMS `name:"time" json:"time,omitempty" mirror:"time_ms" field:"time,long" help:"Time after the instance stops before it is deleted. 0 disables."`
	NumRequests uint32           `name:"num-requests" json:"num-requests,omitempty" mirror:"num_requests" field:"num-requests,long" help:"Requests or connections the instance serves before it is deleted. 0 disables."`
}

func (a *InstanceAutokill) UnmarshalText(data []byte) error {
	type autokillAlias InstanceAutokill
	parsed, err := value.Parse[autokillAlias]([]string{string(data)})
	if err != nil {
		return err
	}
	*a = InstanceAutokill(parsed)
	return nil
}

func (a *InstanceAutokill) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return a.UnmarshalText([]byte(text))
	}
	type autokillJSON InstanceAutokill
	return json.Unmarshal(data, (*autokillJSON)(a))
}

func (a InstanceAutokill) MarshalText() ([]byte, error) {
	var parts []string
	if a.TimeMs > 0 {
		parts = append(parts, fmt.Sprintf("time=%s", a.TimeMs))
	}
	if a.NumRequests > 0 {
		parts = append(parts, fmt.Sprintf("num-requests=%d", a.NumRequests))
	}
	return []byte(strings.Join(parts, ",")), nil
}

func (a InstanceAutokill) MarshalJSON() ([]byte, error) {
	type autokillJSON InstanceAutokill
	return json.Marshal(autokillJSON(a))
}

// Autokill is the time-only form of autokill used by service groups and
// instance templates, whose endpoints have no request-count trigger.
type Autokill struct {
	TimeMs types.DurationMS `name:"time" json:"time,omitempty" mirror:"time_ms" field:"time,long" help:"Time without use before deletion. 0 disables."`
}

func (a *Autokill) UnmarshalText(data []byte) error {
	type autokillAlias Autokill
	parsed, err := value.Parse[autokillAlias]([]string{string(data)})
	if err != nil {
		return err
	}
	*a = Autokill(parsed)
	return nil
}

func (a *Autokill) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return a.UnmarshalText([]byte(text))
	}
	type autokillJSON Autokill
	return json.Unmarshal(data, (*autokillJSON)(a))
}

func (a Autokill) MarshalText() ([]byte, error) {
	if a.TimeMs <= 0 {
		return nil, nil
	}
	return fmt.Appendf(nil, "time=%s", a.TimeMs), nil
}

func (a Autokill) MarshalJSON() ([]byte, error) {
	type autokillJSON Autokill
	return json.Marshal(autokillJSON(a))
}

// InstanceArgs is a []string type that uses shell-style word splitting when
// unmarshaling from a string.
type InstanceArgs []string

func (a *InstanceArgs) UnmarshalText(data []byte) error {
	s := string(data)
	if s == "" {
		*a = nil
		return nil
	}
	if data[0] == '[' {
		var s []string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*a = s
		return nil
	}
	fields, err := wshell.Split(s)
	if err != nil {
		return fmt.Errorf("parsing args: %w", err)
	}
	*a = fields
	return nil
}

// Render shows an empty list as [], so that it differs from no list.
func (a InstanceArgs) Render(opt value.RenderOpts) (string, error) {
	if a != nil && len(a) == 0 {
		return "[]", nil
	}
	return value.Render([]string(a), opt)
}

// patchArgs gives the PATCH value of a list: null for no list, so that the
// value of the image applies again, and else the list, also when it is empty.
func patchArgs(a InstanceArgs) any {
	if a == nil {
		return json.RawMessage("null")
	}
	return []string(a)
}

func (a *InstanceArgs) UnmarshalJSON(data []byte) error {
	// Try as JSON array first.
	var arr []string
	if err := json.Unmarshal(data, &arr); err == nil {
		*a = arr
		return nil
	}
	// Fall back to JSON string → shell split.
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	return a.UnmarshalText([]byte(s))
}

func (Instance) Type() model.Type {
	return model.Type{
		Name:  "instance",
		Names: "instances",
	}
}

func (i Instance) Key() model.Key {
	return i.key
}

func (i Instance) Raw() any {
	return i.Instance
}

func (i Instance) Fields(ctx context.Context) ([]model.Field, error) {
	i.Metro = LinkName[Metro](defaultMetro(ctx, string(i.Metro)))
	result, err := model.FieldsFromStruct(i)
	if err != nil {
		return nil, err
	}
	result = linkToConsole(ctx, result, i.Profile, "instances", string(i.Metro), i.Name)
	return result, nil
}

func (Instance) List(ctx context.Context) ([]model.Model, error) {
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return nil, err
	}
	return group.CollectAllSlices(ctx, g, func(ctx context.Context, c multimetro.MetroClient) ([]model.Model, error) {
		log.G(ctx).Trace().Msg("listing instances")
		resp, err := c.GetInstances(ctx, nil, platform.GetInstancesOpts{Details: new(true)})
		if err != nil {
			return nil, err
		}
		var results []model.Model
		var errs []error
		if resp == nil || resp.Data == nil {
			return nil, nil
		}
		for _, instance := range resp.Data.Instances {
			result, err := Instance{}.load(nil, instance, &c.Metro, profile)
			if err != nil {
				errs = append(errs, err)
			}
			results = append(results, result)
		}
		return results, errors.Join(errs...)
	})
}

func (Instance) Get(ctx context.Context, keys []string) ([]model.Model, error) {
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return nil, err
	}
	return group.CollectRefsSlices(ctx, g, multimetro.ParseKeys(keys).Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) ([]model.Model, group.Refs, error) {
		log.G(ctx).Trace().Msg("getting instances")
		resp, err := c.GetInstances(ctx, refs.NameOrUUIDs(), platform.GetInstancesOpts{Details: new(true)})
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
			result, err := Instance{}.load(matchedRef, instance, &c.Metro, profile)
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

func (Instance) load(ref *group.Ref, instance platform.Instance, metro *config.Metro, profile *config.Profile) (Instance, error) {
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

	result := Instance{
		Instance: instance,
		Metro:    LinkName[Metro](metro.Name),
		Profile:  profile,
		key:      multimetro.Key(*ref),
	}
	err := mirror.Mirror(result, &result)
	if err != nil {
		return Instance{}, fmt.Errorf("could not mirror instance data: %w", err)
	}
	result.Resources.GPUs = len(result.Gpus)
	if s := instance.Stop(); s != nil {
		result.Stop.Reason = s.String()
		result.Stop.Origin = s.Origin()
		if stopCode := s.KernelStopCode(); stopCode != nil {
			result.Stop.Errno = stop.Errno(stopCode.Errno())
		}
	}
	return result, nil
}

func (Instance) Delete(ctx context.Context, keys []string) error {
	parsedKeys := multimetro.ParseKeys(keys)

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	return group.DoRefs(ctx, g, parsedKeys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
		log.G(ctx).Trace().Msg("deleting instances")
		reqs := make([]platform.DeleteInstanceRequestItem, len(refs))
		for i, ref := range refs.NameOrUUIDs() {
			reqs[i] = platform.DeleteInstanceRequestItem{
				Uuid:     ref.Uuid,
				Name:     ref.Name,
				TimeoutS: new(int64(-1)),
			}
		}
		instances, err := timeouts.TryWithFallback(ctx, reqs, c.DeleteInstances)
		timedOut, err := timeouts.Tolerate(ctx, instances, err, "instance delete did not finish in time")
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, err
		}
		if instances == nil || instances.Data == nil {
			return nil, nil
		}
		var deleted []group.Ref
		for _, instance := range instances.Data.Instances {
			if instance.Status != platform.ResponseStatusSuccess {
				if err != nil && !timedOut {
					continue
				}
				log.G(ctx).Warn().
					Str("instance", cmp.Or(instance.Name, instance.Uuid)).
					Str("reason", ptr.ZeroIfNil(instance.Message)).
					Msg("instance delete has not finished yet")
			}
			deleted = append(deleted, group.Ref{
				Metro: c.Metro.Name,
				Name:  instance.Name,
				UUID:  instance.Uuid,
			})
		}
		return deleted, nil
	})
}

func (Instance) Edit(ctx context.Context, key string, fields []model.Field) error {
	parsedKeys := multimetro.ParseKeys([]string{key})

	// Check if there's a state transition requested - if so, we need current state.
	var targetState types.InstanceState
	var hasStateChange bool
	if stateFields := model.GetFieldByPath(fields, model.FieldPath{"state"}); len(stateFields) > 0 {
		field := stateFields[0]
		if field.Edit != nil && field.Edit.Set != nil {
			targetState = field.Edit.Set.(types.InstanceState)
			field.Edit = nil
			hasStateChange = true
		}
	}
	var currentState types.InstanceState
	if hasStateChange {
		resources, err := Instance{}.Get(ctx, []string{key})
		if err != nil {
			return err
		}
		currentState = resources[0].(Instance).State
	}

	// Extract volume add/del ops before the standard patch pipeline.
	var volumeAddOps []*InstanceVolume
	var volumeDelOps []string
	for path, field := range model.IterFields(fields) {
		if path.String() != "volumes" || field.Edit == nil {
			continue
		}
		if add, ok := field.Edit.Add.([]*InstanceVolume); ok {
			volumeAddOps = add
			field.Edit.Add = nil
		}
		if del, ok := field.Edit.Del.([]string); ok {
			volumeDelOps = del
			field.Edit.Del = nil
		}
		break
	}

	patches, err := patchRequests(fields, func(path string, op patchOp, value any) (platform.MutableInstanceProperty, any, error) {
		return instancePatchSpec(ctx, path, op, value)
	})
	if err != nil {
		return err
	}
	patches, err = setImageOptions(fields, platform.MutableInstancePropertyImage, patches)
	if err != nil {
		return err
	}
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}

	if hasStateChange && currentState.IsRunning() && !targetState.IsRunning() {
		_, err := stopInstances(ctx, g, parsedKeys, StopOpts{DrainTimeout: -1})
		if err != nil {
			return err
		}
	}

	if len(patches) > 0 {
		err = group.DoRefs(ctx, g, parsedKeys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
			reqs := make([]platform.UpdateInstancesRequestItem, 0, len(refs)*len(patches))
			for _, ref := range refs {
				for _, patch := range patches {
					req := platform.UpdateInstancesRequestItem{
						Op:    new(platform.MutableInstanceOperation(patch.Op)),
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
			log.G(ctx).Trace().Msg("updating instance")
			_, err := c.UpdateInstances(ctx, reqs)
			if err != nil {
				if platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
					return nil, nil
				}
				return nil, err
			}
			return refs, nil
		})
		if err != nil {
			return err
		}
	}

	// Handle volume attach/detach ops using the dedicated volume APIs.
	if len(volumeAddOps) > 0 || len(volumeDelOps) > 0 {
		err = group.DoRefs(ctx, g, parsedKeys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
			var attachReqs []platform.AttachVolumesRequestItem
			var detachReqs []platform.DetachVolumesRequestItem
			for _, ref := range refs {
				instRef := platform.NameOrUUID{
					Uuid: ptr.NilIfZero(ref.UUID),
					Name: ptr.NilIfZero(ref.Name),
				}
				for _, vol := range volumeAddOps {
					if vol.Metro != "" && vol.Metro != c.Metro.Name {
						return nil, fmt.Errorf("volume %q is in metro %q but instance is in metro %q: cross-metro volume attachment is not supported",
							cmp.Or(vol.Name, vol.UUID), vol.Metro, c.Metro.Name)
					}
					if vol.At == "" {
						return nil, fmt.Errorf("volume %q: mount path is required for attach (format: NAME:PATH[:<options>])",
							cmp.Or(vol.Name, vol.UUID))
					}
					req := platform.AttachVolumesRequestItem{
						AttachTo: instRef,
						At:       vol.At,
					}
					if vol.UUID != "" {
						req.Uuid = ptr.NilIfZero(vol.UUID)
					} else {
						req.Name = ptr.NilIfZero(vol.Name)
					}
					if vol.Readonly {
						req.Readonly = new(true)
					}
					attachReqs = append(attachReqs, req)
				}
				for _, volKey := range volumeDelOps {
					ref := multimetro.ParseKey(volKey)
					if ref.Metro != "" && ref.Metro != c.Metro.Name {
						return nil, fmt.Errorf("volume %q is in metro %q but instance is in metro %q: cross-metro volume attachment is not supported",
							cmp.Or(ref.Name, ref.UUID), ref.Metro, c.Metro.Name)
					}
					req := platform.DetachVolumesRequestItem{
						From: &instRef,
					}
					if ref.UUID != "" {
						req.Uuid = ptr.NilIfZero(ref.UUID)
					} else {
						req.Name = ptr.NilIfZero(ref.Name)
					}
					detachReqs = append(detachReqs, req)
				}
			}
			if len(attachReqs) > 0 {
				log.G(ctx).Trace().Msg("attaching volumes to instance")
				if _, err := c.AttachVolumes(ctx, attachReqs); err != nil {
					return nil, err
				}
			}
			if len(detachReqs) > 0 {
				log.G(ctx).Trace().Msg("detaching volumes from instance")
				if _, err := c.DetachVolumes(ctx, detachReqs); err != nil {
					return nil, err
				}
			}
			return refs, nil
		})
		if err != nil {
			return err
		}
	}

	if hasStateChange && !currentState.IsRunning() && targetState.IsRunning() {
		_, err := startInstances(ctx, g, parsedKeys)
		if err != nil {
			return err
		}
	}

	return nil
}

func instancePatchSpec(ctx context.Context, path string, op patchOp, value any) (platform.MutableInstanceProperty, any, error) {
	var zero platform.MutableInstanceProperty
	switch path {
	case "tags":
		return platform.MutableInstancePropertyTags, value.([]string), nil
	case "annotations":
		if op == patchOpDel {
			return platform.MutableInstancePropertyAnnotations, value.([]string), nil
		}
		return platform.MutableInstancePropertyAnnotations, value.(map[string]string), nil
	case "image":
		ref := value.(types.ImageRef)
		if ref.Reference().IsZero() {
			return zero, nil, fmt.Errorf("image cannot be empty")
		}
		return platform.MutableInstancePropertyImage, ref.String(), nil
	case "runtime.entrypoint":
		return platform.MutableInstancePropertyEntrypoint, patchArgs(value.(InstanceArgs)), nil
	case "runtime.args":
		return platform.MutableInstancePropertyArgs, patchArgs(value.(InstanceArgs)), nil
	case "runtime.workdir":
		return platform.MutableInstancePropertyWorkdir, value.(string), nil
	case "runtime.env":
		if op == patchOpDel {
			return platform.MutableInstancePropertyEnv, value.([]string), nil
		}
		return platform.MutableInstancePropertyEnv, value.(map[string]string), nil
	case "resources.memory":
		mem := value.(InstanceMemory)
		if mem.Min != 0 || mem.Max != 0 {
			return zero, nil, fmt.Errorf("the memory range is set on create and cannot change, give a single size")
		}
		return platform.MutableInstancePropertyMemoryMb, int64(mem.Current), nil
	case "resources.vcpus":
		vcpus := value.(InstanceVCPUs)
		if vcpus.Min != 0 || vcpus.Max != 0 {
			return zero, nil, fmt.Errorf("the vCPU range is set on create and cannot change, give a single count")
		}
		return platform.MutableInstancePropertyVcpus, vcpus.Current, nil
	case "sched-priority":
		return platform.MutableInstancePropertySchedPriority, string(*value.(*platform.SchedPriority)), nil
	case "scale-to-zero":
		value := value.(InstanceScaleToZero)
		req := map[string]any{}
		if value.Policy != "" {
			req["policy"] = value.Policy
		}
		if value.Stateful {
			req["stateful"] = value.Stateful
		}
		if value.CooldownTime > 0 {
			req["cooldown_time_ms"] = int32(value.CooldownTime)
		}
		if value.NotifyTime > 0 {
			req["notify_time_ms"] = int32(value.NotifyTime)
		}
		return platform.MutableInstancePropertyScaleToZero, req, nil
	case "autokill":
		value := value.(InstanceAutokill)
		req := map[string]any{}
		if value.TimeMs > 0 {
			req["time_ms"] = uint64(value.TimeMs)
		}
		if value.NumRequests > 0 {
			req["num_requests"] = value.NumRequests
		}
		return platform.MutableInstancePropertyAutokill, req, nil
	case "vsock":
		return "vsock", value.(bool), nil
	case "roms":
		if op == patchOpDel {
			return platform.MutableInstancePropertyRoms, value.([]string), nil
		}
		roms := value.([]*InstanceRom)
		var reqRoms []map[string]any
		for _, rom := range roms {
			if (rom.PullPolicy != nil || len(rom.Headers) > 0) && rom.Image == "" {
				return zero, nil, fmt.Errorf("pull-policy= and headers= need image= in a ROM")
			}
			if rom.Image == "" && rom.Dir == "" {
				continue
			}

			reqRom := map[string]any{}
			if rom.Dir != "" {
				files, err := inlineFilesFromDir(ctx, rom.Dir)
				if err != nil {
					return zero, nil, fmt.Errorf("reading rom dir %q: %w", rom.Dir, err)
				}
				reqRom["files"] = files
			} else {
				reqRom["image"] = imageSource(rom.Image, rom.PullPolicy, rom.Headers)
			}
			if rom.Name != "" {
				reqRom["name"] = rom.Name
			}
			if rom.At != "" {
				reqRom["at"] = rom.At
			}
			reqRoms = append(reqRoms, reqRom)
		}
		return platform.MutableInstancePropertyRoms, reqRoms, nil
	case "plugins":
		if op == patchOpDel {
			return platform.MutableInstancePropertyPlugins, value.([]string), nil
		}
		plugins := value.([]*InstancePlugin)
		var reqPlugins []map[string]any
		for _, plugin := range plugins {
			if err := plugin.Validate(); err != nil {
				return zero, nil, err
			}

			reqPlugin := map[string]any{
				"name":  plugin.Name,
				"image": imageSource(plugin.Image, plugin.PullPolicy, plugin.Headers),
			}
			if plugin.Config != "" {
				reqPlugin["config"] = jsontext.Value(plugin.Config)
			}
			reqPlugins = append(reqPlugins, reqPlugin)
		}
		return platform.MutableInstancePropertyPlugins, reqPlugins, nil
	case "delete-lock":
		return platform.MutableInstancePropertyDeleteLock, value.(bool), nil
	default:
		return zero, nil, nil
	}
}

func (Instance) Create(ctx context.Context, fields []model.Field) ([]model.Model, error) {
	var req platform.CreateInstanceRequest
	var metro string
	var imageURL string
	var pullPolicy *platform.PullPolicy
	var headers map[string]string
	var autostart bool
	for key, field := range model.IterFields(fields) {
		if field.Create == nil || field.Create.Set == nil {
			continue
		}
		switch key.String() {
		case "name":
			name := field.Create.Set.(string)
			req.Name = &name
		case "node":
			req.Node = new(field.Create.Set.(string))
		case "tags":
			req.Tags = field.Create.Set.([]string)
		case "annotations":
			req.Annotations = field.Create.Set.(map[string]string)
		case "metro":
			metro = string(field.Create.Set.(LinkName[Metro]))
		case "image":
			if ref := field.Create.Set.(types.ImageRef); !ref.Reference().IsZero() {
				imageURL = ref.String()
			}
		case "pull-policy":
			pullPolicy = field.Create.Set.(*platform.PullPolicy)
		case "image-headers":
			headers = field.Create.Set.(map[string]string)
		case "type":
			req.Type = field.Create.Set.(*platform.InstanceType)
		case "runtime.entrypoint":
			req.Entrypoint = []string(field.Create.Set.(InstanceArgs))
		case "runtime.args":
			req.Args = []string(field.Create.Set.(InstanceArgs))
		case "runtime.workdir":
			if workdir := field.Create.Set.(string); workdir != "" {
				req.Workdir = &workdir
			}
		case "runtime.env":
			req.Env = field.Create.Set.(map[string]string)
		// A field comes before its subfields, so a bound that is already set
		// came from a range in --memory or --vcpus.
		case "resources.memory":
			mem := field.Create.Set.(InstanceMemory)
			if mem.Current != 0 || mem.Min == 0 && mem.Max == 0 {
				req.MemoryMb = new(int64(mem.Current))
			}
			if mem.Min != 0 {
				req.MinMemoryMb = new(int64(mem.Min))
			}
			if mem.Max != 0 {
				req.MaxMemoryMb = new(int64(mem.Max))
			}
		case "resources.memory.min":
			if req.MinMemoryMb != nil {
				return nil, fmt.Errorf("--min-memory cannot be used with a minimum in --memory")
			}
			req.MinMemoryMb = new(int64(field.Create.Set.(types.SizeMebibytes)))
		case "resources.memory.max":
			if req.MaxMemoryMb != nil {
				return nil, fmt.Errorf("--max-memory cannot be used with a maximum in --memory")
			}
			req.MaxMemoryMb = new(int64(field.Create.Set.(types.SizeMebibytes)))
		case "resources.vcpus":
			vcpus := field.Create.Set.(InstanceVCPUs)
			if vcpus.Current != 0 || vcpus.Min == 0 && vcpus.Max == 0 {
				req.Vcpus = new(int32(vcpus.Current))
			}
			if vcpus.Min != 0 {
				req.MinVcpus = new(int32(vcpus.Min))
			}
			if vcpus.Max != 0 {
				req.MaxVcpus = new(int32(vcpus.Max))
			}
		case "resources.vcpus.min":
			if req.MinVcpus != nil {
				return nil, fmt.Errorf("--min-vcpus cannot be used with a minimum in --vcpus")
			}
			req.MinVcpus = new(int32(field.Create.Set.(int)))
		case "resources.vcpus.max":
			if req.MaxVcpus != nil {
				return nil, fmt.Errorf("--max-vcpus cannot be used with a maximum in --vcpus")
			}
			req.MaxVcpus = new(int32(field.Create.Set.(int)))
		case "resources.gpus":
			gpus := int32(field.Create.Set.(int))
			req.Gpus = &gpus
		case "sched-priority":
			v := field.Create.Set.(*platform.SchedPriority)
			req.SchedPriority = v
		case "restart.policy":
			policy := platform.InstanceRestartPolicy(field.Create.Set.(string))
			req.RestartPolicy = &policy
		case "scale-to-zero":
			scale := field.Create.Set.(InstanceScaleToZero)
			req.ScaleToZero = &platform.CreateInstanceScaleToZero{}
			if scale.Policy != "" {
				req.ScaleToZero.Policy = new(platform.InstanceScaleToZeroPolicy(scale.Policy))
			}
			if scale.Stateful {
				req.ScaleToZero.Stateful = &scale.Stateful
			}
			if scale.CooldownTime > 0 {
				cooldown := int32(scale.CooldownTime)
				req.ScaleToZero.CooldownTimeMs = &cooldown
			}
			if scale.NotifyTime > 0 {
				notify := int32(scale.NotifyTime)
				req.ScaleToZero.NotifyTimeMs = &notify
			}
		case "autokill":
			autokill := field.Create.Set.(InstanceAutokill)
			if autokill.TimeMs > 0 || autokill.NumRequests > 0 {
				req.Autokill = &platform.CreateInstanceRequestAutokill{}
				if autokill.TimeMs > 0 {
					t := uint64(autokill.TimeMs)
					req.Autokill.TimeMs = &t
				}
				if autokill.NumRequests > 0 {
					n := autokill.NumRequests
					req.Autokill.NumRequests = &n
				}
			}
		case "volumes":
			for _, vol := range field.Create.Set.([]*InstanceVolume) {
				if vol.Metro != "" && vol.Metro != metro {
					return nil, fmt.Errorf("cannot create instance: metro mismatch between volume (%q) and instance (%q)", vol.Metro, metro)
				}
				reqVol := platform.CreateInstanceRequestVolume{
					At: vol.At,
				}
				if vol.UUID != "" {
					reqVol.Uuid = &vol.UUID
				}
				if vol.Name != "" {
					reqVol.Name = &vol.Name
				}
				if vol.Size > 0 {
					reqVol.SizeMb = new(uint64(vol.Size))
				}
				if vol.Readonly {
					reqVol.Readonly = &vol.Readonly
				}
				req.Volumes = append(req.Volumes, reqVol)
			}
		case "roms":
			for _, rom := range field.Create.Set.([]*InstanceRom) {
				sources := 0
				if rom.Image != "" {
					sources++
				}
				if rom.Dir != "" {
					sources++
				}
				if sources > 1 {
					return nil, fmt.Errorf("cannot specify more than one of image= or dir= for a ROM")
				}
				if sources == 0 {
					return nil, fmt.Errorf("must specify one of image= or dir= for a ROM")
				}
				if (rom.PullPolicy != nil || len(rom.Headers) > 0) && rom.Image == "" {
					return nil, fmt.Errorf("pull-policy= and headers= need image= in a ROM")
				}

				var reqRom platform.CreateInstanceRequestRom
				if rom.Dir != "" {
					files, err := inlineFilesFromDir(ctx, rom.Dir)
					if err != nil {
						return nil, fmt.Errorf("reading rom dir %q: %w", rom.Dir, err)
					}
					reqRom.Files = files
				} else {
					reqRom.Image = imageSource(rom.Image, rom.PullPolicy, rom.Headers)
				}
				if rom.Name != "" {
					reqRom.Name = rom.Name
				}
				if rom.At != "" {
					atJSON, _ := json.Marshal(rom.At)
					if reqRom.AdditionalProperties == nil {
						reqRom.AdditionalProperties = make(map[string]jsontext.Value)
					}
					reqRom.AdditionalProperties["at"] = jsontext.Value(atJSON)
				}
				req.Roms = append(req.Roms, reqRom)
			}
		case "plugins":
			for _, plugin := range field.Create.Set.([]*InstancePlugin) {
				if err := plugin.Validate(); err != nil {
					return nil, err
				}
				reqPlugin := platform.CreateInstanceRequestPlugin{
					Name:  plugin.Name,
					Image: imageSource(plugin.Image, plugin.PullPolicy, plugin.Headers),
				}
				if plugin.Config != "" {
					var config any = jsontext.Value(plugin.Config)
					reqPlugin.Config = &config
				}
				req.Plugins = append(req.Plugins, reqPlugin)
			}
		case "networks":
			for _, net := range field.Create.Set.([]*InstanceNetwork) {
				if err := net.Validate(); err != nil {
					return nil, err
				}
				reqNet := platform.CreateInstanceRequestNetworkInterface{
					Name:       ptr.NilIfZero(net.Name),
					TapName:    ptr.NilIfZero(net.TapName),
					Ip:         ptr.NilIfZero(net.IP),
					Mac:        ptr.NilIfZero(net.MAC),
					Autoconfig: net.Autoconfig,
				}
				if net.Relay != nil {
					reqNet.Relay = &platform.NetworkInterfaceRelay{
						Name:     ptr.NilIfZero(net.Relay.Name),
						Uuid:     ptr.NilIfZero(net.Relay.UUID),
						RelayDns: net.Relay.DNS,
					}
				}
				req.NetworkInterfaces = append(req.NetworkInterfaces, reqNet)
			}
		case "service":
			svc := field.Create.Set.(*InstanceService)
			if req.ServiceGroup == nil {
				req.ServiceGroup = &platform.CreateInstanceRequestServiceGroup{}
			}
			if svc.Metro != "" && svc.Metro != metro {
				return nil, fmt.Errorf("cannot create instance: metro mismatch between service (%q) and instance (%q)", svc.Metro, metro)
			}
			req.ServiceGroup.Name = ptr.NilIfZero(svc.Name)
			req.ServiceGroup.Uuid = ptr.NilIfZero(svc.UUID)
		case "service.services":
			services := field.Create.Set.([]*Service)
			if len(services) > 0 {
				if req.ServiceGroup == nil {
					req.ServiceGroup = &platform.CreateInstanceRequestServiceGroup{}
				}
				for _, svc := range services {
					req.ServiceGroup.Services = append(req.ServiceGroup.Services, svc.request())
				}
			}
		case "service.domains":
			domains := field.Create.Set.([]Domain)
			if len(domains) > 0 {
				if req.ServiceGroup == nil {
					req.ServiceGroup = &platform.CreateInstanceRequestServiceGroup{}
				}
				for _, domain := range domains {
					name := domain.Name
					if name == "" {
						name = domain.FQDN + "."
					}
					d := platform.CreateInstanceRequestDomain{
						Name: name,
					}
					if ref := domain.Certificate.Ref(); ref.Name != "" || ref.UUID != "" {
						d.Certificate = new(ref.NameOrUUID())
					}
					req.ServiceGroup.Domains = append(req.ServiceGroup.Domains, d)
				}
			}
		case "service.soft-limit":
			limit := field.Create.Set.(uint32)
			if limit > 0 {
				if req.ServiceGroup == nil {
					req.ServiceGroup = &platform.CreateInstanceRequestServiceGroup{}
				}
				req.ServiceGroup.SoftLimit = &limit
			}
		case "service.hard-limit":
			limit := field.Create.Set.(uint32)
			if limit > 0 {
				if req.ServiceGroup == nil {
					req.ServiceGroup = &platform.CreateInstanceRequestServiceGroup{}
				}
				req.ServiceGroup.HardLimit = &limit
			}
		case "autostart":
			autostart = field.Create.Set.(bool)
			req.Autostart = &autostart
		case "replicas":
			replicas := field.Create.Set.(int64)
			req.Replicas = &replicas
		case "features":
			features := field.Create.Set.([]string)
			for _, f := range features {
				req.Features = append(req.Features, platform.InstanceFeature(f))
			}
		case "vsock":
			vsock := field.Create.Set.(bool)
			dt, err := json.Marshal(vsock)
			if err != nil {
				return nil, err
			}
			if req.AdditionalProperties == nil {
				req.AdditionalProperties = make(map[string]jsontext.Value)
			}
			req.AdditionalProperties["vsock"] = jsontext.Value(dt)
		case "template":
			template := field.Create.Set.(string)
			key := multimetro.ParseKey(template)
			if key.Metro != "" && metro != "" && key.Metro != metro {
				return nil, fmt.Errorf("metro mismatch between template (%q) and volume (%q)", key.Metro, metro)
			}
			req.Template = &platform.CreateInstanceRequestTemplate{}
			if key.UUID != "" {
				req.Template.Uuid = &key.UUID
			} else if key.Name != "" {
				req.Template.Name = &key.Name
			} else {
				req.Template.Name = &template
			}
		case "branch":
			branch := field.Create.Set.(multimetro.Key)
			if branch.Metro != "" && branch.Metro != metro {
				return nil, fmt.Errorf("cannot create instance: metro mismatch between branch (%q) and instance (%q)", branch.Metro, metro)
			}
			req.BranchFrom = new(branch.Ref().NameOrUUID())
		case "checkpoint":
			cp := field.Create.Set.(multimetro.Key)
			if cp.Metro != "" && cp.Metro != metro {
				return nil, fmt.Errorf("cannot create instance: metro mismatch between checkpoint (%q) and instance (%q)", cp.Metro, metro)
			}
			req.Checkpoint = new(cp.Ref().NameOrUUID())
		}
	}

	if (pullPolicy != nil || len(headers) > 0) && imageURL == "" {
		return nil, fmt.Errorf("--pull-policy and --image-header need --image")
	}
	if imageURL != "" {
		req.Image = imageSource(imageURL, pullPolicy, headers)
	}

	// Validate that exactly one of image, template, branch, or checkpoint is provided
	sources := 0
	if req.Image != nil {
		sources++
	}
	if req.Template != nil {
		sources++
	}
	if req.BranchFrom != nil {
		sources++
	}
	if req.Checkpoint != nil {
		sources++
	}
	if sources == 0 {
		return nil, fmt.Errorf("either --image, --template, --branch, or --checkpoint must be specified")
	}
	if sources > 1 {
		return nil, fmt.Errorf("only one of --image, --template, --branch, or --checkpoint may be specified")
	}

	if req.Replicas != nil && *req.Replicas > 0 && slices.ContainsFunc(req.NetworkInterfaces, func(n platform.CreateInstanceRequestNetworkInterface) bool {
		return n.Name != nil || n.TapName != nil || n.Ip != nil || n.Mac != nil
	}) {
		return nil, fmt.Errorf("--replicas cannot be used with a --network that sets name, tap-name, ip or mac, because each replica needs its own")
	}

	if autostart {
		req.TimeoutS = new(int64(-1))
	}

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	createdData := make(map[string]createdResource[platform.Instance])
	keys, err := group.CollectMetro(ctx, g, metro, func(ctx context.Context, c multimetro.MetroClient) (multimetro.Keys, error) {
		log.G(ctx).Trace().Msg("creating instance")
		resp, err := timeouts.TryWithFallback(ctx, req, c.CreateInstance)
		_, err = timeouts.Tolerate(ctx, resp, err, "instance create did not complete in time")
		if err != nil && len(req.NetworkInterfaces) > 0 && strings.Contains(err.Error(), "Unknown member 'network_interfaces'") {
			return nil, fmt.Errorf("%w\nhint: --network needs the net_manager permission, contact support to enable it", err)
		}
		if resp == nil || resp.Data == nil || len(resp.Data.Instances) == 0 {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("no instances created")
		}
		created := make(multimetro.Keys, 0, len(resp.Data.Instances))
		var errs []error
		for _, instance := range resp.Data.Instances {
			name := cmp.Or(instance.Name, instance.Uuid)
			failed := instance.Status != nil && *instance.Status != platform.ResponseStatusSuccess
			// A UUID means the instance exists
			if instance.Uuid == "" && failed {
				message := ptr.ZeroIfNil(instance.Message)
				if message == "" {
					message = "unknown error"
				}
				errs = append(errs, fmt.Errorf("instance create failed for %s: %s", name, message))
				continue
			}
			if failed {
				log.G(ctx).Warn().
					Str("instance", name).
					Str("state", string(instance.State)).
					Str("reason", ptr.ZeroIfNil(instance.Message)).
					Msg("instance has not reached the running state yet")
			}
			key := multimetro.Key{
				Metro: c.Metro.Name,
				UUID:  instance.Uuid,
				Name:  instance.Name,
			}
			createdData[key.String()] = createdResource[platform.Instance]{data: instance, metro: c.Metro}
			created = append(created, key)
		}
		if err != nil {
			errs = []error{err}
		}
		if len(created) == 0 {
			return nil, errors.Join(errs...)
		}
		return created, errors.Join(errs...)
	})
	if err != nil && len(keys) == 0 {
		return nil, err
	}
	var errs []error
	if err != nil {
		errs = append(errs, err)
	}

	results, getErr := Instance{}.Get(ctx, keys.Strings())
	if refs, ok := multimetro.NotFoundRefs(getErr); ok {
		recovered, missing := recoverCreated(ctx, refs, createdData, Instance{}.load)
		results = append(results, recovered...)
		if len(missing) > 0 {
			errs = append(errs, multimetro.NotFound(group.ErrRefNotFound{Refs: missing}))
		}
	} else if getErr != nil {
		errs = append(errs, getErr)
	}
	return results, errors.Join(errs...)
}

func (Instance) Examples() map[cmd.CmdType][]kingkong.Example {
	return map[cmd.CmdType][]kingkong.Example{
		cmd.CmdTypeGraph: {
			{
				Description: "Graph the memory use of an instance",
				Commands:    []string{"unikraft instance graph web"},
			},
			{
				Description: "Graph the CPU and memory use of an instance",
				Commands:    []string{"unikraft instance graph web -p cpu,memory"},
			},
			{
				Description: "Compare the received bytes of two instances as sparklines",
				Commands:    []string{"unikraft instance graph web-1 web-2 -p rx --type spark"},
			},
			{
				Description: "Graph the CPU use every 5 seconds",
				Commands:    []string{"unikraft instance graph web -p cpu -i 5s"},
			},
			{
				Description: "Graph the memory use against the memory of the instance",
				Commands:    []string{"unikraft instance graph web -f metrics.rss -f resources.memory"},
			},
			{
				Description: "Graph the busy vCPUs from the raw CPU time",
				Commands:    []string{"unikraft instance graph web -f 'rate(metrics.cpu-time)'"},
			},
			{
				Description: "Graph the memory use as a percent of the memory",
				Commands:    []string{"unikraft instance graph web -p memory-percent"},
			},
			{
				Description: "Count the instances in each state",
				Commands:    []string{"unikraft instance graph -f state --type histogram"},
			},
			{
				Description: "Print 10 samples of the memory use as JSON",
				Commands:    []string{"unikraft instance graph web -p memory -n 10 -o json"},
			},
		},
		cmd.CmdTypeGet: {
			{
				Description: "Inspect an instance by name or UUID",
				Commands:    []string{"unikraft instance get demo-instance"},
			},
		},
		cmd.CmdTypeList: {
			{
				Description: "List instances across metros",
				Commands:    []string{"unikraft instance list"},
			},
		},
		cmd.CmdTypeCreate: {
			{
				Description: "Create a new instance",
				Commands: []string{
					// `unikraft instance create \
					//   --set name=demo-instance \
					//   --set metro=fra \
					//   --set image=nginx:latest \
					//   --set autostart=true \
					//   --set resources.memory=128 \
					//   --set resources.vcpus=1`,
					`unikraft instance create \
	  --name demo-instance \
	  --metro fra \
	  --image nginx:latest \
	  --autostart \
	  --memory 128 \
	  --vcpus 1`,
				},
			},
			{
				Description: "Create an instance from a template",
				Commands: []string{
					`unikraft instance create \
	  --name new-instance \
	  --metro fra \
	  --template my-template`,
				},
			},
			{
				Description: "Create an instance with a plugin",
				Commands: []string{
					`unikraft instance create \
	  --name demo-instance \
	  --metro fra \
	  --image nginx:latest \
	  --plugin name=sandbox,image=plugins/sandbox:latest`,
				},
			},
			{
				Description: "Create an instance with a configured plugin",
				Commands: []string{
					`unikraft instance create \
	  --name demo-instance \
	  --metro fra \
	  --image nginx:latest \
	  --plugin 'name=sandbox,image=plugins/sandbox:latest,config={"persist_path":"/data"}'`,
				},
			},
			{
				Description: "Replace every instance in a service group with a new image",
				Commands: []string{
					`unikraft instance create \
	  --metro fra \
	  --image my-app:v2 \
	  --service my-service \
	  --autostart \
	  --rollout`,
				},
			},
			{
				Description: "Roll a service group whose instances need sole access to their volume, and hold the new ones up for a minute first",
				Commands: []string{
					`unikraft instance create \
	  --metro fra \
	  --image my-db:v2 \
	  --service my-db \
	  --autostart \
	  --rollout=type=recreate,healthy-after=1m`,
				},
			},
			{
				Description: "Replace the app-web instances two at a time with ones that also carry a version tag",
				Commands: []string{
					`unikraft instance create \
	  --metro fra \
	  --image my-app:v2 \
	  --tag app-web \
	  --tag v2 \
	  --autostart \
	  --rollout=by=tags,target=app-web,batch=2`,
				},
			},
		},
		cmd.CmdTypeEdit: {
			{
				Description: "Resize instance memory",
				Commands: []string{
					// "unikraft instance edit demo-instance --set resources.memory=256",
					"unikraft instance edit demo-instance --memory 256",
				},
			},
			{
				Description: "Change the image and always pull it, even if the node has it cached",
				Commands: []string{
					"unikraft instance edit demo-instance --image my-app:v2 --pull-policy always",
				},
			},
			{
				Description: "Attach a ROM image to an instance",
				Commands: []string{
					`unikraft instance edit demo-instance \
	  --set roms=name=my-rom,image=myuser/my-rom:latest,at=/rom0`,
				},
			},
			{
				Description: "Add a ROM to an instance without replacing existing ones",
				Commands: []string{
					`unikraft instance edit demo-instance \
	  --add roms=name=mydata,dir=./mydata,at=/rom`,
				},
			},
			{
				Description: "Remove a ROM from an instance by name",
				Commands: []string{
					"unikraft instance edit demo-instance --del roms=my-rom",
				},
			},
			{
				Description: "Attach a volume to an instance",
				Commands: []string{
					"unikraft instance edit demo-instance --add volumes=my-vol:/data",
				},
			},
			{
				Description: "Detach a volume from an instance",
				Commands: []string{
					"unikraft instance edit demo-instance --del volumes=my-vol",
				},
			},
		},
		cmd.CmdTypeDelete: {
			{
				Description: "Delete an instance by name or UUID",
				Commands:    []string{"unikraft instance delete demo-instance"},
			},
		},
	}
}

type InstancesLogsCmd struct {
	Targets []string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instances to fetch logs for."`

	Prefix bool `help:"Prefix log lines with instance name." negatable:"" default:"true"`
	Tail   *int `help:"Number of lines to show from the end of the logs."`
	Follow bool `short:"f" help:"Follow log output until the instances stop."`
}

func (cmd InstancesLogsCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Fetch logs from an instance",
			Commands: []string{
				"unikraft instance logs my-instance",
			},
		},
		{
			Description: "Fetch the last 100 lines of logs from an instance",
			Commands: []string{
				"unikraft instance logs my-instance --tail 100",
			},
		},
		{
			Description: "Follow logs from an instance in real-time",
			Commands: []string{
				"unikraft instance logs my-instance --follow",
			},
		},
	}
}

func (cmd *InstancesLogsCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	found, err := Instance{}.Get(ctx, cmd.Targets)
	if err != nil {
		return err
	}

	l, err := newInstanceLogs(ctx, instanceKeys(found), cmd.Tail, cmd.Follow, cmd.Prefix)
	if err != nil {
		return err
	}
	defer l.Close()

	return l.Copy(stdio.Stdout)
}

type InstancesStartCmd struct {
	Targets []string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instances to start."`

	Follow bool `help:"Follow log output after starting, until the instances stop."`

	cmd.FormatOpts
}

func (cmd InstancesStartCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Start an instance",
			Commands: []string{
				"unikraft instance start demo-instance",
			},
		},
		{
			Description: "Start an instance and follow its logs",
			Commands: []string{
				"unikraft instance start demo-instance --follow",
			},
		},
	}
}

func (c *InstancesStartCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	keys := multimetro.ParseKeys(c.Targets)
	before, opErr := Instance{}.Get(ctx, keys.Strings())
	if opErr != nil && len(before) == 0 {
		return opErr
	}
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}

	var l *instanceLogs
	if c.Follow {
		l, err = newInstanceLogs(ctx, instanceKeys(before), new(0), true, true)
		if err != nil {
			return err
		}
		defer l.Close()
	}

	started, startErr := startInstances(ctx, g, keys)
	opErr = errors.Join(opErr, startErr)
	if len(started) == 0 {
		return opErr
	}

	updated, getErr := Instance{}.Get(ctx, started.Strings())
	opErr = errors.Join(opErr, getErr)
	if getErr != nil && len(updated) == 0 {
		return opErr
	}

	keySet := make(map[string]struct{}, len(started))
	for _, k := range started {
		keySet[k.Canonical()] = struct{}{}
	}
	before = slices.DeleteFunc(slices.Clone(before), func(r model.Model) bool {
		_, ok := keySet[r.Key().Canonical()]
		return !ok
	})
	updated = slices.DeleteFunc(slices.Clone(updated), func(r model.Model) bool {
		_, ok := keySet[r.Key().Canonical()]
		return !ok
	})

	diffErr := cmd.Diff(ctx, stdio.Stdout, c.FormatOpts, Instance{}, before, updated)
	if err := errors.Join(opErr, diffErr); err != nil {
		return err
	}
	if !c.Follow || len(started) == 0 {
		return nil
	}
	fmt.Fprintln(stdio.Stdout)

	return l.Copy(stdio.Stdout)
}

type InstancesStopCmd struct {
	Targets []string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instances to stop."`
	StopOpts

	cmd.FormatOpts
}

func (cmd InstancesStopCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Stop an instance",
			Commands: []string{
				"unikraft instance stop demo-instance",
			},
		},
		{
			Description: "Stop with a drain timeout",
			Commands: []string{
				"unikraft instance stop demo-instance --drain-timeout 30000",
			},
		},
		{
			Description: "Force stop an instance",
			Commands: []string{
				"unikraft instance stop demo-instance --force",
			},
		},
	}
}

func (c *InstancesStopCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	keys := multimetro.ParseKeys(c.Targets)
	before, opErr := Instance{}.Get(ctx, keys.Strings())
	if opErr != nil && len(before) == 0 {
		return opErr
	}
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	stopped, stopErr := stopInstances(ctx, g, keys, c.StopOpts)
	opErr = errors.Join(opErr, stopErr)
	if len(stopped) == 0 {
		return opErr
	}

	updated, getErr := Instance{}.Get(ctx, stopped.Strings())
	if getErr != nil {
		if _, ok := errors.AsType[model.ErrNotFound](getErr); !ok {
			opErr = errors.Join(opErr, getErr)
			if len(updated) == 0 {
				return opErr
			}
		}
	}

	keySet := make(map[string]struct{}, len(stopped))
	for _, k := range stopped {
		keySet[k.Canonical()] = struct{}{}
	}
	before = slices.DeleteFunc(slices.Clone(before), func(r model.Model) bool {
		_, ok := keySet[r.Key().Canonical()]
		return !ok
	})
	updated = slices.DeleteFunc(slices.Clone(updated), func(r model.Model) bool {
		_, ok := keySet[r.Key().Canonical()]
		return !ok
	})

	diffErr := cmd.Diff(ctx, stdio.Stdout, c.FormatOpts, Instance{}, before, updated)
	return errors.Join(opErr, diffErr)
}

type InstancesRestartCmd struct {
	Targets []string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instances to restart."`
	StopOpts

	Follow bool `help:"Follow log output after restarting, until the instances stop."`

	cmd.FormatOpts
}

func (cmd InstancesRestartCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Restart an instance",
			Commands: []string{
				"unikraft instance restart demo-instance",
			},
		},
		{
			Description: "Force restart an instance",
			Commands: []string{
				"unikraft instance restart demo-instance --force",
			},
		},
		{
			Description: "Restart an instance and follow its logs",
			Commands: []string{
				"unikraft instance restart demo-instance --follow",
			},
		},
	}
}

func (c *InstancesRestartCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	keys := multimetro.ParseKeys(c.Targets)
	before, opErr := Instance{}.Get(ctx, keys.Strings())
	if opErr != nil && len(before) == 0 {
		return opErr
	}
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}

	stopped, stopErr := stopInstances(ctx, g, keys, c.StopOpts)
	opErr = errors.Join(opErr, stopErr)
	if len(stopped) == 0 {
		return opErr
	}

	var l *instanceLogs
	if c.Follow {
		l, err = newInstanceLogs(ctx, stopped, new(0), true, true)
		if err != nil {
			return err
		}
		defer l.Close()
	}

	started, startErr := startInstances(ctx, g, stopped)
	if len(started) == 0 {
		if _, ok := errors.AsType[model.ErrNotFound](startErr); ok {
			return errors.Join(opErr, fmt.Errorf("cannot restart: instance(s) were deleted before they could be started (check if %q feature is enabled)", platform.InstanceFeatureDeleteOnStop))
		}
		opErr = errors.Join(opErr, startErr)
		return opErr
	}
	opErr = errors.Join(opErr, startErr)

	updated, getErr := Instance{}.Get(ctx, started.Strings())
	opErr = errors.Join(opErr, getErr)
	if getErr != nil && len(updated) == 0 {
		return opErr
	}

	keySet := make(map[string]struct{}, len(started))
	for _, k := range started {
		keySet[k.Canonical()] = struct{}{}
	}
	before = slices.DeleteFunc(slices.Clone(before), func(r model.Model) bool {
		_, ok := keySet[r.Key().Canonical()]
		return !ok
	})
	updated = slices.DeleteFunc(slices.Clone(updated), func(r model.Model) bool {
		_, ok := keySet[r.Key().Canonical()]
		return !ok
	})

	diffErr := cmd.Diff(ctx, stdio.Stdout, c.FormatOpts, Instance{}, before, updated)
	if err := errors.Join(opErr, diffErr); err != nil {
		return err
	}
	if !c.Follow || len(started) == 0 {
		return nil
	}
	fmt.Fprintln(stdio.Stdout)

	return l.Copy(stdio.Stdout)
}

// InstanceHistoryCmd shows the lineage of an instance.
type InstanceHistoryCmd struct {
	Targets []string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instances to show the lineage of."`

	InstanceHistoryOpts
}

func (cmd InstanceHistoryCmd) Help() string {
	return "Show the whole lineage tree of an instance: every instance, template and checkpoint in it." + lineageHelp
}

func (cmd InstanceHistoryCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Show the lineage of an instance",
			Commands:    []string{"unikraft instance history my-instance"},
		},
		{
			Description: "Show the lineage with the UUID of each node",
			Commands:    []string{"unikraft instance history my-instance -f +uuid"},
		},
		{
			Description: "Show the lineage as JSON",
			Commands:    []string{"unikraft instance history my-instance -o json"},
		},
	}
}

func (c *InstanceHistoryCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	found, err := Instance{}.Get(ctx, c.Targets)
	return runInstanceHistory(ctx, stdio, c.InstanceHistoryOpts, c.Targets, found, err)
}

type StopOpts struct {
	Force        bool             `help:"Force stop the instance immediately."`
	DrainTimeout types.DurationMS `help:"Timeout in milliseconds for draining connections before stopping." default:"-1"`
}

func (args *StopOpts) toReq(nameOrUUID platform.NameOrUUID) platform.StopInstancesRequestItem {
	req := platform.StopInstancesRequestItem{
		Uuid: nameOrUUID.Uuid,
		Name: nameOrUUID.Name,
	}
	if args.Force {
		req.Force = &args.Force
	}
	if args.DrainTimeout >= 0 {
		req.DrainTimeoutMs = new(int64(args.DrainTimeout))
	}
	return req
}

func startInstances(ctx context.Context, g *group.Group[multimetro.MetroClient], keys multimetro.Keys) (multimetro.Keys, error) {
	started, err := group.CollectRefsSlices(ctx, g, keys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) ([]multimetro.Key, group.Refs, error) {
		log.G(ctx).Trace().Msg("starting instances")
		reqs := make([]platform.StartInstancesRequestItem, 0, len(refs))
		for _, ref := range refs.NameOrUUIDs() {
			reqs = append(reqs, platform.StartInstancesRequestItem{
				Name:     ref.Name,
				Uuid:     ref.Uuid,
				TimeoutS: new(int64(-1)),
			})
		}
		resp, err := timeouts.TryWithFallback(ctx, reqs, c.StartInstances)
		timedOut, err := timeouts.Tolerate(ctx, resp, err, "instance start did not reach the running state in time")
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, nil, err
		}
		var started multimetro.Keys
		if resp == nil || resp.Data == nil {
			return nil, nil, nil
		}
		for _, instance := range resp.Data.Instances {
			if instance.Status != platform.ResponseStatusSuccess {
				if err != nil && !timedOut {
					continue
				}
				log.G(ctx).Warn().
					Str("instance", cmp.Or(instance.Name, instance.Uuid)).
					Str("state", instance.State).
					Msg("instance has not reached the running state yet")
			}
			started = append(started, multimetro.Key{
				Metro: c.Metro.Name,
				Name:  instance.Name,
				UUID:  instance.Uuid,
			})
		}
		return started, started.Refs(), nil
	})
	return multimetro.Keys(started), err
}

func stopInstances(ctx context.Context, g *group.Group[multimetro.MetroClient], keys multimetro.Keys, opts StopOpts) (multimetro.Keys, error) {
	stopped, err := group.CollectRefsSlices(ctx, g, keys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) ([]multimetro.Key, group.Refs, error) {
		log.G(ctx).Trace().Msg("stopping instances")
		reqs := make([]platform.StopInstancesRequestItem, 0, len(refs))
		for _, key := range refs {
			reqs = append(reqs, opts.toReq(key.NameOrUUID()))
		}
		resp, err := c.StopInstances(ctx, reqs)
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, nil, err
		}
		var stopped multimetro.Keys
		if resp == nil || resp.Data == nil {
			return nil, nil, nil
		}
		for _, instance := range resp.Data.Instances {
			if instance.Status == nil || *instance.Status != platform.ResponseStatusSuccess {
				continue
			}
			stopped = append(stopped, multimetro.Key{
				Metro: c.Metro.Name,
				Name:  instance.Name,
				UUID:  instance.Uuid,
			})
		}
		return stopped, stopped.Refs(), nil
	})
	return multimetro.Keys(stopped), err
}

type InstancesSuspendCmd struct {
	Targets      []string         `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Target instances to suspend."`
	DrainTimeout types.DurationMS `help:"Timeout in milliseconds for draining connections before suspending." default:"-1"`

	cmd.FormatOpts
}

func (cmd InstancesSuspendCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Suspend an instance",
			Commands: []string{
				"unikraft instance suspend demo-instance",
			},
		},
		{
			Description: "Suspend with a drain timeout",
			Commands: []string{
				"unikraft instance suspend demo-instance --drain-timeout 30000",
			},
		},
	}
}

func (c *InstancesSuspendCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	keys := multimetro.ParseKeys(c.Targets)
	before, opErr := Instance{}.Get(ctx, keys.Strings())
	if opErr != nil && len(before) == 0 {
		return opErr
	}
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	suspended, suspendErr := suspendInstances(ctx, g, keys, c.DrainTimeout)
	opErr = errors.Join(opErr, suspendErr)
	if len(suspended) == 0 {
		return opErr
	}

	updated, getErr := Instance{}.Get(ctx, suspended.Strings())
	opErr = errors.Join(opErr, getErr)
	if getErr != nil && len(updated) == 0 {
		return opErr
	}

	keySet := make(map[string]struct{}, len(suspended))
	for _, k := range suspended {
		keySet[k.Canonical()] = struct{}{}
	}
	before = slices.DeleteFunc(slices.Clone(before), func(r model.Model) bool {
		_, ok := keySet[r.Key().Canonical()]
		return !ok
	})
	updated = slices.DeleteFunc(slices.Clone(updated), func(r model.Model) bool {
		_, ok := keySet[r.Key().Canonical()]
		return !ok
	})

	diffErr := cmd.Diff(ctx, stdio.Stdout, c.FormatOpts, Instance{}, before, updated)
	return errors.Join(opErr, diffErr)
}

func suspendInstances(ctx context.Context, g *group.Group[multimetro.MetroClient], keys multimetro.Keys, drainTimeout types.DurationMS) (multimetro.Keys, error) {
	suspended, err := group.CollectRefsSlices(ctx, g, keys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) ([]multimetro.Key, group.Refs, error) {
		log.G(ctx).Trace().Msg("suspending instances")
		reqs := make([]platform.SuspendInstancesRequestItem, 0, len(refs))
		for _, ref := range refs {
			req := platform.SuspendInstancesRequestItem{
				Uuid: ref.NameOrUUID().Uuid,
				Name: ref.NameOrUUID().Name,
			}
			if drainTimeout >= 0 {
				req.DrainTimeoutMs = new(int64(drainTimeout))
			}
			reqs = append(reqs, req)
		}
		resp, err := c.SuspendInstances(ctx, reqs)
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, nil, err
		}
		var suspended multimetro.Keys
		if resp == nil || resp.Data == nil {
			return nil, nil, nil
		}
		for _, instance := range resp.Data.Instances {
			if instance.Status == nil || *instance.Status != platform.ResponseStatusSuccess {
				continue
			}
			suspended = append(suspended, multimetro.Key{
				Metro: c.Metro.Name,
				Name:  instance.Name,
				UUID:  instance.Uuid,
			})
		}
		return suspended, suspended.Refs(), nil
	})
	return multimetro.Keys(suspended), err
}

type InstancesTunnelCmd struct {
	Targets []string `arg:"" name:"target" min:"1" help:"Forwarding target(s) in the form [LOCAL_PORT:]<INSTANCE>:DEST_PORT[/TYPE]." placeholder:"<target>"`

	TunnelProxyPorts   []string `short:"p" name:"tunnel-proxy-port"   help:"Remote port(s) exposed by the tunnel service. When a single value is given it is used as the starting port for multiple targets." default:"4444" hidden:""`
	ProxyControlPort   uint     `short:"P" name:"tunnel-control-port" help:"Command-and-control port of the tunnel service." default:"4443" hidden:""`
	TunnelServiceImage string   `          name:"tunnel-image"        help:"Image to use for the tunnel service." default:"official/utils/tunnel:1.0" hidden:""`
}

func (InstancesTunnelCmd) Help() string {
	return heredoc.Docf(`
		Forward a local port to an unexposed instance through an intermediate
		TLS tunnel service.

		When you need to access an instance on Unikraft Cloud which is not
		publicly exposed to the internet, you can use the
		%[1]sunikraft instance tunnel%[1]s subcommand to forward from a local
		port to a port which the instance listens on.
	`, "`")
}

func (cmd InstancesTunnelCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Forward local port 8080 to instance \"nginx\" port 8080",
			Commands:    []string{"unikraft instance tunnel nginx:8080"},
		},
		{
			Description: "Forward local port 8333 to instance \"nginx\" port 8080",
			Commands:    []string{"unikraft instance tunnel 8333:nginx:8080"},
		},
		{
			Description: "Forward multiple ports from multiple instances",
			Commands:    []string{"unikraft instance tunnel 8080:my-instance1:8080/tcp 8443:my-instance2:8080/tcp"},
		},
		{
			Description: "Forward local port 8080 to instance \"my-instance1\" port 8080 on fra metro using TCP",
			Commands:    []string{"unikraft instance tunnel 8080:fra/my-instance1:8080/tcp"},
		},
		{
			Description: "Use a custom relay port to avoid collisions",
			Commands:    []string{"unikraft instance tunnel -p 5500 my-instance:8080"},
		},
	}
}
