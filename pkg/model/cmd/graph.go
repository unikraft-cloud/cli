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
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/alecthomas/kong"
	"github.com/charmbracelet/x/ansi"
	"unikraft.com/x/filters"
	"unikraft.com/x/guesstermwidth"
	xio "unikraft.com/x/io"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"
	"unikraft.com/x/series"
	xstdio "unikraft.com/x/stdio"
	"unikraft.com/x/termchart"

	"unikraft.com/cli/pkg/model"
)

const (
	minGraphInterval = time.Second
	// minPollWait is the least time that a step of a poll waits for an answer.
	minPollWait = 5 * time.Second
	// graphRingSize is the fewest points of a series that are kept.
	graphRingSize = 512

	defaultPlainSamples = 30
	defaultRowSamples   = 10
	// staleIntervals is how many intervals a target goes without a new read
	// before its series are marked stale.
	staleIntervals = 3
)

// GraphPreset is a named expression that a resource offers to graph.
type GraphPreset struct {
	Name string
	Expr string
	Help string
	// Default marks the preset that is drawn when no preset and no field is
	// given. At most one preset has it.
	Default bool
}

// GraphPresetModel is a resource that offers graph presets.
type GraphPresetModel interface {
	GraphPresets() []GraphPreset
}

// GraphFields are fields of a resource that only graphs read, such as live
// metrics.
type GraphFields struct {
	// Fields are added to the fields of the resource for one poll. Nil means
	// the fields of GraphFieldList, without values.
	Fields []model.Field
	// At is the time at which the fields were read. Zero means the time at
	// which the resource resolved.
	At time.Time
	// Err tells why some fields have no value.
	Err error
}

// GraphFieldsModel is a resource that has fields that only graphs read.
type GraphFieldsModel interface {
	// GraphFieldList describes the fields, without values.
	GraphFieldList() []model.Field
	// GraphFields reads the fields of the resources, one entry for each.
	GraphFields(ctx context.Context, resources []model.Model) []GraphFields
}

// GraphableModelCmd adds the graph command to a resource.
type GraphableModelCmd[R model.GettableModel] struct {
	Graph ModelGraphCmd[R] `cmd:"" help:"Graph fields of ${names} over time."`
}

// ModelGraphCmd polls resources and draws fields of them over time.
type ModelGraphCmd[R model.GettableModel] struct {
	Targets  []string      `arg:"" name:"target" optional:"" completion-predictor:"resource-key-${name}" help:"Target ${names} to graph. Without a target, all ${names}."`
	Preset   []string      `short:"p" placeholder:"preset" help:"Preset to graph, instead of -f. Repeat the flag or separate the presets with commas."`
	Field    []string      `short:"f" sep:"none" placeholder:"expression" help:"Expression to graph, one for each flag. It takes field paths, numbers, + - * / and the functions rate(x), derivative(x), avg(x, n), or(a, b, ...) and percent(x). For an item of a list, use its index, as in items.0.name. Use 'a - b' as 'a-b' could be one name."`
	Type     string        `short:"t" placeholder:"kind" help:"Chart to draw: line (default), spark, bar or histogram."`
	Title    *string       `placeholder:"text" help:"Title above the chart. Defaults to the target when there is one. An empty title leaves it out."`
	Buckets  *int          `placeholder:"count" help:"Buckets of a histogram of numbers. Defaults to 10."`
	Filter   []string      `help:"Graph only the ${names} that match a filter." example:"name==web-1" sep:"none"`
	Interval time.Duration `short:"i" default:"2s" placeholder:"duration" help:"Time between samples. At least 1s."`
	Samples  *int          `short:"n" placeholder:"count" help:"Stop after this many samples. 0 runs until interrupted. Defaults to 0 on a terminal, 30 without one, and 10 with --output. A rate has no value at the first sample, so give it at least 2."`
	Output   Printer       `short:"o" placeholder:"format" help:"Print the samples as rows instead of drawing a chart. One of: kv, table, json, yaml, raw, template."`
}

// editFlags lists the presets in the help of --preset, and hides --preset when
// the resource has none.
func (c *ModelGraphCmd[R]) editFlags(flags []*kong.Flag) {
	var r R
	m, ok := any(r).(GraphPresetModel)
	for _, f := range flags {
		if f.Name != "preset" {
			continue
		}
		if !ok {
			f.Hidden = true
			continue
		}
		var names []string
		for _, p := range m.GraphPresets() {
			names = append(names, p.Name)
		}
		f.Help = fmt.Sprintf("Preset to graph, instead of -f. One of: %s. Repeat the flag or separate the presets with commas.", strings.Join(names, ", "))
	}
}

func (c ModelGraphCmd[R]) HelpSections() []kingkong.HelpSection {
	sections := ModelCmd[R]{}.HelpSections()
	var r R
	if m, ok := any(r).(GraphFieldsModel); ok {
		sections = append(sections, kingkong.HelpSection{Title: "Graph fields", Content: fieldPathsHelp(m.GraphFieldList())})
	}
	if m, ok := any(r).(GraphPresetModel); ok {
		var sb strings.Builder
		for _, p := range m.GraphPresets() {
			name := p.Name
			if p.Default {
				name += " (default)"
			}
			fmt.Fprintf(&sb, "%s: %s\n  %s\n", kingkong.DimmedColor(name), p.Expr, p.Help)
		}
		sections = append(sections, kingkong.HelpSection{Title: "Presets", Content: sb.String()})
	}
	return sections
}

func (c ModelGraphCmd[R]) Examples() []kingkong.Example {
	var r R
	if ep, ok := any(r).(ExampledModel); ok {
		return ep.Examples()[CmdTypeGraph]
	}
	return nil
}

func (c *ModelGraphCmd[R]) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	var empty R
	fields, kind, err := c.validate(empty)
	if err != nil {
		return err
	}
	var filter filters.Filter
	if len(c.Filter) > 0 {
		if filter, err = filters.ParseAll(c.Filter...); err != nil {
			return err
		}
	}
	ctx = model.WithFilter(ctx, filter)
	s := &graphSession{
		fields:   fields,
		kind:     kind,
		title:    c.Title,
		interval: c.Interval,
		names:    empty.Type().Names,
		listMode: len(c.Targets) == 0,
		chart:    c.Output.Type == "",
		poll:     newGraphPoll(empty, c.Targets, filter, partition, fields, max(c.Interval, minPollWait)),
		loc:      time.Local,
		limit:    graphRingSize,
		series:   map[[2]int]*graphSeries{},
	}
	if c.Buckets != nil {
		s.buckets = *c.Buckets
	}

	// Values of the field types give one sample of each expression, to refuse
	// a bad chart before the first poll.
	typed, err := empty.Fields(ctx)
	if err != nil {
		return err
	}
	if m, ok := any(empty).(GraphFieldsModel); ok {
		typed = append(typed, m.GraphFieldList()...)
	}
	probe := &graphSession{fields: fields, kind: kind, buckets: s.buckets, interval: s.interval, loc: s.loc, targets: []graphTarget{{}}, series: map[[2]int]*graphSeries{}}
	for fi, f := range fields {
		sr := probe.seriesOf(0, fi)
		known := true
		var p series.Point
		for i := range f.expr.Warmup() + 1 {
			v, ok, err := sr.eval.Next(time.Unix(int64(i), 0), func(path []string) (series.Value, bool, error) {
				var t reflect.Type
				if found := model.GetFieldByPath(typed, model.FieldPath(path)); len(found) == 1 && found[0].ValueCallback == nil {
					t = reflect.TypeOf(found[0].Value)
				}
				for t != nil && t.Kind() == reflect.Pointer {
					t = t.Elem()
				}
				if t == nil {
					known = false
					return series.Value{}, false, nil
				}
				x := reflect.New(t).Elem()
				switch {
				case x.CanInt():
					x.SetInt(int64(i + 1))
				case x.CanUint():
					x.SetUint(uint64(i + 1))
				case x.CanFloat():
					x.SetFloat(float64(i + 1))
				case x.Kind() == reflect.Bool:
					x.SetBool(true)
				case x.Kind() == reflect.String:
					x.SetString("x")
				}
				v, ok, err := series.ValueOf(x.Interface())
				known = known && ok && err == nil
				return v, ok && err == nil, nil
			})
			if err != nil && known {
				return fmt.Errorf("%s: %w", f.name, err)
			}
			p = series.Point{T: time.Unix(int64(i), 0), Value: v, OK: ok && known}
		}
		probe.add(sr, p)
	}
	if s.chart {
		if _, err := probe.frame(defaultGraphWidth, 0, termchart.Style{}); err != nil {
			return err
		}
	}
	return c.run(ctx, stdio, s)
}

// validate refuses bad flag values, and returns the fields to graph and the
// kind of chart.
func (c *ModelGraphCmd[R]) validate(empty R) ([]graphField, termchart.Kind, error) {
	if c.Interval < minGraphInterval {
		return nil, "", fmt.Errorf("--interval must be at least %s, got %s", minGraphInterval, c.Interval)
	}
	if c.Samples != nil && *c.Samples < 0 {
		return nil, "", fmt.Errorf("--samples must not be negative, got %d", *c.Samples)
	}
	switch c.Output.Type {
	case PrinterTypeQuiet, PrintTypeDebug:
		return nil, "", fmt.Errorf("--output %s is not supported here", c.Output.Type)
	}
	kind := termchart.Kind(cmp.Or(c.Type, string(termchart.KindLine)))
	if !slices.Contains(termchart.Kinds, kind) {
		return nil, "", fmt.Errorf("--type must be line, spark, bar or histogram, got %q", c.Type)
	}
	if c.Type != "" && c.Output.Type != "" {
		return nil, "", errors.New("--type applies to charts, not to --output")
	}
	if c.Title != nil && c.Output.Type != "" {
		return nil, "", errors.New("--title applies to charts, not to --output")
	}
	if len(c.Preset) > 0 && len(c.Field) > 0 {
		return nil, "", errors.New("give --preset or -f, not both")
	}
	if c.Buckets != nil {
		if kind != termchart.KindHistogram {
			return nil, "", errors.New("--buckets applies only to --type histogram")
		}
		if *c.Buckets < 1 {
			return nil, "", fmt.Errorf("--buckets must be at least 1, got %d", *c.Buckets)
		}
	}
	if len(c.Targets) == 0 {
		if _, ok := any(empty).(model.ListableModel); !ok {
			return nil, "", fmt.Errorf("no %s specified", empty.Type().Names)
		}
	}

	var presets []GraphPreset
	if m, ok := any(empty).(GraphPresetModel); ok {
		presets = m.GraphPresets()
	}
	names := c.Preset
	if len(c.Preset) == 0 && len(c.Field) == 0 {
		i := slices.IndexFunc(presets, func(p GraphPreset) bool { return p.Default })
		switch {
		case i >= 0:
			names = []string{presets[i].Name}
		case len(presets) > 0:
			return nil, "", errors.New("give --preset or -f")
		default:
			return nil, "", errors.New("give -f")
		}
	}

	var fields []graphField
	add := func(name string, expr *series.Expr) error {
		if slices.ContainsFunc(fields, func(f graphField) bool { return f.expr.String() == expr.String() }) {
			return fmt.Errorf("%q is given twice", name)
		}
		if w := expr.Warmup() + 1; c.Samples != nil && *c.Samples > 0 && *c.Samples < w {
			return fmt.Errorf("--samples must be 0 or at least %d for %s: its rates need %d samples", w, name, w)
		}
		fields = append(fields, graphField{name: name, expr: expr})
		return nil
	}
	for _, name := range names {
		if len(presets) == 0 {
			return nil, "", fmt.Errorf("%s have no presets", empty.Type().Names)
		}
		i := slices.IndexFunc(presets, func(p GraphPreset) bool { return p.Name == name })
		if i < 0 {
			valid := make([]string, len(presets))
			for j, p := range presets {
				valid[j] = p.Name
			}
			return nil, "", fmt.Errorf("unknown preset %q: valid presets are %s", name, strings.Join(valid, ", "))
		}
		expr, err := series.Parse(presets[i].Expr)
		if err != nil {
			return nil, "", fmt.Errorf("preset %s: %w", name, err)
		}
		if err := add(name, expr); err != nil {
			return nil, "", err
		}
	}
	for _, text := range c.Field {
		expr, err := series.Parse(text)
		if err != nil {
			return nil, "", fmt.Errorf("-f %q: %w", text, err)
		}
		if err := add(expr.String(), expr); err != nil {
			return nil, "", err
		}
	}
	return fields, kind, nil
}

// samplesOr returns --samples, or def when the flag is not set.
func (c *ModelGraphCmd[R]) samplesOr(def int) int {
	if c.Samples == nil {
		return def
	}
	return *c.Samples
}

// run draws the live chart on a terminal. The other modes collect the samples
// and then print one time.
func (c *ModelGraphCmd[R]) run(ctx context.Context, stdio xstdio.Stdio, s *graphSession) error {
	if c.Output.Type != "" {
		s.limit = 0
		s.collect(ctx, c.samplesOr(defaultRowSamples))
		if err := s.collectFailure(ctx); err != nil {
			return err
		}
		if err := c.Output.Print(context.WithoutCancel(ctx), stdio.Stdout, nil, GraphSample{}, s.rows()...); err != nil {
			return err
		}
		s.reportLastErr(ctx)
		if err := ctx.Err(); errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return nil
	}
	if graphLiveSupported && xio.IsTTY(stdio.Stdout) {
		return runGraphLive(ctx, stdio, s, c.samplesOr(0))
	}
	width := guesstermwidth.GuessTermWidth(stdio.Stdout)
	s.limit = max(graphRingSize, 2*width)
	s.collect(ctx, c.samplesOr(defaultPlainSamples))
	if err := s.collectFailure(ctx); err != nil {
		return err
	}
	frame, err := s.frame(width, 0, termchart.Style{})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(stdio.Stdout, frame); err != nil {
		return err
	}
	s.reportLastErr(ctx)
	if err := ctx.Err(); errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// graphField is a preset or an expression of -f.
type graphField struct {
	// name is the preset name, or the canonical text of the expression.
	name string
	expr *series.Expr
}

// graphReading is one resource of a poll, with its fields resolved.
type graphReading struct {
	key    string
	fields []model.Field
	at     time.Time
	// metro and uuid are the fields of the resource with these names.
	metro, uuid string
	// stale tells that the resource was not read again, and that its last
	// read stands in for it.
	stale bool
	// err tells why some fields have no value.
	err error
}

// graphPoll reads the resources one time.
type graphPoll func(ctx context.Context) ([]graphReading, error)

// newGraphPoll reads the targets, or all resources that match the filter. After
// the first poll, a step waits at most wait; after a full one, it reads by key.
func newGraphPoll[R model.GettableModel](empty R, targets []string, filter filters.Filter, partition *model.Partition, fields []graphField, wait time.Duration) graphPoll {
	var paths []model.FieldPath
	for _, f := range fields {
		for _, p := range f.expr.Paths() {
			paths = append(paths, model.FieldPath(p))
		}
	}
	// The graph-only fields are read only when an expression uses them.
	graphFields, _ := any(empty).(GraphFieldsModel)
	if graphFields != nil && !slices.ContainsFunc(paths, func(p model.FieldPath) bool {
		return slices.ContainsFunc(graphFields.GraphFieldList(), func(f model.Field) bool { return f.Name == p[0] })
	}) {
		graphFields = nil
	}
	var blank []model.Field
	if graphFields != nil {
		blank = model.CloneFields(graphFields.GraphFieldList())
		for _, f := range model.IterFields(blank) {
			f.Value = nil
		}
	}
	polled := false
	// keys are the targets as a full poll found them, such as in one metro.
	var keys []string
	// last is the last read of each target, which stands in for a failed read.
	last := map[string]model.Model{}
	return func(ctx context.Context) ([]graphReading, error) {
		// A metro that does not answer gets a gap, and does not stop the other
		// metros. The first poll waits longer, as the platform can start slowly.
		step := func() (context.Context, context.CancelFunc) {
			if !polled {
				return context.WithCancel(ctx)
			}
			return context.WithTimeout(ctx, wait)
		}
		defer func() { polled = true }()

		var resources []model.Model
		var opErr error
		stepCtx, cancel := step()
		switch {
		case keys != nil:
			resources, opErr = partition.WrapGettable(empty).Get(stepCtx, keys)
		case len(targets) > 0:
			resources, opErr = partition.WrapGettable(empty).Get(stepCtx, targets)
		default:
			resources, opErr = partition.WrapListable(any(empty).(model.ListableModel)).List(stepCtx)
		}
		cancel()
		stale := map[string]bool{}
		if keys != nil {
			read := map[string]bool{}
			for _, res := range resources {
				read[res.Key().Canonical()] = true
			}
			for _, key := range keys {
				if res, ok := last[key]; ok && !read[key] {
					resources = append(resources, res)
					stale[key] = true
				}
			}
		}
		if len(resources) == 0 {
			return nil, opErr
		}
		if len(targets) > 0 {
			for _, res := range resources {
				if key := res.Key().Canonical(); !stale[key] {
					last[key] = res
				}
			}
			if keys == nil && opErr == nil {
				keys = slices.Sorted(maps.Keys(last))
			}
		}
		resources, filterErr := filterModels(ctx, resources, filter)
		opErr = errors.Join(opErr, filterErr)
		seen := map[string]bool{}
		resources = slices.DeleteFunc(resources, func(m model.Model) bool {
			key := m.Key().Canonical()
			dup := seen[key]
			seen[key] = true
			return dup
		})

		var extra []GraphFields
		if graphFields != nil && len(resources) > 0 {
			bare := make([]model.Model, len(resources))
			for i, res := range resources {
				// The filter wraps a resource with its resolved fields.
				if r, ok := res.(resolvedModel); ok {
					res = r.Model
				}
				bare[i] = res
			}
			stepCtx, cancel := step()
			extra = graphFields.GraphFields(stepCtx, bare)
			cancel()
		}
		readings := make([]graphReading, len(resources))
		stepCtx, cancel = step()
		defer cancel()
		var wg sync.WaitGroup
		for i, res := range resources {
			wg.Go(func() {
				r := graphReading{key: res.Key().Canonical()}
				r.stale = stale[r.key]
				fields, err := res.Fields(stepCtx)
				if err == nil {
					fields = model.CloneFields(fields)
					var more []model.Field
					if i < len(extra) {
						more, r.at, r.err = extra[i].Fields, extra[i].At, extra[i].Err
					}
					if more == nil {
						more = model.CloneFields(blank)
					}
					fields = append(fields, more...)
					err = model.ResolveFields(stepCtx, fields, paths)
					r.metro, r.uuid = fieldText(fields, "metro"), fieldText(fields, "uuid")
				}
				r.fields, r.err = fields, errors.Join(r.err, err)
				if r.at.IsZero() {
					r.at = time.Now()
				}
				readings[i] = r
			})
		}
		wg.Wait()
		return readings, opErr
	}
}

// fieldText returns the text of the top field of a name, or "" when there is
// none.
func fieldText(fields []model.Field, name string) string {
	found := model.GetFieldByPath(fields, model.FieldPath{name})
	if len(found) != 1 {
		return ""
	}
	v, _, _ := series.ValueOf(found[0].Value)
	return v.Text
}

// graphTarget is a resource that is graphed.
type graphTarget struct {
	key string
	// label is the key without the prefix that all targets share.
	label       string
	metro, uuid string
	// fresh is the time of the last poll that read the resource.
	fresh time.Time
	// stale is set when the resource was not read for staleIntervals.
	stale bool
}

// graphSeries is the values of one field of one resource.
type graphSeries struct {
	eval   *series.Eval
	points []series.Point
}

// defaultGraphWidth is the width of a chart until the terminal gives its size.
const defaultGraphWidth = 80

// graphSession collects the samples of the resources.
type graphSession struct {
	fields []graphField
	kind   termchart.Kind
	// title is the title of the chart. Nil means the target, when there is one.
	title    *string
	buckets  int
	interval time.Duration
	// names is the plural name of the resources.
	names string
	// listMode is set when no target is given, and all resources are read.
	listMode bool
	// chart is set when the samples become a chart, not rows.
	chart bool
	poll  graphPoll
	loc   *time.Location

	// targets are in the order of their first poll, then by key.
	targets []graphTarget
	prefix  string
	// series are by target and field.
	series map[[2]int]*graphSeries
	// limit is the most points of a series. Zero means no limit.
	limit   int
	polls   int
	lastErr error
	// valued is set when a series got a value, also one out of the ring.
	valued bool
	// fatal is an error that stops the run, such as an unknown field.
	fatal error
}

// observe records a poll that ended at t, and returns why some series got no
// value. A series without a value gets a gap, never a zero.
func (s *graphSession) observe(t time.Time, readings []graphReading, pollErr error) error {
	s.polls++
	if s.polls == 1 && len(readings) == 0 && pollErr != nil {
		s.fatal = pollErr
		return pollErr
	}
	if len(s.targets) == 0 && len(readings) > 0 {
		if err := s.checkPaths(readings); err != nil {
			s.fatal = err
			return err
		}
		keys := make([]string, len(readings))
		for i, r := range readings {
			keys[i] = r.key
		}
		s.prefix = sharedPrefix(keys)
	}

	var fresh []string
	index := func(key string) int {
		return slices.IndexFunc(s.targets, func(t graphTarget) bool { return t.key == key })
	}
	for _, r := range readings {
		if index(r.key) < 0 {
			fresh = append(fresh, r.key)
		}
	}
	slices.Sort(fresh)
	for _, key := range fresh {
		s.targets = append(s.targets, graphTarget{key: key, label: strings.TrimPrefix(key, s.prefix)})
	}

	cause := pollErr
	var staleErr error
	read := make([]bool, len(s.targets))
	for _, r := range readings {
		ti := index(r.key)
		read[ti] = true
		target := &s.targets[ti]
		target.metro, target.uuid = cmp.Or(r.metro, target.metro), cmp.Or(r.uuid, target.uuid)
		if !r.stale {
			target.fresh = t
		}
		target.stale = r.stale && t.Sub(target.fresh) >= staleIntervals*s.interval
		if target.stale && staleErr == nil {
			staleErr = fmt.Errorf("%s not updated for %s", target.label, t.Sub(target.fresh).Round(time.Second))
		}
		if cause == nil && r.err != nil {
			cause = r.err
		}
		lookup := func(path []string) (series.Value, bool, error) {
			found := model.GetFieldByPath(r.fields, model.FieldPath(path))
			if len(found) != 1 || found[0].ValueCallback != nil {
				return series.Value{}, false, nil
			}
			return series.ValueOf(found[0].Value)
		}
		for fi := range s.fields {
			sr := s.seriesOf(ti, fi)
			v, ok, err := sr.eval.Next(r.at, lookup)
			if err != nil {
				// An expression that fails, such as on text, fails for each sample.
				ok = false
				err = fmt.Errorf("%s: %w", s.label(ti, fi), err)
				s.fatal = cmp.Or(s.fatal, err)
				cause = cmp.Or(cause, err)
			}
			s.add(sr, series.Point{T: r.at, Value: v, OK: ok})
		}
	}
	for ti := range s.targets {
		if !read[ti] {
			for fi := range s.fields {
				s.add(s.seriesOf(ti, fi), series.Point{T: t})
			}
		}
	}
	if staleErr != nil && cause != nil {
		cause = fmt.Errorf("%w: %w", staleErr, cause)
	}
	cause = cmp.Or(cause, staleErr)
	if s.listMode {
		s.prune(read)
	}
	if s.fatal == nil && s.chart {
		// A chart that cannot be drawn, such as of text on a line, stops the run.
		if _, err := s.frame(defaultGraphWidth, 0, termchart.Style{}); err != nil {
			s.fatal = err
		}
	}
	s.lastErr = cmp.Or(s.fatal, cause)
	return s.lastErr
}

// checkPaths refuses a path that no resource has, or that is not a value.
func (s *graphSession) checkPaths(readings []graphReading) error {
	// When no resource gave its fields, their errors tell why.
	if !slices.ContainsFunc(readings, func(r graphReading) bool { return r.fields != nil }) {
		errs := make([]error, len(readings))
		for i, r := range readings {
			errs[i] = r.err
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
	}
	for _, f := range s.fields {
		for _, path := range f.expr.Paths() {
			var found []model.Field
			for _, r := range readings {
				if found = model.GetFieldByPath(r.fields, model.FieldPath(path)); len(found) > 0 {
					break
				}
			}
			name := strings.Join(path, ".")
			switch {
			case len(found) == 0:
				return fmt.Errorf("unknown field %q", name)
			case len(found) > 1:
				return fmt.Errorf("%q matches more than one field", name)
			case found[0].HasChildren() && found[0].Value == nil && found[0].ValueCallback == nil:
				return fmt.Errorf("%q is a group, not a value", name)
			}
		}
	}
	return nil
}

// sharedPrefix returns the longest prefix that ends in "/" and that all keys
// share.
func sharedPrefix(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	prefix := keys[0][:strings.LastIndex(keys[0], "/")+1]
	for _, key := range keys[1:] {
		for !strings.HasPrefix(key, prefix) {
			prefix = prefix[:strings.LastIndex(prefix[:len(prefix)-1], "/")+1]
		}
	}
	return prefix
}

func (s *graphSession) seriesOf(ti, fi int) *graphSeries {
	sr, ok := s.series[[2]int{ti, fi}]
	if !ok {
		sr = &graphSeries{eval: s.fields[fi].expr.Eval()}
		s.series[[2]int{ti, fi}] = sr
	}
	return sr
}

func (s *graphSession) add(sr *graphSeries, p series.Point) {
	s.valued = s.valued || p.OK
	sr.points = append(sr.points, p)
	if s.limit > 0 && len(sr.points) > s.limit {
		sr.points = slices.Delete(sr.points, 0, len(sr.points)-s.limit)
	}
}

// prune drops the targets that the poll did not read and that have no value
// left in the ring, such as a deleted resource.
func (s *graphSession) prune(read []bool) {
	keep := s.targets[:0]
	kept := map[[2]int]*graphSeries{}
	for ti, t := range s.targets {
		valued := read[ti]
		for fi := range s.fields {
			valued = valued || slices.ContainsFunc(s.seriesOf(ti, fi).points, func(p series.Point) bool { return p.OK })
		}
		if !valued {
			continue
		}
		for fi := range s.fields {
			kept[[2]int{len(keep), fi}] = s.seriesOf(ti, fi)
		}
		keep = append(keep, t)
	}
	s.targets, s.series = keep, kept
}

// label names a series. A part that is the same in every series is left out.
func (s *graphSession) label(ti, fi int) string {
	var label string
	switch {
	case !s.listMode && len(s.targets) == 1:
		label = s.fields[fi].name
	case len(s.fields) == 1:
		label = s.targets[ti].label
	default:
		label = s.targets[ti].label + " " + s.fields[fi].name
	}
	if s.targets[ti].stale {
		label += " (stale)"
	}
	return label
}

// failure returns the error that stops the run, or the last error when no
// poll gave a value.
func (s *graphSession) failure() error {
	if s.fatal != nil {
		return s.fatal
	}
	if s.valued {
		return nil
	}
	return s.lastErr
}

// collectFailure returns the error of a run that prints one time.
func (s *graphSession) collectFailure(ctx context.Context) error {
	if err := s.failure(); err != nil {
		return err
	}
	if len(s.targets) == 0 && ctx.Err() == nil {
		return fmt.Errorf("no %s to graph", s.names)
	}
	if !s.valued && ctx.Err() == nil {
		return errors.New("no values were collected")
	}
	return nil
}

// collect polls n times, one time for each interval, or until ctx ends for a
// zero n. It drops a poll that ctx stopped.
func (s *graphSession) collect(ctx context.Context, n int) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for i := 0; n == 0 || i < n; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
		readings, err := s.poll(ctx)
		if ctx.Err() != nil {
			return
		}
		_ = s.observe(time.Now(), readings, err)
		if s.fatal != nil {
			return
		}
	}
}

// reportLastErr logs why the last poll gave no values.
func (s *graphSession) reportLastErr(ctx context.Context) {
	if s.lastErr != nil {
		log.G(ctx).Warn().Msg("the last poll failed: " + strings.Join(strings.FieldsFunc(ansi.Strip(s.lastErr.Error()), unicode.IsControl), " "))
	}
}

// chartSeries returns the series in field order, then in target order.
func (s *graphSession) chartSeries() []termchart.Series {
	out := make([]termchart.Series, 0, len(s.fields)*len(s.targets))
	for fi, f := range s.fields {
		for ti := range s.targets {
			name := s.label(ti, fi)
			// A cut label keeps what follows the target whole.
			tail, _ := strings.CutPrefix(name, s.targets[ti].label+" ")
			if tail == name {
				tail = ""
			}
			out = append(out, termchart.Series{
				Name:   name,
				Tail:   tail,
				Group:  f.name,
				Points: s.seriesOf(ti, fi).points,
			})
		}
	}
	return out
}

// frame draws the chart of the series.
func (s *graphSession) frame(width, height int, style termchart.Style) (string, error) {
	if len(s.targets) == 0 {
		note := "waiting for the first sample"
		if s.polls > 0 {
			note = fmt.Sprintf("no %s to graph", s.names)
		}
		return style.Note.Render(ansi.Truncate(note, max(width, 1), "")), nil
	}
	title := ""
	switch {
	case s.title != nil:
		title = *s.title
	case !s.listMode && len(s.targets) == 1:
		title = s.targets[0].label
	}
	out, err := termchart.Render(s.chartSeries(), termchart.Options{
		Kind:     s.kind,
		Title:    title,
		Width:    width,
		Height:   height,
		Interval: s.interval,
		Loc:      s.loc,
		Buckets:  s.buckets,
		Style:    style,
	})
	if errors.Is(err, termchart.ErrNotNumber) {
		err = fmt.Errorf("%w; use --type %s", err, termchart.KindHistogram)
	}
	return out, err
}

// rows returns the samples as resources, oldest first.
func (s *graphSession) rows() []model.Model {
	var rows []GraphSample
	for fi, f := range s.fields {
		for ti, t := range s.targets {
			points := s.seriesOf(ti, fi).points
			// The newest unit is the one that the chart shows.
			unit := ""
			for _, p := range points {
				if p.OK && p.Text == "" {
					unit = p.Unit.String()
				}
			}
			for _, p := range points {
				row := GraphSample{Time: GraphTime(p.T.In(s.loc)), Metro: t.metro, Target: t.label, Field: f.name, Unit: unit, UUID: t.uuid, Resource: t.key}
				switch {
				case !p.OK:
				case p.Text != "":
					row.Value, row.Unit = NewGraphText(p.Text), ""
				default:
					row.Value = NewGraphValue(p.V)
				}
				rows = append(rows, row)
			}
		}
	}
	slices.SortStableFunc(rows, func(a, b GraphSample) int { return time.Time(a.Time).Compare(time.Time(b.Time)) })
	out := make([]model.Model, len(rows))
	for i, row := range rows {
		out[i] = row
	}
	return out
}
