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
	"io"
	"slices"
	"strings"
	"time"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/cloud/sdk/platform/timeouts"
	"unikraft.com/x/log"

	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/internal/rollout"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	"unikraft.com/cli/pkg/model/value"
	xstdio "unikraft.com/x/stdio"
)

// InstanceRollout holds the options of a rollout.
type InstanceRollout struct {
	Type         InstanceRolloutMode     `name:"type" json:"type,omitempty"`
	By           InstanceRolloutSelector `name:"by" json:"by,omitempty"`
	Target       []string                `name:"target" json:"target,omitempty"`
	Batch        int                     `name:"batch" json:"batch,omitempty"`
	HealthyAfter types.DurationS         `name:"healthy-after" json:"healthy-after,omitempty"`
	DrainTimeout *types.DurationMS       `name:"drain-timeout" json:"drain-timeout,omitempty"`
}

// UnmarshalText reads the rollout options as <key>=<value> pairs or as JSON.
func (r *InstanceRollout) UnmarshalText(data []byte) error {
	type rolloutAlias InstanceRollout
	parsed, err := value.Parse[rolloutAlias]([]string{string(data)})
	if err != nil {
		return err
	}
	if parsed.HealthyAfter < 0 {
		return fmt.Errorf("rollout healthy-after cannot be negative")
	}
	if parsed.DrainTimeout != nil && *parsed.DrainTimeout < 0 {
		return fmt.Errorf("rollout drain-timeout cannot be negative")
	}
	if parsed.Batch < 0 {
		return fmt.Errorf("rollout batch cannot be negative")
	}
	if parsed.Batch != 0 && parsed.Type == RolloutRecreate {
		return fmt.Errorf("rollout batch cannot be used with %q", RolloutRecreate)
	}
	parsed.Target = slices.DeleteFunc(parsed.Target, func(t string) bool { return t == "" })
	*r = InstanceRollout(parsed)
	return nil
}

// InstanceRolloutMode is how a rollout swaps the old instances for the new.
type InstanceRolloutMode string

const (
	// RolloutRolling means the new instances replace the old ones a batch at a time.
	RolloutRolling InstanceRolloutMode = "rolling"
	// RolloutRecreate means the old instances stop before the new ones start.
	RolloutRecreate InstanceRolloutMode = "recreate"
)

// UnmarshalText reads a rollout type and refuses an unknown one.
func (m *InstanceRolloutMode) UnmarshalText(data []byte) error {
	switch mode := InstanceRolloutMode(data); mode {
	case RolloutRolling, RolloutRecreate:
		*m = mode
		return nil
	}
	return fmt.Errorf("unknown rollout type %q, want %q or %q", data, RolloutRolling, RolloutRecreate)
}

// InstanceRolloutSelector is the field of the new instance that selects the old set.
type InstanceRolloutSelector string

const (
	// RolloutByService selects the instances in the service group of the new one.
	RolloutByService InstanceRolloutSelector = "service"
	// RolloutByTags selects the instances in the service group of the new one
	// that have every tag of it.
	RolloutByTags InstanceRolloutSelector = "tags"
)

// UnmarshalText reads a rollout selector and refuses an unknown one.
func (b *InstanceRolloutSelector) UnmarshalText(data []byte) error {
	switch by := InstanceRolloutSelector(data); by {
	case RolloutByService, RolloutByTags:
		*b = by
		return nil
	}
	return fmt.Errorf("unknown rollout by %q, want %q or %q", data, RolloutByService, RolloutByTags)
}

// rolloutPollInterval is how long a rollout leaves between two reads.
const rolloutPollInterval = 2 * time.Second

// rolloutDrainTimeout is how long an instance drains its connections before
// a rollout stops it, when the rollout sets no drain-timeout.
const rolloutDrainTimeout = types.DurationMS(30_000)

// runRollout replaces every instance the rollout selects with a new one, and
// deletes the old set once the new one runs.
func (c *InstanceCreateCmd) runRollout(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) ([]model.Model, error) {
	opts := *c.Rollout
	opts.Type = cmp.Or(opts.Type, RolloutRolling)
	opts.By = cmp.Or(opts.By, RolloutByService)
	opts.Batch = cmp.Or(opts.Batch, 1)

	fields, err := c.CreateFields(ctx)
	if err != nil {
		return nil, err
	}
	var metro string
	var svc *InstanceService
	var tags []string
	named, replicas, autostart := false, false, false
	for key, field := range model.IterFields(fields) {
		if field.Create == nil || field.Create.Set == nil {
			continue
		}
		switch key.String() {
		case "metro":
			metro = string(field.Create.Set.(LinkName[Metro]))
		case "name":
			named = true
		case "replicas":
			replicas = true
		case "autostart":
			autostart = field.Create.Set.(bool)
		case "service":
			svc = field.Create.Set.(*InstanceService)
		case "tags":
			tags = field.Create.Set.([]string)
		}
	}
	if named {
		return nil, fmt.Errorf("--name cannot be used with --rollout")
	}
	if replicas {
		return nil, fmt.Errorf("--replicas cannot be used with --rollout")
	}
	if !autostart {
		return nil, fmt.Errorf("--rollout requires --autostart")
	}
	var groups []ServiceGroup
	var old []Instance
	selected := strings.Join(tags, ",")
	switch opts.By {
	case RolloutByService:
		if svc == nil || (svc.Name == "" && svc.UUID == "") {
			return nil, fmt.Errorf("--rollout requires an existing service group")
		}
		selected = cmp.Or(strings.Join(opts.Target, ","), svc.Name, svc.UUID)
		groups, old, err = rolloutTargetService(ctx, metro, svc, opts.Target)
	case RolloutByTags:
		if len(tags) == 0 {
			return nil, fmt.Errorf("--rollout=by=tags requires --tag")
		}
		for _, tag := range opts.Target {
			if !slices.Contains(tags, tag) {
				return nil, fmt.Errorf("rollout target %q is not a tag of the new instance", tag)
			}
		}
		if len(opts.Target) > 0 {
			tags = opts.Target
			selected = strings.Join(tags, ",")
		}
		groups, old, err = rolloutTargetTags(ctx, metro, svc, tags)
	}
	if err != nil {
		if !c.DryRun {
			return nil, err
		}
		log.G(ctx).Warn().Err(err).
			Msg("cannot read the instances to replace, replaced instances not shown")
	}
	old = slices.DeleteFunc(old, func(inst Instance) bool { return partition.Missing(inst) })
	for _, svcGroup := range groups {
		if svcGroup.Autoscale {
			return nil, fmt.Errorf("autoscaling enabled, can't rollout service group %q", cmp.Or(svcGroup.Name, svcGroup.UUID))
		}
	}
	if err == nil && len(old) == 0 {
		log.G(ctx).Info().
			Str(string(opts.By), selected).
			Msg("no instances to replace, creating without a rollout")
		return c.Create(ctx, stdio, partition, fields)
	}
	oldKeys := make(multimetro.Keys, len(old))
	for i, inst := range old {
		oldKeys[i] = inst.key
	}

	var running, stopped multimetro.Keys
	for _, inst := range old {
		state := platform.InstanceState(inst.State)
		transient := state == platform.InstanceStateDraining || state == platform.InstanceStateStopping
		notByUser := state == platform.InstanceStateStopped && inst.Stop.Origin != "" && inst.Stop.Origin != "user"
		if inst.State.IsRunning() || transient || notByUser {
			running = append(running, inst.key)
		} else {
			stopped = append(stopped, inst.key)
		}
	}
	if len(stopped) > 0 {
		log.G(ctx).Warn().
			Strs("instances", stopped.Strings()).
			Msg("the rollout contains stopped instances, so their new instances stay stopped")
	}

	healthyAfter := time.Duration(opts.HealthyAfter) * time.Second
	drain := *cmp.Or(opts.DrainTimeout, new(rolloutDrainTimeout))
	var strategy rollout.Strategy = rollout.Rolling{Batch: opts.Batch, HealthyAfter: healthyAfter}
	first := min(opts.Batch, len(oldKeys))
	if opts.Type == RolloutRecreate {
		strategy = rollout.Recreate{HealthyAfter: healthyAfter}
		first = len(oldKeys)
	}
	fieldsFor := func(n int) []model.Field {
		batch := slices.Clone(fields)
		for i, field := range batch {
			if field.Name == "autostart" && field.Create != nil {
				create := *field.Create
				create.Set = false
				batch[i].Create = &create
			}
		}
		if n > 1 {
			batch = append(batch, model.Field{Name: "replicas", Create: &model.Patch{Set: int64(n - 1)}})
		}
		return batch
	}

	if c.DryRun {
		patches := fieldsFor(first)
		if len(oldKeys) > 0 {
			patches = append(patches, model.Field{Name: "replaces", Create: &model.Patch{Set: oldKeys.Strings()}})
		}
		return nil, cmd.PrintPatches(stdio.Stdout, patches, true)
	}

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	log.G(ctx).Info().
		Str(string(opts.By), selected).
		Str("mode", string(opts.Type)).
		Int("instances", len(oldKeys)).
		Strs("replaces", oldKeys.Strings()).
		Msg("rolling out")

	quiet := stdio
	quiet.Stdout = io.Discard
	var created []*instanceSet
	done, err := strategy.Apply(ctx,
		&instanceSet{g: g, partition: partition, drain: drain, keys: oldKeys, running: running},
		func(ctx context.Context, replaces rollout.Set) (rollout.Set, error) {
			old := replaces.(*instanceSet)
			n := len(old.keys)
			res, err := c.Create(ctx, quiet, partition, fieldsFor(n))
			set := &instanceSet{g: g, partition: partition, drain: drain}
			for _, r := range res {
				set.keys = append(set.keys, r.(Instance).key)
			}
			set.running = set.keys[:min(len(old.running), len(set.keys))]
			created = append(created, set)
			if err == nil && len(res) < n {
				err = fmt.Errorf("rollout created %d of %d instances", len(res), n)
			}
			return set, err
		})
	if !done {
		return nil, err
	}
	var keys multimetro.Keys
	for _, set := range created {
		keys = append(keys, set.keys...)
	}
	results, readErr := (Instance{}).Get(ctx, keys.ByUUID())
	err = errors.Join(err, readErr)
	printed := make([]model.Model, 0, len(results))
	for _, r := range results {
		inst := r.(Instance)
		inst.key.Display = ""
		printed = append(printed, inst)
	}
	if printErr := c.Output.WithDefault(cmd.PrinterTypeKeyValue).Print(ctx, stdio.Stdout, c.Field, Instance{}, printed...); printErr != nil {
		return printed, errors.Join(err, printErr)
	}
	return printed, err
}

// rolloutTargetService reads back the service group whose instances a rollout
// replaces, and those instances. Each target must name that group.
func rolloutTargetService(ctx context.Context, metro string, svc *InstanceService, targets []string) ([]ServiceGroup, []Instance, error) {
	key := serviceGroupKey(svc, metro)
	results, err := (ServiceGroup{}).Get(ctx, []string{key})
	if err != nil {
		return nil, nil, fmt.Errorf("looking up service group %q: %w", key, err)
	}
	if len(results) == 0 {
		return nil, nil, fmt.Errorf("service group %q not found", key)
	}
	svcGroup := results[0].(ServiceGroup)
	for _, target := range targets {
		link, err := ParseLink[ServiceGroup]([]byte(target))
		if err != nil {
			return nil, nil, err
		}
		named := (link.UUID != "" && link.UUID == svcGroup.UUID) || (link.Name != "" && link.Name == svcGroup.Name)
		if !named || (link.Metro != "" && link.Metro != string(svcGroup.Metro)) {
			return nil, nil, fmt.Errorf("rollout target %q is not a service of the new instance", target)
		}
	}

	keys := make(multimetro.Keys, 0, len(svcGroup.Instances))
	for _, inst := range svcGroup.Instances {
		key := multimetro.Key{
			Metro: cmp.Or(inst.Metro, string(svcGroup.Metro)),
			Name:  inst.Name,
			UUID:  inst.UUID,
		}
		if key.Name == "" && key.UUID == "" {
			continue
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return []ServiceGroup{svcGroup}, nil, nil
	}
	results, err = (Instance{}).Get(ctx, keys.Strings())
	if err != nil {
		return nil, nil, fmt.Errorf("reading the instances of service group %q: %w", svcGroup.Name, err)
	}
	old := make([]Instance, len(results))
	for i, r := range results {
		old[i] = r.(Instance)
	}
	return []ServiceGroup{svcGroup}, old, nil
}

// rolloutTargetTags reads back the service group of the new instance, and the
// instances in it that have every tag. Without a group, it reads those in none.
func rolloutTargetTags(ctx context.Context, metro string, svc *InstanceService, tags []string) ([]ServiceGroup, []Instance, error) {
	if metro == "" {
		return nil, nil, fmt.Errorf("--rollout=by=tags requires --metro")
	}
	var groups []ServiceGroup
	var svcUUID string
	if svc != nil && (svc.Name != "" || svc.UUID != "") {
		key := serviceGroupKey(svc, metro)
		results, err := (ServiceGroup{}).Get(ctx, []string{key})
		if err != nil {
			return nil, nil, fmt.Errorf("looking up service group %q: %w", key, err)
		}
		if len(results) == 0 {
			return nil, nil, fmt.Errorf("service group %q not found", key)
		}
		groups = []ServiceGroup{results[0].(ServiceGroup)}
		svcUUID = groups[0].UUID
	}
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, nil, err
	}
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return nil, nil, err
	}
	old, err := group.CollectMetro(ctx, g, metro, func(ctx context.Context, c multimetro.MetroClient) ([]Instance, error) {
		resp, err := c.GetInstances(ctx, nil, platform.GetInstancesOpts{Details: new(true), Tags: tags})
		if err != nil {
			return nil, err
		}
		if resp == nil || resp.Data == nil {
			return nil, nil
		}
		var found []Instance
		for _, instance := range resp.Data.Instances {
			inst, err := Instance{}.load(nil, instance, &c.Metro, profile)
			if err != nil {
				return nil, err
			}
			missing := slices.ContainsFunc(tags, func(tag string) bool {
				return !slices.Contains(inst.Tags, tag)
			})
			var instSvcUUID string
			if inst.Service != nil {
				instSvcUUID = inst.Service.UUID
			}
			if !missing && instSvcUUID == svcUUID {
				found = append(found, inst)
			}
		}
		return found, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("listing the instances with tags %s: %w", strings.Join(tags, ","), err)
	}
	return groups, old, nil
}

// serviceGroupKey keys the service group a link names, by its UUID when the
// link has one.
func serviceGroupKey(link *InstanceService, metro string) string {
	key := multimetro.Key{Metro: cmp.Or(link.Metro, metro), UUID: link.UUID}
	if link.UUID == "" {
		key.Name = link.Name
	}
	return key.Canonical()
}

// instanceSet is a set of instances that a rollout acts on. Start and Up act
// only on the running instances, and Stop counts a gone instance as stopped.
type instanceSet struct {
	g         *group.Group[multimetro.MetroClient]
	partition *model.Partition
	drain     types.DurationMS
	keys      multimetro.Keys
	running   multimetro.Keys
	seen      map[string]bool
	restarts  map[string]int
}

func (s *instanceSet) Len() int {
	return len(s.keys)
}

func (s *instanceSet) Take(n int) (rollout.Set, rollout.Set) {
	n = min(n, len(s.keys))
	batch := &instanceSet{g: s.g, partition: s.partition, drain: s.drain, keys: s.keys[:n:n]}
	rest := &instanceSet{g: s.g, partition: s.partition, drain: s.drain, keys: s.keys[n:]}
	for _, key := range s.running {
		if slices.Contains(batch.keys, key) {
			batch.running = append(batch.running, key)
		} else {
			rest.running = append(rest.running, key)
		}
	}
	return batch, rest
}

func (s *instanceSet) Names() []string {
	return s.keys.Strings()
}

func (s *instanceSet) Start(ctx context.Context) error {
	if len(s.running) == 0 {
		return nil
	}
	_, err := startInstances(ctx, s.g, s.running)
	return err
}

// Stop drains the connections of the instances before they stop.
func (s *instanceSet) Stop(ctx context.Context) error {
	pending := s.keys
	_, err := stopInstances(ctx, s.g, s.keys, StopOpts{DrainTimeout: s.drain})
	if refs, ok := multimetro.NotFoundRefs(err); ok {
		log.G(ctx).Warn().
			Strs("instances", refs.Strings()).
			Msg("the instances are gone, so they count as stopped")
		pending = withoutRefs(pending, refs)
	} else if err != nil {
		return err
	}
	state := platform.InstanceStateStopped
	ask := func(ctx context.Context, keys multimetro.Keys) error {
		return group.DoRefs(ctx, s.g, keys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
			log.G(ctx).Trace().Str("state", string(state)).Msg("waiting for instances")
			reqs := make([]platform.WaitInstancesRequestItem, 0, len(refs))
			for _, ref := range refs.NameOrUUIDs() {
				reqs = append(reqs, platform.WaitInstancesRequestItem{
					Name:     ref.Name,
					Uuid:     ref.Uuid,
					State:    &state,
					TimeoutS: new(int64(-1)),
				})
			}
			resp, err := timeouts.TryWithFallback(ctx, reqs, func(ctx context.Context, reqs []platform.WaitInstancesRequestItem) (*platform.Response[platform.WaitInstancesResponseData], error) {
				return c.WaitInstances(ctx, reqs, platform.WaitInstancesOpts{})
			})
			if _, err := timeouts.Tolerate(ctx, resp, err, "instances did not reach the state in time"); err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
				return nil, err
			}
			if resp == nil || resp.Data == nil {
				return nil, nil
			}
			var waited group.Refs
			for _, instance := range resp.Data.Instances {
				if instance.Error != nil && platform.APIHTTPError(*instance.Error) == platform.APIHTTPErrorNotFound {
					i := slices.IndexFunc(refs, func(ref group.Ref) bool {
						return cmp.Or(ref.UUID, ref.Name) == cmp.Or(instance.Uuid, instance.Name)
					})
					if i >= 0 {
						log.G(ctx).Warn().
							Str("instance", refs[i].String()).
							Msg("the instance is gone, so it counts as stopped")
						waited = append(waited, refs[i])
					}
					continue
				}
				if instance.State != state {
					log.G(ctx).Trace().
						Str("instance", cmp.Or(instance.Name, instance.Uuid)).
						Str("state", string(instance.State)).
						Msgf("instance is not %s yet", state)
					continue
				}
				waited = append(waited, group.Ref{
					Metro: c.Metro.Name,
					Name:  instance.Name,
					UUID:  instance.Uuid,
				})
			}
			return waited, nil
		})
	}

	for {
		err := ask(ctx, pending)
		refs, ok := multimetro.NotFoundRefs(err)
		if err == nil || !ok {
			return err
		}
		pending = make(multimetro.Keys, 0, len(refs))
		for _, ref := range refs {
			pending = append(pending, multimetro.Key(ref))
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(rolloutPollInterval):
		}
	}
}

func (s *instanceSet) Up(ctx context.Context) error {
	if len(s.running) == 0 {
		return nil
	}
	if s.seen == nil {
		s.seen = make(map[string]bool, len(s.running))
	}
	var last []Instance
	for {
		results, err := (Instance{}).Get(ctx, s.running.ByUUID())
		notFoundRefs, ok := multimetro.NotFoundRefs(err)
		if err != nil && !ok {
			return err
		}
		last = make([]Instance, 0, len(results))
		var pending, failed []error
		for _, r := range results {
			inst := r.(Instance)
			s.seen[inst.UUID] = true
			if inst.Name != "" {
				s.seen[inst.Name] = true
			}
			last = append(last, inst)
			name := cmp.Or(inst.Name, inst.UUID)
			switch platform.InstanceState(inst.State) {
			case platform.InstanceStateRunning, platform.InstanceStateStandby:
			case platform.InstanceStateStarting:
				pending = append(pending, fmt.Errorf("instance %s is %s", name, inst.State))
			default:
				failed = append(failed, fmt.Errorf("instance %s is %s, not running", name, inst.State))
			}
		}
		for _, ref := range notFoundRefs {
			name := cmp.Or(ref.Name, ref.UUID)
			if (ref.UUID != "" && s.seen[ref.UUID]) || (ref.Name != "" && s.seen[ref.Name]) {
				failed = append(failed, fmt.Errorf("instance %s was deleted", name))
				continue
			}
			pending = append(pending, fmt.Errorf("instance %s is not listed yet", name))
		}
		if len(failed) > 0 {
			return errors.Join(failed...)
		}
		if len(pending) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return errors.Join(pending...)
		case <-time.After(rolloutPollInterval):
		}
	}

	var restarted []error
	for _, inst := range last {
		if count, ok := s.restarts[inst.UUID]; ok && inst.Restart.RestartCount > count {
			restarted = append(restarted, fmt.Errorf("instance %s restarted", cmp.Or(inst.Name, inst.UUID)))
		}
	}
	s.restarts = make(map[string]int, len(last))
	for _, inst := range last {
		s.restarts[inst.UUID] = inst.Restart.RestartCount
	}
	return errors.Join(restarted...)
}

func (s *instanceSet) Delete(ctx context.Context) error {
	if len(s.keys) == 0 {
		return nil
	}
	err := s.partition.WrapDeletable(Instance{}).Delete(ctx, s.keys.ByUUID())
	if err == nil {
		return nil
	}
	var left []string
	results, getErr := (Instance{}).Get(ctx, s.keys.ByUUID())
	if _, ok := errors.AsType[model.ErrNotFound](getErr); getErr == nil || ok {
		for _, r := range results {
			inst := r.(Instance)
			left = append(left, cmp.Or(inst.Name, inst.UUID))
		}
	} else {
		left = s.keys.Strings()
	}
	if len(left) == 0 {
		log.G(ctx).Warn().Err(err).
			Msg("the instances are gone, but their delete reported an error")
		return nil
	}
	return fmt.Errorf("%s still exist: %w", strings.Join(left, " "), err)
}

// withoutRefs returns the keys that none of refs names.
func withoutRefs(keys multimetro.Keys, refs group.Refs) multimetro.Keys {
	return slices.DeleteFunc(slices.Clone(keys), func(key multimetro.Key) bool {
		return slices.ContainsFunc(refs, func(ref group.Ref) bool {
			return cmp.Or(ref.UUID, ref.Name) == cmp.Or(key.UUID, key.Name)
		})
	})
}
