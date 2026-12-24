// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"bytes"
	"context"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"unikraft.com/cli/pkg/model"
)

type lazyListNode struct {
	Name  string `field:",long"`
	State string `field:",long"`
}

// lazyListModel has a list of nodes that loads only when it is shown.
type lazyListModel struct {
	nodes []lazyListNode
}

func (lazyListModel) Type() model.Type {
	return model.Type{Name: "metro", Names: "metros"}
}

func (lazyListModel) Key() model.Key {
	return model.StringKey("fra")
}

func (m lazyListModel) Raw() any {
	return m
}

func (m lazyListModel) Fields(context.Context) ([]model.Field, error) {
	fields, err := model.FieldsFromStruct(struct {
		Name  string         `field:",short"`
		Nodes []lazyListNode `field:",long,embed"`
	}{Name: "fra"})
	if err != nil {
		return nil, err
	}
	fields[1].ValueCallback = func(context.Context) (any, error) {
		return m.nodes, nil
	}
	return fields, nil
}

func TestPrintLazyList(t *testing.T) {
	nodes := []lazyListNode{
		{Name: "node-1", State: "ready"},
		{Name: "node-2", State: "draining"},
	}

	tests := []struct {
		name   string
		format PrinterType
		specs  []string
		nodes  []lazyListNode
		want   string
	}{
		{
			name:   "kv",
			format: PrinterTypeKeyValue,
			nodes:  nodes,
			want: `name:    fra
nodes:
- name:  node-1
  state: ready
- name:  node-2
  state: draining
`,
		},
		{
			name:   "kv without nodes",
			format: PrinterTypeKeyValue,
			want:   "name: fra\n",
		},
		{
			name:   "kv with node names",
			format: PrinterTypeKeyValue,
			specs:  []string{"nodes.*.name"},
			nodes:  nodes,
			want: `nodes:
- name: node-1
- name: node-2
`,
		},
		{
			name:   "table",
			format: PrinterTypeTable,
			specs:  []string{"+nodes"},
			nodes:  nodes,
			want: `NAME  NAME            STATE
fra   node-1, node-2  ready, draining
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := lazyListModel{nodes: tt.nodes}
			var out bytes.Buffer
			printer := Printer{Type: tt.format}
			require.NoError(t, printer.Print(t.Context(), &out, tt.specs, res, res))
			assert.Equal(t, tt.want, ansi.Strip(out.String()))
		})
	}
}
