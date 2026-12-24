// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package model_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	modelt "unikraft.com/cli/internal/model/testing"
	"unikraft.com/cli/pkg/model"
)

func TestGetFromListable(t *testing.T) {
	ctx := modelt.WithTestEnv(t.Context(), &modelt.TestEnv{Store: modelt.BaseTestStore()})

	found, err := model.GetFromListable(ctx, modelt.TestModel{}, []string{"test2"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "test2", found[0].Key().String())

	found, err = model.GetFromListable(ctx, modelt.TestModel{}, []string{"test1", "nope"})
	require.Len(t, found, 1)
	assert.Equal(t, "test1", found[0].Key().String())
	notFound, ok := errors.AsType[model.ErrNotFound](err)
	require.True(t, ok)
	assert.Equal(t, []model.Key{model.StringKey("nope")}, notFound.Keys)
}

func TestResolveFieldsLazyList(t *testing.T) {
	type node struct {
		Name string `field:",long"`
	}

	tests := []struct {
		target string
		want   int
	}{
		{target: "nodes.1.name", want: 2},
		{target: "*.*.name", want: 2},
		{target: "other.1.name", want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			fields, err := model.FieldsFromStruct(struct {
				Name  string `field:",short"`
				Nodes []node `field:",long,embed"`
			}{})
			require.NoError(t, err)
			fields[1].ValueCallback = func(context.Context) (any, error) {
				return []node{{Name: "node-1"}, {Name: "node-2"}}, nil
			}

			err = model.ResolveFields(t.Context(), fields, []model.FieldPath{model.ParseFieldPath(tt.target)})
			require.NoError(t, err)
			assert.Len(t, fields[1].Subfields, tt.want)
		})
	}
}
