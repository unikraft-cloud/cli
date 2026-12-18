// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2025, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"
	"unikraft.com/x/ptr"

	"unikraft.com/cli/internal/mirror"
	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	"unikraft.com/cli/pkg/model/value"
	xstdio "unikraft.com/x/stdio"
)

type ServicesCmd struct {
	cmd.ModelCmd[ServiceGroup]
	cmd.GettableModelCmd[ServiceGroup]
	cmd.WaitableModelCmd[ServiceGroup]
	cmd.ListableModelCmd[ServiceGroup]

	Delete ServiceDeleteCmd                 `cmd:"" help:"Remove a ${name}." aliases:"rm,remove"`
	Create cmd.ModelCreateCmd[ServiceGroup] `cmd:"" help:"Create a service group."`
	Edit   cmd.ModelEditCmd[ServiceGroup]   `cmd:"" help:"Edit a service group."`
}

type ServiceDeleteCmd struct {
	cmd.ModelBulkRemoveCmd[ServiceGroup]

	Drain        bool             `xor:"empty" short:"D" help:"Stop the instances in the ${name}, which drains their connections, then delete them and the ${name}. Cannot be used with --all or --filter."`
	DrainTimeout types.DurationMS `help:"Time each instance gets to finish its connections before --drain stops it. 0 to not drain." default:"30s"`
	WaitEmpty    bool             `xor:"empty" help:"Wait for the ${name} to have no instances before removing it. Waits with no limit unless --timeout is set. Cannot be used with --all or --filter."`
}

// Run deletes the service groups. With Drain or WaitEmpty, it deletes each
// group when it has no instances, and finds the groups by UUID.
func (c *ServiceDeleteCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	if !c.Drain && !c.WaitEmpty {
		return c.ModelBulkRemoveCmd.Run(ctx, stdio, partition)
	}
	if c.All || len(c.Filter) > 0 {
		return fmt.Errorf("--drain and --wait-empty cannot be used with --all or --filter")
	}
	if len(c.Targets) == 0 {
		return fmt.Errorf("no resources specified for deletion")
	}
	if c.Drain && c.DrainTimeout < 0 {
		return fmt.Errorf("--drain-timeout cannot be negative")
	}

	r := partition.WrapDeletable(ServiceGroup{})
	found, err := r.Get(ctx, c.Targets)
	if err != nil {
		return err
	}
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}

	pending := make(map[string]ServiceGroup, len(found))
	for _, m := range found {
		sg := m.(ServiceGroup)
		if sg.Autoscale {
			return fmt.Errorf("autoscaling enabled, can't empty service group %q", cmp.Or(sg.Name, sg.UUID))
		}
		pending[multimetro.Key{Metro: sg.key.Metro, UUID: sg.UUID}.String()] = sg
	}

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	var deleted []model.Model
	var errs []error
	waiting := make(map[string]int, len(pending))
	for {
		current, err := ServiceGroup{}.Get(ctx, slices.Sorted(maps.Keys(pending)))
		if _, ok := errors.AsType[model.ErrNotFound](err); err != nil && !ok {
			return errors.Join(append(errs, err)...)
		}
		instances := make(map[string]multimetro.Keys, len(current))
		for _, m := range current {
			sg := m.(ServiceGroup)
			key := multimetro.Key{Metro: sg.key.Metro, UUID: sg.UUID}.String()
			instances[key] = multimetro.Keys{}
			for _, instance := range sg.ServiceGroup.Instances {
				instances[key] = append(instances[key], multimetro.Key{Metro: sg.key.Metro, Name: instance.Name, UUID: instance.Uuid})
			}
		}

		for _, key := range slices.Sorted(maps.Keys(pending)) {
			sg := pending[key]
			name := cmp.Or(sg.Name, sg.UUID)
			keys, exists := instances[key]
			switch {
			case !exists:
				deleted = append(deleted, sg)
			case len(keys) == 0:
				if err := r.Delete(ctx, []string{key}); err != nil {
					errs = append(errs, fmt.Errorf("service group %q: %w", name, err))
				} else {
					deleted = append(deleted, sg)
				}
			case c.Drain:
				log.G(ctx).Info().
					Str("service", name).
					Strs("instances", keys.Strings()).
					Msg("draining and deleting instances")
				set := &instanceSet{g: g, partition: partition, drain: c.DrainTimeout, keys: keys}
				err := set.Stop(ctx)
				if err == nil {
					err = set.Delete(ctx)
				}
				if err == nil {
					continue
				}
				errs = append(errs, fmt.Errorf("service group %q: %w", name, err))
			default:
				if waiting[key] != len(keys) {
					waiting[key] = len(keys)
					log.G(ctx).Info().
						Str("service", name).
						Strs("instances", keys.Strings()).
						Msg("waiting for instances to leave")
				}
				continue
			}
			delete(pending, key)
		}
		if len(pending) == 0 {
			break
		}

		select {
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		case <-ticker.C:
		}
	}

	printErr := c.Output.
		WithDefault(cmd.PrinterTypeQuiet).
		Print(ctx, stdio.Stdout, []string(c.Field), ServiceGroup{}, deleted...)
	return errors.Join(append(errs, printErr)...)
}

type ServiceGroup struct {
	Metro LinkName[Metro] `field:"metro,short" create:"set,required" flag:"metro" help:"Metro to create in. Defaults to the profile's default metro." placeholder:"metro" example:"fra,sfo"`
	Name  string          `mirror:"service_group.name" field:",short" create:"set" flag:"name" help:"Service group name. Generated when omitted." placeholder:"name"`
	UUID  string          `mirror:"service_group.uuid" field:",long" help:"Unique identifier assigned at creation."`
	Node  string          `mirror:"service_group.node" field:",long" create:"set" flag:"node" help:"Node to place the service group on." placeholder:"node"`

	Persistent bool `mirror:"service_group.persistent" field:",long" help:"False while the group belongs to the instance that created it inline and is deleted with it. Turns true once another instance joins or autoscale is enabled."`
	Autoscale  bool `mirror:"service_group.autoscale" field:",short" help:"Whether autoscale is enabled for the group."`

	Limits struct {
		Soft uint64 `mirror:"service_group.soft_limit" field:",long" create:"set" edit:"set" flag:"soft-limit" help:"Concurrent requests per instance before the load balancer wakes a standby instance of the group. Between 1 and 65535, defaults to 1 on create." placeholder:"n" example:"1,5"`
		Hard uint64 `mirror:"service_group.hard_limit" field:",long" create:"set" edit:"set" flag:"hard-limit" help:"Maximum concurrent requests per instance, at least the soft limit. Between 1 and 65535, defaults to 65535 on create. Excess requests go to another instance or fail." placeholder:"n" example:"10,100"`
	} `help:"Concurrent request limits per instance, used for load balancing."`

	Autokill Autokill `field:",embed" mirror:"service_group.autokill" create:"set" edit:"set" flag:"autokill" type:"jason" help:"Autokill options.\n  time: time the group must stay without instances before it is deleted, such as 5m, 0 disables" placeholder:"<key>=<value>" example:"time=5m"`

	Timestamps struct {
		Created types.RelativeTime `mirror:"service_group.created_at" field:",short" help:"Creation time."`
	} `help:"Lifecycle timestamps."`

	Domains []Domain `mirror:"service_group.domains" field:",embed" create:"set" edit:"set,add,del" flag:"domain" type:"jason" sep:"none" help:"Domain for the group.\n  myapp: a bare label becomes a subdomain of the metro\n  example.com: a dotted name is a custom domain, with a certificate issued automatically unless given as fqdn=example.com,certificate=my-cert" placeholder:"fqdn" example:"example.com,myapp"`

	Instances []struct {
		Link[Instance]
	} `mirror:"service_group.instances" help:"Instances in the group."`

	Services []*Service `mirror:"service_group.services" field:",embed" create:"set,required" edit:"set,add,del" flag:"service" type:"jason" sep:"none" help:"Published port as SOURCE:DESTINATION[/OPTIONS][@IP], with options joined by +. TCP port 80 must use http, port 443 http+tls, and any other port tls only. UDP ports take no handlers and need an IP.\n  http: load balance per HTTP request instead of per TCP connection\n  tls: terminate TLS at the platform\n  redirect: redirect HTTP on port 80 to HTTPS, as in 80:443/http+redirect\n  tcp: publish a TCP port, the default\n  udp: publish a UDP port instead of TCP, as in 53:53/udp@203.0.113.10\n  @IP: public IP assigned to you on the group's node" placeholder:"<src>:<dest>[/<options>][@<ip>]" example:"443:8080/http+tls,80:443/http+redirect,53:53/udp@203.0.113.10"`

	ServiceGroup platform.ServiceGroup `field:"-" json:"service_group"`

	key multimetro.Key
}

type Service struct {
	Source      uint32                       `mirror:"port" json:"source" field:",short" help:"Public port."`
	Destination uint32                       `mirror:"destination_port" json:"destination" field:",short" help:"Port the instance listens on."`
	Protocol    platform.ServiceProtocol     `mirror:"protocol" json:"protocol,omitempty" field:",short" help:"Transport protocol: tcp or udp."`
	IP          string                       `mirror:"ip" json:"ip,omitempty" field:",short" help:"Public IP address the port listens on. Required for udp."`
	Handlers    []platform.ConnectionHandler `mirror:"handlers" json:"handlers" field:",short" help:"Connection handlers: http, tls, redirect."`
}

// MarshalText writes SOURCE:DESTINATION[/OPTIONS][@IP]. It does not write
// the default tcp protocol.
func (s *Service) MarshalText() ([]byte, error) {
	var opts []string
	if s.Protocol != "" && s.Protocol != platform.ServiceProtocolTcp {
		opts = append(opts, string(s.Protocol))
	}
	for _, handler := range s.Handlers {
		opts = append(opts, string(handler))
	}
	text := fmt.Appendf(nil, "%d:%d", s.Source, s.Destination)
	if len(opts) > 0 {
		text = fmt.Appendf(text, "/%s", strings.Join(opts, "+"))
	}
	if s.IP != "" {
		text = fmt.Appendf(text, "@%s", s.IP)
	}
	return text, nil
}

// request returns the API form of the service.
func (s *Service) request() platform.Service {
	return platform.Service{
		Port:            s.Source,
		DestinationPort: &s.Destination,
		Protocol:        ptr.NilIfZero(s.Protocol),
		Ip:              ptr.NilIfZero(s.IP),
		Handlers:        s.Handlers,
	}
}

// MarshalJSON outputs the struct form (not the short text form).
// This takes precedence over MarshalText for JSON/YAML serialization.
func (s *Service) MarshalJSON() ([]byte, error) {
	type serviceJSON Service // alias to avoid recursion
	return json.Marshal((*serviceJSON)(s))
}

// UnmarshalJSON parses both the struct form and the short text form.
// This takes precedence over UnmarshalText for JSON/YAML deserialization.
func (s *Service) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return s.UnmarshalText([]byte(text))
	}
	type serviceJSON Service // alias to avoid recursion
	return json.Unmarshal(data, (*serviceJSON)(s))
}

func (s *Service) UnmarshalText(text []byte) error {
	str, ip, hasIP := strings.Cut(string(text), "@")
	if hasIP {
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			return fmt.Errorf("invalid IP address: %w", err)
		}
		s.IP = addr.String()
	}

	ports, opts, _ := strings.Cut(str, "/")
	src, dest, ok := strings.Cut(ports, ":")
	if !ok {
		return fmt.Errorf("invalid service format, expected SOURCE:DESTINATION[/OPTIONS][@IP]")
	}

	srcPort, err := strconv.Atoi(src)
	if err != nil {
		return fmt.Errorf("invalid source port: %w", err)
	}
	s.Source = uint32(srcPort)

	destPort, err := strconv.Atoi(dest)
	if err != nil {
		return fmt.Errorf("invalid destination port: %w", err)
	}
	s.Destination = uint32(destPort)

	if opts != "" {
		for opt := range strings.SplitSeq(opts, "+") {
			if !strings.EqualFold(opt, "tcp") && !strings.EqualFold(opt, "udp") {
				s.Handlers = append(s.Handlers, platform.ConnectionHandler(opt))
				continue
			}
			if s.Protocol != "" {
				return fmt.Errorf("protocol given more than once")
			}
			s.Protocol = platform.ServiceProtocol(strings.ToLower(opt))
		}
	}

	return nil
}

type Domain struct {
	// TODO: consolidate these and make easier to parse
	FQDN string `name:"fqdn" json:"fqdn" mirror:"fqdn" field:",short" help:"Fully qualified domain name."`
	Name string `name:"name" json:"name,omitempty" field:"-"` // field:"-" excludes from field system, name:"name" allows --set parsing

	Certificate TextLink[Certificate] `name:"certificate" json:"certificate,omitzero" mirror:"certificate" field:",embed" help:"Certificate serving the domain."`
}

func (d *Domain) UnmarshalText(text []byte) error {
	str := strings.TrimSpace(string(text))
	if str == "" {
		return nil
	}

	if strings.Contains(str, "=") {
		type domainAlias Domain
		parsed, err := value.Parse[domainAlias]([]string{str})
		if err != nil {
			return err
		}
		*d = Domain(parsed)
		return nil
	}

	if trimmed, ok := strings.CutSuffix(str, "."); ok {
		d.FQDN = trimmed
		return nil
	}

	if strings.Contains(str, ".") {
		d.FQDN = str
		return nil
	}

	d.Name = str
	return nil
}

func (d Domain) createRequest() platform.CreateInstanceRequestDomain {
	name := d.Name
	if name == "" {
		name = d.FQDN + "."
	}
	req := platform.CreateInstanceRequestDomain{Name: name}
	if ref := d.Certificate.Ref(); ref.Name != "" || ref.UUID != "" {
		req.Certificate = new(ref.NameOrUUID())
	}
	return req
}

func (d *Domain) UnmarshalJSON(data []byte) error {
	if len(data) != 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		return d.UnmarshalText([]byte(text))
	}
	type domainJSON Domain
	return json.Unmarshal(data, (*domainJSON)(d))
}

func (ServiceGroup) Type() model.Type {
	return model.Type{
		Name:  "service",
		Names: "services",
	}
}

func (s ServiceGroup) Key() model.Key {
	return s.key
}

func (s ServiceGroup) Raw() any {
	return s.ServiceGroup
}

func (s ServiceGroup) Fields(ctx context.Context) ([]model.Field, error) {
	s.Metro = LinkName[Metro](defaultMetro(ctx, string(s.Metro)))
	result, err := model.FieldsFromStruct(s)
	if err != nil {
		return nil, err
	}
	profile, _ := config.G(ctx).CurrentProfile()
	result = linkToConsole(ctx, result, profile, "services", string(s.Metro), s.Name)
	return result, nil
}

func (ServiceGroup) List(ctx context.Context) ([]model.Model, error) {
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	return group.CollectAllSlices(ctx, g, func(ctx context.Context, c multimetro.MetroClient) ([]model.Model, error) {
		log.G(ctx).Trace().Msg("listing service groups")
		resp, err := c.GetServiceGroups(ctx, nil, platform.GetServiceGroupsOpts{Details: new(true)})
		if err != nil {
			return nil, err
		}
		var results []model.Model
		var errs []error
		if resp == nil || resp.Data == nil {
			return nil, nil
		}
		for _, serviceGroup := range resp.Data.ServiceGroups {
			result, err := ServiceGroup{}.load(nil, serviceGroup, &c.Metro)
			if err != nil {
				errs = append(errs, err)
			}
			results = append(results, result)
		}
		return results, errors.Join(errs...)
	})
}

func (ServiceGroup) Get(ctx context.Context, keys []string) ([]model.Model, error) {
	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	return group.CollectRefsSlices(ctx, g, multimetro.ParseKeys(keys).Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) ([]model.Model, group.Refs, error) {
		log.G(ctx).Trace().Msg("getting service groups")
		resp, err := c.GetServiceGroups(ctx, refs.NameOrUUIDs(), platform.GetServiceGroupsOpts{Details: new(true)})
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, nil, err
		}
		var found []group.Ref
		var results []model.Model
		var errs []error
		if resp == nil || resp.Data == nil {
			return nil, nil, nil
		}
		for _, serviceGroup := range resp.Data.ServiceGroups {
			if serviceGroup.Status == nil || *serviceGroup.Status != platform.ResponseStatusSuccess {
				continue
			}

			matchedRef := matchRef(refs, serviceGroup.Name, serviceGroup.Uuid)
			result, err := ServiceGroup{}.load(matchedRef, serviceGroup, &c.Metro)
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

func (ServiceGroup) load(ref *group.Ref, serviceGroup platform.ServiceGroup, metro *config.Metro) (ServiceGroup, error) {
	if ref == nil {
		ref = &group.Ref{
			Metro: metro.Name,
			Name:  serviceGroup.Name,
			UUID:  serviceGroup.Uuid,
		}
	} else {
		ref.Metro = cmp.Or(ref.Metro, metro.Name)
		ref.Name = cmp.Or(ref.Name, serviceGroup.Name)
		ref.UUID = cmp.Or(ref.UUID, serviceGroup.Uuid)
	}

	result := ServiceGroup{
		ServiceGroup: serviceGroup,
		Metro:        LinkName[Metro](metro.Name),
		key:          multimetro.Key(*ref),
	}
	err := mirror.Mirror(result, &result)
	if err != nil {
		return ServiceGroup{}, fmt.Errorf("could not mirror service group data: %w", err)
	}
	return result, nil
}

func (ServiceGroup) Delete(ctx context.Context, keys []string) error {
	parsedKeys := multimetro.ParseKeys(keys)

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	return group.DoRefs(ctx, g, parsedKeys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
		log.G(ctx).Trace().Msg("deleting service groups")
		_, err := c.DeleteServiceGroups(ctx, refs.NameOrUUIDs())
		if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
			return nil, err
		}
		return refs, nil
	})
}

func (ServiceGroup) Create(ctx context.Context, fields []model.Field) ([]model.Model, error) {
	var req platform.CreateServiceGroupRequest
	var metro string
	for key, field := range model.IterFields(fields) {
		if field.Create != nil && field.Create.Set != nil {
			switch key.String() {
			case "metro":
				metro = string(field.Create.Set.(LinkName[Metro]))
			case "name":
				name := field.Create.Set.(string)
				req.Name = &name
			case "node":
				req.Node = new(field.Create.Set.(string))
			case "limits.soft":
				limit := field.Create.Set.(uint64)
				req.SoftLimit = &limit
			case "limits.hard":
				limit := field.Create.Set.(uint64)
				req.HardLimit = &limit
			case "autokill":
				autokill := field.Create.Set.(Autokill)
				if autokill.TimeMs > 0 {
					t := uint64(autokill.TimeMs)
					req.Autokill = &platform.CreateServiceGroupRequestAutokill{TimeMs: &t}
				}
			case "domains":
				for _, domain := range field.Create.Set.([]Domain) {
					name := domain.Name
					if name == "" {
						name = domain.FQDN + "."
					}
					d := platform.CreateServiceGroupRequestDomain{
						Name: name,
					}
					if ref := domain.Certificate.Ref(); ref.Name != "" || ref.UUID != "" {
						d.Certificate = new(ref.NameOrUUID())
					}
					req.Domains = append(req.Domains, d)
				}
			case "services":
				for _, svc := range field.Create.Set.([]*Service) {
					req.Services = append(req.Services, svc.request())
				}
			}
		}
	}

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := group.CollectMetro(ctx, g, metro, func(ctx context.Context, c multimetro.MetroClient) (multimetro.Keys, error) {
		log.G(ctx).Trace().Msg("creating service group")
		resp, err := c.CreateServiceGroup(ctx, req)
		if err != nil {
			return nil, err
		}
		if resp == nil || resp.Data == nil || len(resp.Data.ServiceGroups) == 0 {
			return nil, fmt.Errorf("no service groups created")
		}
		created := make(multimetro.Keys, 0, len(resp.Data.ServiceGroups))
		for _, group := range resp.Data.ServiceGroups {
			key := multimetro.Key{
				Metro: c.Metro.Name,
				UUID:  group.Uuid,
				Name:  group.Name,
			}
			created = append(created, key)
		}
		return created, nil
	})
	if err != nil {
		return nil, err
	}
	results, err := ServiceGroup{}.Get(ctx, keys.Strings())
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (ServiceGroup) Edit(ctx context.Context, key string, fields []model.Field) error {
	parsedKeys := multimetro.ParseKeys([]string{key})
	patches, err := patchRequests(fields, serviceGroupPatchSpec)
	if err != nil {
		return err
	}

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	return group.DoRefs(ctx, g, parsedKeys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
		reqs := make([]platform.UpdateServiceGroupsRequestItem, 0, len(refs)*len(patches))
		for _, ref := range refs {
			for _, patch := range patches {
				req := platform.UpdateServiceGroupsRequestItem{
					Op:    new(platform.MutableServiceGroupOperation(patch.Op)),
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
		log.G(ctx).Trace().Msg("updating service group")
		_, err := c.UpdateServiceGroups(ctx, reqs)
		if err != nil {
			if platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
				return nil, nil
			}
			return nil, err
		}
		return refs, nil
	})
}

func (ServiceGroup) Examples() map[cmd.CmdType][]kingkong.Example {
	return map[cmd.CmdType][]kingkong.Example{
		cmd.CmdTypeGet: {
			{
				Description: "Inspect a service group by name or UUID",
				Commands:    []string{"unikraft service get demo-service"},
			},
		},
		cmd.CmdTypeList: {
			{
				Description: "List all service groups",
				Commands:    []string{"unikraft service list"},
			},
		},
		cmd.CmdTypeCreate: {
			{
				Description: "Create a new service group",
				Commands: []string{
					// `unikraft service create \
					//   --set name=demo-service \
					//   --set metro=fra \
					//   --set domains=demo \
					//   --set services=443:8080/tls+http`,
					`unikraft service create \
	--name demo-service \
	--metro fra \
	--domain demo \
	--service 443:8080/tls+http`,
				},
			},
			{
				Description: "Create a service group with a UDP port on a dedicated IP",
				Commands: []string{
					`unikraft service create \
	--name dns \
	--metro fra \
	--service 53:53/udp@203.0.113.10`,
				},
			},
		},
		cmd.CmdTypeEdit: {
			{
				Description: "Add a new service port",
				Commands: []string{
					// "unikraft service edit demo-service --add services=8443:8080/tls",
					"unikraft service edit demo-service --service 8443:8080/tls",
				},
			},
		},
		cmd.CmdTypeDelete: {
			{
				Description: "Delete a service group by name or UUID",
				Commands:    []string{"unikraft service delete demo-service"},
			},
			{
				Description: "Drain and delete the instances of a service group, then delete it",
				Commands:    []string{"unikraft service delete demo-service --drain"},
			},
			{
				Description: "Delete a service group once its instances are gone",
				Commands:    []string{"unikraft service delete demo-service --wait-empty"},
			},
		},
	}
}

func serviceGroupPatchSpec(path string, _ patchOp, value any) (platform.MutableServiceGroupProperty, any, error) {
	var zero platform.MutableServiceGroupProperty
	switch path {
	case "limits.soft":
		return platform.MutableServiceGroupPropertySoftLimit, value.(uint64), nil
	case "limits.hard":
		return platform.MutableServiceGroupPropertyHardLimit, value.(uint64), nil
	case "autokill":
		autokill := value.(Autokill)
		req := map[string]any{}
		if autokill.TimeMs > 0 {
			req["time_ms"] = uint64(autokill.TimeMs)
		}
		return platform.MutableServiceGroupPropertyAutokill, req, nil
	case "domains":
		nvalue := []platform.CreateServiceGroupRequestDomain{}
		for _, domain := range value.([]Domain) {
			name := domain.Name
			if name == "" {
				name = domain.FQDN + "."
			}
			d := platform.CreateServiceGroupRequestDomain{
				Name: name,
			}
			if ref := domain.Certificate.Ref(); ref.Name != "" || ref.UUID != "" {
				d.Certificate = new(ref.NameOrUUID())
			}
			nvalue = append(nvalue, d)
		}
		return platform.MutableServiceGroupPropertyDomains, nvalue, nil
	case "services":
		nvalue := []platform.Service{}
		for _, svc := range value.([]*Service) {
			nvalue = append(nvalue, svc.request())
		}
		return platform.MutableServiceGroupPropertyServices, nvalue, nil
	default:
		return zero, nil, nil
	}
}
