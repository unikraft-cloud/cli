// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/x/log"

	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
)

// defaultMetro returns the metro if non-empty, otherwise falls back to the
// default metro from the current profile in the context.
func defaultMetro(ctx context.Context, metro string) string {
	if metro != "" {
		return metro
	}
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return ""
	}
	return profile.GetDefaultMetro()
}

// fieldsOf is model.FieldsFromStruct with a link field for m and each resource it references.
func fieldsOf(ctx context.Context, m any) ([]model.Field, error) {
	fields, err := model.FieldsFromStruct(m)
	if err != nil {
		return nil, err
	}
	owner, _ := m.(model.Hyperlinker)
	return addLinkFields(ctx, owner, fields), nil
}

func addLinkFields(ctx context.Context, scope model.Hyperlinker, fields []model.Field) []model.Field {
	pos := -1
	for i := range fields {
		field := &fields[i]
		field.Subfields = addLinkFields(ctx, field.HyperlinkScope(scope), field.Subfields)
		if field.Elem != nil {
			elem := *field.Elem
			elem.Subfields = addLinkFields(ctx, nil, slices.Clone(elem.Subfields))
			field.Elem = &elem
		}
		if field.Hyperlinked || pos >= 0 && field.Name == "uuid" {
			pos = i + 1
		}
	}
	if pos < 0 {
		return fields
	}
	link := ""
	if scope != nil {
		link = scope.Hyperlink(ctx)
	}
	return slices.Insert(fields, pos, model.Field{
		Name:      "link",
		Value:     link,
		Verbosity: model.FieldVerbosityHidden,
		Help:      "Link to the resource in the console.",
	})
}

func consoleLink(ctx context.Context, profile *config.Profile, path ...string) string {
	if profile == nil || profile.ControlPlane == "" {
		log.G(ctx).Trace().
			Strs("path", path).
			Msg("skipping console link: profile is not on Unikraft Cloud")
		return ""
	}
	if len(path) == 0 || slices.Contains(path, "") || profile.Organization == "" {
		log.G(ctx).Trace().
			Strs("path", path).
			Str("organization", profile.Organization).
			Msg("skipping console link: path or organization is missing")
		return ""
	}
	return "https://console.unikraft.cloud/org/" + profile.Organization + "/" + strings.Join(path, "/")
}

// matchRef finds the best input ref corresponding to a returned resource.
//
// The API response order is not guaranteed to align with request key order,
// and unsuccessful entries can be omitted. Because of that, indexing by the
// request position can bind the wrong key to a result.
//
// UUID matching is preferred globally (first pass) to avoid choosing a weaker
// name match when an exact UUID match exists later in refs.
func matchRef(refs group.Refs, name, uuid string) *group.Ref {
	if uuid != "" {
		for i := range refs {
			if refs[i].UUID != "" && refs[i].UUID == uuid {
				return &refs[i]
			}
		}
	}

	if name != "" {
		for i := range refs {
			if refs[i].Name != "" && refs[i].Name == name {
				return &refs[i]
			}
		}
	}

	return nil
}

// createdResource is what a create call reported about a resource, kept so it
// can still be shown if the resource is not yet visible to a listing.
type createdResource[T any] struct {
	data  T
	metro config.Metro
}

// recoverCreated builds resources for refs that a listing could not find but
// that a create call already reported. Refs with nothing to fall back on are
// returned unchanged.
func recoverCreated[R model.Model, T any](
	ctx context.Context,
	refs group.Refs,
	createdData map[string]createdResource[T],
	load func(*group.Ref, T, *config.Metro, *config.Profile) (R, error),
) ([]model.Model, group.Refs) {
	profile, err := config.G(ctx).CurrentProfile()
	if err != nil {
		return nil, refs
	}

	var recovered []model.Model
	var missing group.Refs
	for _, ref := range refs {
		key := multimetro.Key(ref).String()
		created, ok := createdData[key]
		if !ok {
			missing = append(missing, ref)
			continue
		}
		result, err := load(&ref, created.data, &created.metro, profile)
		if err != nil {
			missing = append(missing, ref)
			continue
		}
		log.G(ctx).Warn().
			Str("resource", key).
			Msg("not listed yet")
		recovered = append(recovered, result)
	}
	return recovered, missing
}

type patchOp string

const (
	patchOpSet patchOp = "set"
	patchOpAdd patchOp = "add"
	patchOpDel patchOp = "del"
)

type patchReq[P ~string] struct {
	Op    patchOp
	Prop  P
	Value any
}

func patchRequests[P ~string](fields []model.Field, specFor func(path string, op patchOp, value any) (P, any, error)) ([]patchReq[P], error) {
	var reqs []patchReq[P]
	addReq := func(op patchOp, path string, value any) error {
		if value == nil {
			return nil
		}
		prop, converted, err := specFor(path, op, value)
		if err != nil {
			return err
		}
		if converted == nil {
			return nil
		}
		// If the converted value is a map, try to merge it with an existing
		// patch for the same prop/op. This allows multiple fields to be
		// aggregated into a single patch request.
		if m, ok := converted.(map[string]any); ok {
			for i := range reqs {
				if reqs[i].Prop == prop && reqs[i].Op == op {
					if existing, ok := reqs[i].Value.(map[string]any); ok {
						maps.Copy(existing, m)
						return nil
					}
				}
			}
		}
		reqs = append(reqs, patchReq[P]{Op: op, Prop: prop, Value: converted})
		return nil
	}

	for key, field := range model.IterFields(fields) {
		if field.Edit == nil {
			continue
		}
		path := key.String()
		if err := addReq(patchOpSet, path, field.Edit.Set); err != nil {
			return nil, err
		}
		if err := addReq(patchOpAdd, path, field.Edit.Add); err != nil {
			return nil, err
		}
		if err := addReq(patchOpDel, path, field.Edit.Del); err != nil {
			return nil, err
		}
	}
	return reqs, nil
}

// setImageOptions moves the pull policy and headers in fields into the image patch.
func setImageOptions[P ~string](fields []model.Field, prop P, patches []patchReq[P]) ([]patchReq[P], error) {
	var policy *platform.PullPolicy
	if found := model.GetFieldByPath(fields, model.FieldPath{"pull-policy"}); len(found) > 0 && found[0].Edit != nil {
		policy, _ = found[0].Edit.Set.(*platform.PullPolicy)
	}
	var headers map[string]string
	if found := model.GetFieldByPath(fields, model.FieldPath{"image-headers"}); len(found) > 0 && found[0].Edit != nil {
		headers, _ = found[0].Edit.Set.(map[string]string)
	}
	if policy == nil && headers == nil {
		return patches, nil
	}
	i := slices.IndexFunc(patches, func(p patchReq[P]) bool {
		return p.Prop == prop && p.Op == patchOpSet
	})
	if i < 0 {
		return nil, fmt.Errorf("--pull-policy and --image-header need --image in the same edit")
	}
	url, ok := patches[i].Value.(string)
	if !ok {
		return nil, fmt.Errorf("unexpected image patch value %T", patches[i].Value)
	}
	patches[i].Value = imageSource(url, policy, headers)
	return patches, nil
}
