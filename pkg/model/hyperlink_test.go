// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package model

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type HyperlinkRef struct {
	Name string `field:",short,hyperlink"`
	UUID string `field:",long"`
}

func (r HyperlinkRef) Link() (string, Key, bool) {
	return "ref", StringKey(r.Name), true
}

func (r HyperlinkRef) Hyperlink(context.Context) string {
	if r.Name == "" {
		return ""
	}
	return "https://example.com/refs/" + r.Name
}

type hyperlinkName string

func (n hyperlinkName) Link() (string, Key, bool) {
	return "zone", StringKey(string(n)), true
}

func (n hyperlinkName) Hyperlink(context.Context) string {
	return "https://example.com/zones/" + string(n)
}

type hyperlinkModel struct {
	Zone  hyperlinkName `field:",short"`
	Name  string        `field:",short,hyperlink"`
	Owner struct {
		HyperlinkRef
		Role string `field:",short"`
	} `field:",embed"`
	Backup struct {
		HyperlinkRef
	} `field:",embed"`
	Disks []struct {
		HyperlinkRef
		At string `field:",short"`
	} `field:",embed"`
	Limits struct {
		Name string `field:",short"`
	}
}

func (m hyperlinkModel) Hyperlink(context.Context) string {
	return "https://example.com/models/" + m.Name
}

func TestIterHyperlinks(t *testing.T) {
	m := hyperlinkModel{Zone: "fra", Name: "web"}
	m.Owner.Name, m.Owner.Role = "alice", "admin"
	m.Disks = append(m.Disks, struct {
		HyperlinkRef
		At string `field:",short"`
	}{HyperlinkRef{Name: "data"}, "/data"})
	m.Limits.Name = "default"

	fields, err := FieldsFromStruct(m)
	require.NoError(t, err)

	for path, want := range map[string][]string{
		"zone":           {"https://example.com/zones/fra"},
		"name":           {"https://example.com/models/web"},
		"owner.name":     {"https://example.com/refs/alice"},
		"owner.role":     {""},
		"backup.name":    {""},
		"disks.*.name":   {"https://example.com/refs/data"},
		"disks.*.at":     {""},
		"limits.name":    {""},
		"disks":          {"", "", "https://example.com/refs/data", "", ""},
		"does-not-exist": nil,
	} {
		var got []string
		for _, link := range IterHyperlinks(m, fields, ParseFieldPath(path)) {
			if link == nil {
				got = append(got, "")
				continue
			}
			got = append(got, link.Hyperlink(t.Context()))
		}
		assert.Equal(t, want, got, path)
	}
}

func TestIterHyperlinksWithoutOwner(t *testing.T) {
	m := hyperlinkModel{Name: "web"}
	m.Owner.Name = "alice"

	fields, err := FieldsFromStruct(m)
	require.NoError(t, err)

	links := func(path string) []Hyperlinker {
		var got []Hyperlinker
		for _, link := range IterHyperlinks(nil, fields, ParseFieldPath(path)) {
			got = append(got, link)
		}
		return got
	}
	assert.Equal(t, []Hyperlinker{nil}, links("name"))
	require.Len(t, links("owner.name"), 1)
	assert.Equal(t, "https://example.com/refs/alice", links("owner.name")[0].Hyperlink(t.Context()))
}
