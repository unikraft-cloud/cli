// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"time"

	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/value"
)

// GraphSample is a row of "graph --output".
type GraphSample struct {
	Time GraphTime `field:"time,short" json:"time"`
	// Metro and UUID are the fields of the resource with these names.
	Metro  string     `field:",short" json:"metro,omitempty"`
	Target string     `field:",short" json:"target"`
	Field  string     `field:",short" json:"field"`
	Value  GraphValue `field:",short,keepzero" json:"value"`
	Unit   string     `field:",short" json:"unit"`
	UUID   string     `field:"uuid,long" json:"uuid,omitempty"`
	// Resource is the key of the resource.
	Resource string `field:"key,long" json:"key"`
}

func (GraphSample) Type() model.Type {
	return model.Type{
		Name:  "graph-sample",
		Names: "graph-samples",
	}
}

func (s GraphSample) Key() model.Key {
	return model.StringKey(s.Resource)
}

func (s GraphSample) Raw() any {
	return s
}

func (s GraphSample) Fields(ctx context.Context) ([]model.Field, error) {
	return model.FieldsFromStruct(s)
}

// GraphTime is the time of a sample.
type GraphTime time.Time

func (t GraphTime) MarshalText() ([]byte, error) {
	return []byte(time.Time(t).Format(time.RFC3339Nano)), nil
}

// String is the text of "--output template", the same as in JSON.
func (t GraphTime) String() string {
	return time.Time(t).Format(time.RFC3339Nano)
}

func (t GraphTime) Render(value.RenderOpts) (string, error) {
	return time.Time(t).Format(time.RFC3339), nil
}

// GraphValue is the value of a sample: a number, a text, or none. None is
// null in JSON and "-" in a table.
type GraphValue struct {
	v    *float64
	text string
}

// NewGraphValue returns the value of a sample that has a number.
func NewGraphValue(v float64) GraphValue {
	return GraphValue{v: &v}
}

// NewGraphText returns the value of a sample that has a text.
func NewGraphText(text string) GraphValue {
	return GraphValue{text: text}
}

func (v GraphValue) MarshalJSON() ([]byte, error) {
	switch {
	case v.text != "":
		return json.Marshal(v.text)
	case v.v == nil:
		return []byte("null"), nil
	}
	return json.Marshal(*v.v)
}

// String is the text of "--output template", "-" for no value.
func (v GraphValue) String() string {
	switch {
	case v.text != "":
		return v.text
	case v.v == nil:
		return "-"
	}
	return strconv.FormatFloat(*v.v, 'f', -1, 64)
}

func (v GraphValue) Render(value.RenderOpts) (string, error) {
	if v.v == nil {
		return v.String(), nil
	}
	f := *v.v
	if f == 0 {
		return "0", nil
	}
	// Three decimals, or three significant digits below 1.
	prec := 3
	if a := math.Abs(f); a < 1 {
		prec = 2 - int(math.Floor(math.Log10(a)))
	}
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'f', prec, 64), 64)
	return strconv.FormatFloat(rounded, 'f', -1, 64), nil
}
