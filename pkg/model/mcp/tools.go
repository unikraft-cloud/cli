// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package mcp

import (
	"bytes"
	"context"
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"unikraft.com/x/log"

	wjsonschema "unikraft.com/cli/internal/w/jsonschema"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	xstdio "unikraft.com/x/stdio"
)

// Options configures the tools registered for model types.
type Options struct {
	Partition *model.Partition
	ReadOnly  bool
	Resources []string
	Stderr    io.Writer
}

// Tools registers the tools of model types on an MCP server.
type Tools struct {
	srv  *mcp.Server
	opts Options

	resources map[string]bool
}

func New(srv *mcp.Server, opts Options) *Tools {
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	var resources map[string]bool
	if len(opts.Resources) > 0 {
		resources = make(map[string]bool, len(opts.Resources))
		for _, name := range opts.Resources {
			resources[NormalizeName(name)] = true
		}
	}
	return &Tools{srv: srv, opts: opts, resources: resources}
}

func (ts *Tools) enabled(name string, mutating bool) bool {
	name = NormalizeName(name)
	if mutating && ts.opts.ReadOnly {
		return false
	}
	return ts.resources == nil || ts.resources[name]
}

func (ts *Tools) AddTool[In any](typeName string, tool *mcp.Tool, structured bool, run func(context.Context, In, xstdio.Stdio) error) error {
	if !ts.enabled(typeName, !tool.Annotations.ReadOnlyHint) {
		return nil
	}
	return ts.addCommandTool(tool, structured, run)
}

type listArgs struct {
	Keys   []string `json:"keys"`
	Filter []string `json:"filter"`
	Sort   []string `json:"sort"`
	Fields []string `json:"fields"`
}

func (ts *Tools) AddListTool[R model.GettableListableModel](ctx context.Context) error {
	typ, fields, err := fieldsOf[R](ctx)
	if err != nil {
		return err
	}
	return ts.AddTool(typ.Name, &mcp.Tool{
		Name:        toolName(typ.Name, "list"),
		Title:       toolTitle(typ, "list"),
		Description: fmt.Sprintf("List all %s, or fetch specific ones by passing their keys. Narrow with filter and trim the output with fields; both take the field paths listed on those parameters. Returns one JSON object per %s.", typ.Names, typ.Name),
		InputSchema: listSchema(typ, fields),
		Annotations: ReadOnlyAnnotations(),
	}, true, func(ctx context.Context, args listArgs, stdio xstdio.Stdio) error {
		return (&cmd.ModelListCmd[R]{
			Targets:    args.Keys,
			Filter:     args.Filter,
			Sort:       args.Sort,
			FormatOpts: JSONFormat(args.Fields...),
		}).Run(ctx, stdio, ts.opts.Partition)
	})
}

type getArgs struct {
	Keys   []string `json:"keys"`
	Fields []string `json:"fields"`
}

func (ts *Tools) AddGetTool[R model.GettableModel](ctx context.Context, description string) error {
	typ, fields, err := fieldsOf[R](ctx)
	if err != nil {
		return err
	}
	return ts.AddTool(typ.Name, &mcp.Tool{
		Name:        toolName(typ.Name, "get"),
		Title:       toolTitle(typ, "get"),
		Description: description,
		InputSchema: getSchema(typ, fields),
		Annotations: ReadOnlyAnnotations(),
	}, true, func(ctx context.Context, args getArgs, stdio xstdio.Stdio) error {
		return (&cmd.ModelGetCmd[R]{
			Targets:    args.Keys,
			FormatOpts: JSONFormat(args.Fields...),
		}).Run(ctx, stdio, ts.opts.Partition)
	})
}

type createArgs struct {
	Set    map[string]jsontext.Value `json:"set"`
	DryRun bool                      `json:"dry_run"`
}

func (ts *Tools) AddCreateTool[R model.CreatableModel](ctx context.Context, opts ...ToolOption) error {
	typ, fields, err := fieldsOf[R](ctx)
	if err != nil {
		return err
	}
	schema := createSchema(fields)
	o := newToolOptions(opts)
	for _, path := range o.createExample {
		if _, ok := schema.Properties["set"].Properties[path]; !ok {
			return fmt.Errorf("%s: cannot show %q in the example: not a creatable field", toolName(typ.Name, "create"), path)
		}
	}
	defaults := make(map[string]jsontext.Value)
	for path, value := range o.createDefaults {
		prop, ok := schema.Properties["set"].Properties[path]
		if !ok {
			return fmt.Errorf("%s: cannot default %q: not a creatable field", toolName(typ.Name, "create"), path)
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("%s: cannot default %q: %w", toolName(typ.Name, "create"), path, err)
		}
		prop.Default = raw
		defaults[path] = raw
	}
	setTypes := patchTypes(fields, true, func(p *model.Patch) any { return p.Set })
	return ts.AddTool(typ.Name, &mcp.Tool{
		Name:        toolName(typ.Name, "create"),
		Title:       toolTitle(typ, "create"),
		Description: createDescription(typ, fields, schema.Properties["set"], defaults, o.createExample),
		InputSchema: schema,
		Annotations: MutatingAnnotations(),
	}, true, func(ctx context.Context, args createArgs, stdio xstdio.Stdio) error {
		if args.Set == nil {
			args.Set = map[string]jsontext.Value{}
		}
		for path, value := range defaults {
			if v, ok := args.Set[path]; !ok || v.Kind() == 'n' {
				args.Set[path] = value
			}
		}
		set, err := patchArgs(args.Set, setTypes)
		if err != nil {
			return err
		}
		return (&cmd.ModelCreateCmd[R]{
			Set:        set,
			DryRun:     args.DryRun,
			FormatOpts: JSONFormat(),
		}).Run(ctx, stdio, ts.opts.Partition)
	})
}

type editArgs struct {
	Key    string                    `json:"key"`
	Set    map[string]jsontext.Value `json:"set"`
	Add    map[string]jsontext.Value `json:"add"`
	Del    map[string]jsontext.Value `json:"del"`
	DryRun bool                      `json:"dry_run"`
}

func (ts *Tools) AddEditTool[R model.EditableModel](ctx context.Context, opts ...ToolOption) error {
	typ, fields, err := fieldsOf[R](ctx)
	if err != nil {
		return err
	}
	setTypes := patchTypes(fields, false, func(p *model.Patch) any { return p.Set })
	addTypes := patchTypes(fields, false, func(p *model.Patch) any { return p.Add })
	delTypes := patchTypes(fields, false, func(p *model.Patch) any { return p.Del })
	return ts.AddTool(typ.Name, &mcp.Tool{
		Name:        toolName(typ.Name, "edit"),
		Title:       toolTitle(typ, "edit"),
		Description: editDescription(typ, newToolOptions(opts).editNote),
		InputSchema: editSchema(typ, fields),
		Annotations: ModifyingAnnotations(),
	}, true, func(ctx context.Context, args editArgs, stdio xstdio.Stdio) error {
		set, err := patchArgs(args.Set, setTypes)
		if err != nil {
			return err
		}
		add, err := patchArgs(args.Add, addTypes)
		if err != nil {
			return err
		}
		del, err := patchArgs(args.Del, delTypes)
		if err != nil {
			return err
		}
		return (&cmd.ModelEditCmd[R]{
			Target:     args.Key,
			Set:        set,
			Add:        add,
			Del:        del,
			DryRun:     args.DryRun,
			FormatOpts: JSONFormat(),
		}).Run(ctx, stdio, ts.opts.Partition)
	})
}

type deleteArgs struct {
	Keys []string `json:"keys"`
}

func (ts *Tools) AddDeleteTool[R model.DeletableModel](ctx context.Context) error {
	var empty R
	typ := empty.Type()
	return ts.AddTool(typ.Name, &mcp.Tool{
		Name:        toolName(typ.Name, "delete"),
		Title:       toolTitle(typ, "delete"),
		Description: fmt.Sprintf("Delete %[1]s by key. This cannot be undone. Returns the deleted %[1]s.", typ.Names),
		InputSchema: deleteSchema(typ),
		Annotations: destructiveAnnotations(),
	}, true, func(ctx context.Context, args deleteArgs, stdio xstdio.Stdio) error {
		if len(args.Keys) == 0 {
			return fmt.Errorf("no %s specified", typ.Names)
		}
		return (&cmd.ModelRemoveCmd[R]{
			Targets:    args.Keys,
			FormatOpts: JSONFormat(),
		}).Run(ctx, stdio, ts.opts.Partition)
	})
}

func fieldsOf[R model.GettableModel](ctx context.Context) (model.Type, []model.Field, error) {
	var empty R
	fields, err := empty.Fields(ctx)
	return empty.Type(), fields, err
}

func (ts *Tools) addCommandTool[In any](tool *mcp.Tool, structured bool, run func(context.Context, In, xstdio.Stdio) error) error {
	var schema *jsonschema.Schema
	if tool.InputSchema == nil {
		var err error
		if schema, err = jsonschema.For[In](nil); err != nil {
			return fmt.Errorf("%s: %w", tool.Name, err)
		}
	} else {
		schema = tool.InputSchema.(*jsonschema.Schema).CloneSchemas()
	}
	// For types nil-able fields as ["null", T]; clients such as the MCP
	// Inspector reject array-valued types.
	wjsonschema.SingleTypes(schema)
	tool = new(*tool)
	tool.InputSchema = schema
	check := schema.CloneSchemas()
	// The command checks the fields required in set once it has filled in
	// defaults such as the profile's metro.
	for _, prop := range check.Properties {
		prop.Required = nil
	}
	resolved, err := check.Resolve(nil)
	if err != nil {
		return fmt.Errorf("%s: %w", tool.Name, err)
	}
	ts.srv.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.Params.Arguments
		if len(args) == 0 {
			args = []byte("{}")
		}
		ctx = log.WithLogger(ctx, new(log.G(ctx).With().Str("tool", req.Params.Name).Logger()))
		log.G(ctx).Trace().RawJSON("arguments", args).Msg("calling tool")

		var instance any
		err := json.Unmarshal(args, &instance)
		if err == nil {
			err = resolved.Validate(wjsonschema.WithoutNulls(instance))
		}
		var in In
		if err == nil {
			err = json.Unmarshal(args, &in)
		}
		if err != nil {
			err = fmt.Errorf("invalid arguments: %w", err)
			log.G(ctx).Debug().Err(err).Msg("tool call rejected")
			var res mcp.CallToolResult
			res.SetError(err)
			return &res, nil
		}
		return ts.capture(ctx, structured, func(ctx context.Context, stdio xstdio.Stdio) error {
			return run(ctx, in, stdio)
		}), nil
	})
	return nil
}

func JSONFormat(fields ...string) cmd.FormatOpts {
	return cmd.FormatOpts{Field: fields, Output: cmd.Printer{Type: cmd.PrinterTypeJSON}}
}

func ReadOnlyAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(false), IdempotentHint: true}
}

// MutatingAnnotations are the annotations of a tool that only adds: it
// changes and removes nothing that exists.
func MutatingAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{DestructiveHint: new(false)}
}

// ModifyingAnnotations are the annotations of a tool that can change or
// remove what exists. A client can then ask the person before each call.
func ModifyingAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{DestructiveHint: new(true)}
}

func destructiveAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true}
}

// MaxOutput is the size limit of the output of a tool call. A server keeps
// the output of each call in memory until the call ends.
const MaxOutput = 1 << 20

var errOutputLimit = fmt.Errorf("the output is over %d MiB, and the rest is left out", MaxOutput>>20)

// limitedBuffer keeps the first MaxOutput bytes, and refuses the rest.
type limitedBuffer struct {
	buf  bytes.Buffer
	over bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	room := MaxOutput - b.buf.Len()
	if len(p) <= room {
		return b.buf.Write(p)
	}
	b.over = true
	n, _ := b.buf.Write(p[:room])
	return n, errOutputLimit
}

func (ts *Tools) capture(ctx context.Context, structured bool, run func(context.Context, xstdio.Stdio) error) *mcp.CallToolResult {
	start := time.Now()
	var out limitedBuffer
	err := run(ctx, xstdio.Stdio{Stdin: bytes.NewReader(nil), Stdout: &out, Stderr: ts.opts.Stderr})
	// A command can ignore the error of a write, thus the buffer also gives it.
	if out.over && !errors.Is(err, errOutputLimit) {
		err = errors.Join(err, errOutputLimit)
	}
	msg := "tool call complete"
	if err != nil {
		msg = "tool call failed"
	}
	log.G(ctx).Debug().
		Dur("took", time.Since(start)).
		Int("output_bytes", out.buf.Len()).
		Err(err).
		Msg(msg)

	res := &mcp.CallToolResult{Content: []mcp.Content{}}
	if out.buf.Len() > 0 {
		res.Content = append(res.Content, &mcp.TextContent{Text: out.buf.String()})
		var parsed any
		if structured && json.Unmarshal(out.buf.Bytes(), &parsed) == nil {
			res.StructuredContent = map[string]any{"resources": parsed}
		}
	}
	if err != nil {
		res.Content = append(res.Content, &mcp.TextContent{Text: err.Error()})
		res.IsError = true
	}
	return res
}

// patchArgs turns set, add or del arguments into the path=value pairs that
// the --set, --add and --del flags give, one per array element, in path order.
// A number for a value with a unit is turned into its text, since a bare
// number on the command line counts the field's own unit instead.
func patchArgs(values map[string]jsontext.Value, types map[string]reflect.Type) ([]map[string]string, error) {
	var args []map[string]string
	for _, path := range slices.Sorted(maps.Keys(values)) {
		for _, v := range patchValues(values[path]) {
			if t := unitElem(types[path]); t != nil && v.Kind() == '0' {
				text, err := unitText(v, t)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", path, err)
				}
				v = jsontext.Value(strconv.Quote(text))
			}
			args = append(args, map[string]string{path: scalarString(v)})
		}
	}
	return args, nil
}

// patchTypes gives the type of the set, add or del value of each field.
func patchTypes(fields []model.Field, create bool, of func(*model.Patch) any) map[string]reflect.Type {
	types := make(map[string]reflect.Type)
	for path, field := range model.IterFields(fields) {
		patch := field.Edit
		if create {
			patch = field.Create
		}
		if patch != nil {
			types[path.String()] = reflect.TypeOf(of(patch))
		}
	}
	return types
}

func unitElem(t reflect.Type) reflect.Type {
	for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice) {
		t = t.Elem()
	}
	if t == nil || !t.Implements(unitType) || !t.Implements(textMarshalerType) {
		return nil
	}
	return t
}

var textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()

func unitText(v jsontext.Value, t reflect.Type) (string, error) {
	target := reflect.New(t)
	if err := json.Unmarshal(v, target.Interface()); err != nil {
		return "", err
	}
	text, err := target.Elem().Interface().(encoding.TextMarshaler).MarshalText()
	return string(text), err
}

// patchValues gives the values of one argument: none for null, and one per
// array element.
func patchValues(v jsontext.Value) []jsontext.Value {
	switch v.Kind() {
	case 'n':
		return nil
	case '[':
		var items []jsontext.Value
		if err := json.Unmarshal(v, &items); err == nil {
			return items
		}
	}
	return []jsontext.Value{v}
}

func scalarString(v jsontext.Value) string {
	if v.Kind() == '"' {
		var s string
		if err := json.Unmarshal(v, &s); err == nil {
			return s
		}
	}
	return string(bytes.TrimSpace(v))
}
