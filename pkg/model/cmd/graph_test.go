// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"unikraft.com/x/log"
	"unikraft.com/x/series"

	modelt "unikraft.com/cli/internal/model/testing"
	"unikraft.com/cli/pkg/model"
)

// presetModel is a test model with graph presets.
type presetModel struct{ modelt.TestModel }

func (presetModel) GraphPresets() []GraphPreset {
	return []GraphPreset{
		{Name: "foo", Expr: "settings.foo", Default: true},
		{Name: "rise", Expr: "rate(settings.foo)"},
	}
}

// metricsModel is a test model with a graph-only field, read for each poll. A
// model with a zero foo gets only an error.
type metricsModel struct{ modelt.TestModel }

// metricsReads counts the calls of metricsModel.GraphFields.
var metricsReads atomic.Int32

func (metricsModel) GraphFieldList() []model.Field { return []model.Field{{Name: "extra"}} }

func (metricsModel) GraphFields(_ context.Context, resources []model.Model) []GraphFields {
	metricsReads.Add(1)
	out := make([]GraphFields, len(resources))
	for i, res := range resources {
		switch m, ok := res.(modelt.TestModel); {
		case ok && m.Settings.Foo == 0:
			out[i].Err = errors.New("no metrics")
		case ok:
			out[i].Fields = []model.Field{{Name: "extra", Value: m.Settings.Foo * 10}}
		}
	}
	return out
}

func TestGraphValidate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		cmd  ModelGraphCmd[modelt.TestModel]
		want string
	}{
		{ModelGraphCmd[modelt.TestModel]{Interval: time.Millisecond, Field: []string{"a"}}, "--interval must be at least 1s, got 1ms"},
		{ModelGraphCmd[modelt.TestModel]{Output: Printer{Type: PrinterTypeQuiet}, Field: []string{"a"}}, "--output quiet is not supported here"},
		{ModelGraphCmd[modelt.TestModel]{Type: "pie", Field: []string{"a"}}, `--type must be line, spark, bar or histogram, got "pie"`},
		{ModelGraphCmd[modelt.TestModel]{Type: "bar", Output: Printer{Type: PrinterTypeJSON}, Field: []string{"a"}}, "--type applies to charts, not to --output"},
		{ModelGraphCmd[modelt.TestModel]{Title: new("web"), Output: Printer{Type: PrinterTypeJSON}, Field: []string{"a"}}, "--title applies to charts, not to --output"},
		{ModelGraphCmd[modelt.TestModel]{Buckets: new(5), Field: []string{"a"}}, "--buckets applies only to --type histogram"},
		{ModelGraphCmd[modelt.TestModel]{}, "give -f"},
		{ModelGraphCmd[modelt.TestModel]{Preset: []string{"cpu"}}, "tests have no presets"},
		{ModelGraphCmd[modelt.TestModel]{Field: []string{"a +"}}, `-f "a +": unexpected end at column 4`},
		{ModelGraphCmd[modelt.TestModel]{Field: []string{"a+b", "a + b"}}, `"a + b" is given twice`},
		{ModelGraphCmd[modelt.TestModel]{Field: []string{"rate(a)"}, Samples: new(1)}, "--samples must be 0 or at least 2 for rate(a): its rates need 2 samples"},
	} {
		if tt.cmd.Interval == 0 {
			tt.cmd.Interval = time.Second
		}
		_, _, err := tt.cmd.validate(modelt.TestModel{})
		require.EqualError(t, err, tt.want)
	}

	presets := func(c ModelGraphCmd[presetModel]) ([]string, error) {
		c.Interval = time.Second
		fields, _, err := c.validate(presetModel{})
		var names []string
		for _, f := range fields {
			names = append(names, f.name)
		}
		return names, err
	}
	names, err := presets(ModelGraphCmd[presetModel]{})
	require.NoError(t, err)
	assert.Equal(t, []string{"foo"}, names, "the default preset")
	names, err = presets(ModelGraphCmd[presetModel]{Preset: []string{"rise", "foo"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"rise", "foo"}, names, "the presets in their order")
	_, err = presets(ModelGraphCmd[presetModel]{Preset: []string{"rise"}, Field: []string{"settings.bar"}})
	require.EqualError(t, err, "give --preset or -f, not both")
	_, err = presets(ModelGraphCmd[presetModel]{Preset: []string{"cpu"}})
	require.EqualError(t, err, `unknown preset "cpu": valid presets are foo, rise`)
}

// graphEnv returns a context with two test models, and makes Get return the
// models that get returns.
func graphEnv(t *testing.T, get func(n int) []modelt.TestModel) context.Context {
	t.Helper()
	env := modelt.NewTestEnv()
	var mu sync.Mutex
	calls := 0
	read := func() ([]model.Model, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		var out []model.Model
		for _, m := range get(calls) {
			out = append(out, m)
		}
		if len(out) == 0 {
			return nil, errors.New("not found")
		}
		return out, nil
	}
	env.Hooks.Get = func(context.Context, []string, func(context.Context, []string) ([]model.Model, error)) ([]model.Model, error) {
		return read()
	}
	env.Hooks.List = func(context.Context, func(context.Context) ([]model.Model, error)) ([]model.Model, error) {
		return read()
	}
	return modelt.WithTestEnv(t.Context(), env)
}

func testModel(name string, foo int) modelt.TestModel {
	return modelt.TestModel{ID: "id-" + name, Name: name, State: "running", Settings: modelt.TestSettings{Foo: foo}}
}

func TestGraphRun(t *testing.T) {
	t.Parallel()
	two := func(int) []modelt.TestModel { return []modelt.TestModel{testModel("a", 1), testModel("b", 3)} }
	run := func(ctx context.Context, c ModelGraphCmd[modelt.TestModel]) (string, error) {
		c.Interval, c.Samples = time.Second, cmp.Or(c.Samples, new(1))
		var out bytes.Buffer
		err := c.Run(ctx, testStdio(&out), &model.Partition{})
		return out.String(), err
	}

	out, err := run(graphEnv(t, two), ModelGraphCmd[modelt.TestModel]{Targets: []string{"a", "b"}, Field: []string{"settings.foo"}})
	require.NoError(t, err)
	assert.Contains(t, out, "■ a 1  ■ b 3", "one series for each target")

	one := func(int) []modelt.TestModel { return []modelt.TestModel{testModel("a", 1)} }
	for title, want := range map[*string]string{nil: "a\n", new("web"): "web\n", new(""): "     1┤"} {
		out, err = run(graphEnv(t, one), ModelGraphCmd[modelt.TestModel]{Targets: []string{"a"}, Field: []string{"settings.foo"}, Title: title})
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(out, want), "the title of one target, or of --title: %q", out)
	}

	out, err = run(graphEnv(t, two), ModelGraphCmd[modelt.TestModel]{
		Targets: []string{"a", "b"}, Field: []string{"settings.foo * 2", "state"}, Output: Printer{Type: PrinterTypeJSON},
	})
	require.NoError(t, err)
	var rows []struct {
		Target, Field, Unit string
		Value               any
	}
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	values := map[string]string{}
	for _, r := range rows {
		values[r.Target+" "+r.Field] = fmt.Sprint(r.Value) + " " + r.Unit
	}
	assert.Equal(t, map[string]string{
		"a settings.foo * 2": "2 count", "b settings.foo * 2": "6 count",
		"a state": "running ", "b state": "running ",
	}, values)

	for _, tt := range []struct {
		fields []string
		kind   string
		want   string
		polls  int
	}{
		{[]string{"nope"}, "", `unknown field "nope"`, 1},
		{[]string{"settings"}, "", `"settings" is a group, not a value`, 1},
		{[]string{"state"}, "", "state is not a number; use --type histogram", 0},
		{[]string{"state + 1"}, "", "state + 1: state is not a number", 0},
		{[]string{"state", "rate(settings.foo)"}, "histogram", "a histogram needs only numbers or only text", 0},
	} {
		polls := 0
		ctx := graphEnv(t, func(n int) []modelt.TestModel { polls = n; return two(n) })
		_, err = run(ctx, ModelGraphCmd[modelt.TestModel]{Targets: []string{"a", "b"}, Field: tt.fields, Type: tt.kind, Samples: new(3)})
		require.EqualError(t, err, tt.want, "%v", tt.fields)
		assert.Equal(t, tt.polls, polls, "%v stops the run after %d polls", tt.fields, tt.polls)
	}
	_, err = run(graphEnv(t, func(int) []modelt.TestModel { return nil }), ModelGraphCmd[modelt.TestModel]{Targets: []string{"c"}, Field: []string{"settings.foo"}})
	require.EqualError(t, err, "not found", "a first poll without a resource")

	out, err = run(graphEnv(t, two), ModelGraphCmd[modelt.TestModel]{Field: []string{"lazy"}, Filter: []string{"settings.foo==1"}, Output: Printer{Type: PrinterTypeJSON}})
	require.NoError(t, err)
	assert.JSONEq(t, `["computed-a"]`, jsonValues(t, out), "all resources that match the filter, with lazy fields")
}

func TestGraphRunFields(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger := zerolog.New(&logs)
	run := func(c ModelGraphCmd[metricsModel]) (string, error) {
		c.Interval, c.Samples, c.Output = time.Second, new(1), Printer{Type: PrinterTypeJSON}
		var out bytes.Buffer
		ctx := graphEnv(t, func(int) []modelt.TestModel {
			return []modelt.TestModel{testModel("a", 1), testModel("b", 3), testModel("c", 0)}
		})
		err := c.Run(log.WithLogger(ctx, &logger), testStdio(&out), &model.Partition{})
		return out.String(), err
	}
	out, err := run(ModelGraphCmd[metricsModel]{Field: []string{"extra"}, Filter: []string{"settings.foo==3"}})
	require.NoError(t, err)
	assert.JSONEq(t, `[30]`, jsonValues(t, out), "a filter keeps the graph-only fields")

	reads := metricsReads.Load()
	_, err = run(ModelGraphCmd[metricsModel]{Field: []string{"settings.foo"}})
	require.NoError(t, err)
	assert.Equal(t, reads, metricsReads.Load(), "no graph-only field is read when no expression uses it")

	_, err = run(ModelGraphCmd[metricsModel]{Field: []string{"extra"}})
	require.NoError(t, err)
	assert.Contains(t, logs.String(), "the last poll failed: no metrics", "the rows tell why a resource has no value")
	_, err = run(ModelGraphCmd[metricsModel]{Field: []string{"extra"}, Filter: []string{"settings.foo==0"}})
	require.EqualError(t, err, "no metrics", "the error of the graph-only fields, not an unknown field")
}

func TestGraphPollWait(t *testing.T) {
	t.Parallel()
	env := modelt.NewTestEnv()
	polls := 0
	env.Hooks.Get = func(ctx context.Context, _ []string, _ func(context.Context, []string) ([]model.Model, error)) ([]model.Model, error) {
		polls++
		if polls == 1 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(20 * time.Millisecond):
				return []model.Model{testModel("a", 1)}, nil
			}
		}
		// A metro that does not answer.
		<-ctx.Done()
		return nil, ctx.Err()
	}
	expr, err := series.Parse("settings.foo")
	require.NoError(t, err)
	poll := newGraphPoll(modelt.TestModel{}, []string{"a"}, nil, &model.Partition{}, []graphField{{name: "foo", expr: expr}}, time.Millisecond)
	ctx := modelt.WithTestEnv(t.Context(), env)
	readings, err := poll(ctx)
	require.NoError(t, err)
	assert.Len(t, readings, 1, "the first poll waits for the platform")
	_, err = poll(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded, "a later poll stops waiting")
}

func TestGraphPollReadsByKey(t *testing.T) {
	t.Parallel()
	env := modelt.NewTestEnv()
	var asked [][]string
	env.Hooks.Get = func(_ context.Context, refs []string, _ func(context.Context, []string) ([]model.Model, error)) ([]model.Model, error) {
		asked = append(asked, refs)
		if len(asked) == 1 {
			return []model.Model{testModel("a", 1)}, nil
		}
		return nil, errors.New("no answer")
	}
	expr, err := series.Parse("settings.foo")
	require.NoError(t, err)
	poll := newGraphPoll(modelt.TestModel{}, []string{"id-a"}, nil, &model.Partition{}, []graphField{{name: "foo", expr: expr}}, time.Second)
	ctx := modelt.WithTestEnv(t.Context(), env)
	_, err = poll(ctx)
	require.NoError(t, err)
	readings, err := poll(ctx)
	require.EqualError(t, err, "no answer")
	require.Len(t, readings, 1)
	assert.True(t, readings[0].stale, "the last read stands in for a failed one")
	assert.Equal(t, [][]string{{"id-a"}, {"a"}}, asked, "a later poll reads the target by its key")
}

func TestGraphObserveStale(t *testing.T) {
	t.Parallel()
	expr, err := series.Parse("settings.foo")
	require.NoError(t, err)
	s := &graphSession{fields: []graphField{{name: "foo", expr: expr}}, interval: time.Second, series: map[[2]int]*graphSeries{}}
	fields, err := testModel("a", 1).Fields(t.Context())
	require.NoError(t, err)
	t0 := time.Unix(100, 0)
	observe := func(sec int, stale bool) error {
		at := t0.Add(time.Duration(sec) * time.Second)
		return s.observe(at, []graphReading{{key: "fra/a", fields: fields, at: at, stale: stale}}, nil)
	}
	require.NoError(t, observe(0, false))
	require.NoError(t, observe(2, true), "a short failure is not marked")
	assert.Equal(t, "foo", s.chartSeries()[0].Name)
	require.EqualError(t, observe(3, true), "a not updated for 3s")
	assert.Equal(t, "foo (stale)", s.chartSeries()[0].Name)
	require.NoError(t, observe(4, false))
	assert.Equal(t, "foo", s.chartSeries()[0].Name, "a new read clears the mark")
}

// jsonValues returns the values of the rows that a JSON output prints.
func jsonValues(t *testing.T, out string) string {
	t.Helper()
	var rows []struct{ Value any }
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	values := make([]any, len(rows))
	for i, r := range rows {
		values[i] = r.Value
	}
	b, err := json.Marshal(values)
	require.NoError(t, err)
	return string(b)
}

func TestGraphObserve(t *testing.T) {
	t.Parallel()
	expr, err := series.Parse("rate(settings.foo)")
	require.NoError(t, err)
	s := &graphSession{
		fields: []graphField{{name: "rise", expr: expr}},
		series: map[[2]int]*graphSeries{},
	}
	reading := func(key string, foo int, at time.Time) graphReading {
		fields, err := testModel(key, foo).Fields(t.Context())
		require.NoError(t, err)
		return graphReading{key: "fra/" + key, fields: fields, at: at}
	}
	t0 := time.Unix(100, 0)
	require.NoError(t, s.observe(t0, []graphReading{reading("b", 0, t0), reading("a", 0, t0)}, nil))
	failed := reading("a", 4, t0.Add(2*time.Second))
	failed.err = errors.New("a: no answer")
	err = s.observe(t0.Add(2*time.Second), []graphReading{failed}, nil)
	require.EqualError(t, err, "a: no answer")

	ss := s.chartSeries()
	require.Len(t, ss, 2)
	assert.Equal(t, "a", ss[0].Name, "the shared metro is left out, and the targets are by key")
	assert.Equal(t, []bool{false, true}, []bool{ss[0].Points[0].OK, ss[0].Points[1].OK})
	assert.InDelta(t, 2.0, ss[0].Points[1].V, 1e-9)
	assert.False(t, ss[1].Points[1].OK, "a missing resource is a gap")

	s.listMode, s.limit = true, 1
	require.NoError(t, s.observe(t0.Add(4*time.Second), []graphReading{reading("b", 4, t0.Add(4*time.Second))}, nil))
	ss = s.chartSeries()
	require.Len(t, ss, 1, "in list mode, a resource that is gone leaves with its last value")
	assert.Equal(t, "b", ss[0].Name)
}
