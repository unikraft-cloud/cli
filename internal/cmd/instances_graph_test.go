// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/cloud/sdk/platform/metrics"
	"unikraft.com/x/log"
	xstdio "unikraft.com/x/stdio"
	"unikraft.com/x/termchart"

	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/pkg/logfmt"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
)

const (
	graphTestUUID  = "00000000-0000-4000-8000-000000000001"
	graphTestUUID2 = "00000000-0000-4000-8000-000000000002"
)

var graphT0 = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

// graphStep is the answer to one poll.
type graphStep struct {
	metrics graphMetrics
	err     error
	// omit answers without the instance.
	omit bool
}

// graphScript answers polls in order and repeats the last answer.
type graphScript struct {
	mu    sync.Mutex
	calls int
	steps []graphStep
}

func (s *graphScript) fetch(context.Context) (graphReading, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	step := s.steps[min(s.calls, len(s.steps)-1)]
	s.calls++
	switch {
	case step.err != nil:
		return nil, step.err
	case step.omit:
		return graphReading{}, nil
	}
	return graphReading{graphTestUUID: {m: step.metrics}}, nil
}

func (s *graphScript) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func testTarget(name, uuid string) graphTarget {
	return graphTarget{
		key:      multimetro.Key{Metro: "fra", UUID: uuid},
		name:     name,
		label:    name,
		capacity: metrics.Capacity{VCPUs: 2, MemoryBytes: 256 << 20},
	}
}

func twoTargets() []graphTarget {
	return []graphTarget{testTarget("web-1", graphTestUUID), testTarget("web-2", graphTestUUID2)}
}

func newTestSession(t *testing.T, fetch graphFetch, names ...string) *graphSession {
	t.Helper()
	return newTestSessionOf(t, fetch, []graphTarget{testTarget("my-instance", graphTestUUID)}, names...)
}

func newTestSessionOf(t *testing.T, fetch graphFetch, targets []graphTarget, names ...string) *graphSession {
	t.Helper()
	fields, err := parseGraphFields(names)
	require.NoError(t, err)
	return newGraphSession(targets, fields, 2*time.Second, fetch, time.UTC)
}

func mem(mib uint64) graphStep { return graphStep{metrics: graphMetrics{RssBytes: mib << 20}} }

// observeMemory gives the session one poll for each value. The second
// instance has half the memory and ten times the connections of the first.
func observeMemory(t *testing.T, s *graphSession, mibs ...uint64) {
	t.Helper()
	for i, mib := range mibs {
		require.NoError(t, s.observe(graphT0.Add(time.Duration(i)*s.interval), graphReading{
			graphTestUUID:  {m: graphMetrics{RssBytes: mib << 20, Nconns: uint64(i)}},
			graphTestUUID2: {m: graphMetrics{RssBytes: mib << 19, Nconns: 10 * uint64(i)}},
		}, nil))
	}
}

func runGraph(t *testing.T, c *InstancesGraphCmd, s *graphSession) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := c.run(t.Context(), xstdio.Stdio{Stdout: &out, Stderr: &out}, s)
	return out.String(), err
}

func TestGraphValidate(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		cmd     InstancesGraphCmd
		wantErr string
		want    []string
	}{
		"default":               {cmd: InstancesGraphCmd{Interval: 2 * time.Second}, want: []string{"memory"}},
		"several metrics":       {cmd: InstancesGraphCmd{Interval: time.Second, Metric: []string{"cpu", "tx", "memory"}}, want: []string{"cpu", "tx", "memory"}},
		"short interval":        {cmd: InstancesGraphCmd{Interval: 999 * time.Millisecond}, wantErr: "--interval must be at least 1s, got 999ms"},
		"negative count":        {cmd: InstancesGraphCmd{Interval: time.Second, Samples: new(-1)}, wantErr: "--samples must not be negative"},
		"unknown metric":        {cmd: InstancesGraphCmd{Interval: time.Second, Metric: []string{"disk"}}, wantErr: `unknown metric "disk": valid metrics are cpu, memory, rx, tx, conns, reqs, queued, handled`},
		"repeated metric":       {cmd: InstancesGraphCmd{Interval: time.Second, Metric: []string{"cpu", "cpu"}}, wantErr: `metric "cpu" is given twice`},
		"one sample of a rate":  {cmd: InstancesGraphCmd{Interval: time.Second, Samples: new(1), Metric: []string{"cpu", "memory", "rx"}}, wantErr: "--samples must be 0 or at least 2 for cpu, rx: a rate needs two samples"},
		"one sample of a gauge": {cmd: InstancesGraphCmd{Interval: time.Second, Samples: new(1)}, want: []string{"memory"}},
		"quiet output":          {cmd: InstancesGraphCmd{Interval: time.Second, Output: cmd.Printer{Type: cmd.PrinterTypeQuiet}}, wantErr: "--output quiet is not supported here"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fields, err := tt.cmd.validate()
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			names := make([]string, len(fields))
			for i, f := range fields {
				names[i] = f.Name
			}
			assert.Equal(t, tt.want, names)
		})
	}
}

func TestGraphSamplesDefault(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		output cmd.Printer
		want   int
	}{
		"rows":        {output: cmd.Printer{Type: cmd.PrinterTypeJSON}, want: defaultRowSamples},
		"plain frame": {want: defaultPlainSamples},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				script := &graphScript{steps: []graphStep{mem(1)}}
				_, err := runGraph(t, &InstancesGraphCmd{Interval: time.Second, Output: tt.output}, newTestSession(t, script.fetch, "memory"))
				require.NoError(t, err)
				assert.Equal(t, tt.want, script.count())
			})
		})
	}
}

func TestGraphTargets(t *testing.T) {
	t.Parallel()
	instance := func(metro, name, uuid string, vcpus uint32, memoryMb uint64) Instance {
		return Instance{Metro: LinkName[Metro](metro), Name: name, UUID: uuid, Instance: platform.Instance{Vcpus: vcpus, MemoryMb: memoryMb}}
	}
	db := instance("fra", "db", "00000000-0000-4000-8000-000000000003", 1, 256)
	targets, err := graphTargets([]model.Model{
		instance("fra", "web", graphTestUUID, 2, 128),
		instance("was", "web", graphTestUUID2, 2, 128),
		db,
		db,
	})
	require.NoError(t, err)
	require.Len(t, targets, 3, "an instance given twice is graphed once")
	assert.Equal(t, "fra/web", targets[0].label)
	assert.Equal(t, "web", targets[0].name)
	assert.Equal(t, "was/web", targets[1].label)
	assert.Equal(t, "db", targets[2].label, "a name that is alone stays")
}

func TestGraphFetch(t *testing.T) {
	t.Parallel()
	fetch := func(t *testing.T, metricsStatus int, metricsBody string) (graphReading, error) {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if !strings.HasSuffix(r.URL.Path, "/metrics") {
				_, _ = w.Write([]byte(`{"status":"success","data":{"instances":[{"status":"success","uuid":"` + graphTestUUID + `","vcpus":2,"max_vcpus":4}]}}`))
				return
			}
			w.WriteHeader(metricsStatus)
			_, _ = w.Write([]byte(metricsBody))
		}))
		t.Cleanup(srv.Close)
		g := group.New[multimetro.MetroClient]().WithClient("fra", multimetro.MetroClient{
			Client: platform.NewClient(platform.WithDefaultMetro(srv.URL)),
		})
		return newGraphFetch(g, multimetro.Keys{{Metro: "fra", UUID: graphTestUUID}, {Metro: "fra", UUID: graphTestUUID2}})(t.Context())
	}

	reading, err := fetch(t, http.StatusOK, `{"status":"partial_success","message":"partial","data":{"instances":[`+
		`{"status":"success","uuid":"`+graphTestUUID+`","name":"web-1","rss_bytes":5000},`+
		`{"status":"error","uuid":"`+graphTestUUID2+`","name":"web-2","error":11,"message":"metrics \u001b[31munavailable"}]}}`)
	require.EqualError(t, err, "web-2: metrics unavailable", "the message of the platform, cleaned")
	require.Contains(t, reading, graphTestUUID, "a partial answer keeps the instances that worked")
	assert.NotContains(t, reading, graphTestUUID2)
	assert.Equal(t, uint64(5000), reading[graphTestUUID].m.RssBytes)
	assert.False(t, reading[graphTestUUID].at.IsZero())
	require.NotNil(t, reading[graphTestUUID].instance)
	assert.Equal(t, uint32(4), *reading[graphTestUUID].instance.MaxVcpus, "the answer has the allocation")

	reading, err = fetch(t, http.StatusInternalServerError, `{"status":"error","message":"metrics backend down","data":{"instances":[]}}`)
	assert.Empty(t, reading)
	assert.ErrorContains(t, err, "metrics backend down")
}

func TestGraphObserve(t *testing.T) {
	t.Parallel()
	s := newTestSessionOf(t, nil, twoTargets(), "conns")
	require.EqualError(t, s.observe(graphT0, graphReading{graphTestUUID: {}}, nil), "web-2: no answer from the platform")

	cause := errors.New("fra: 503")
	require.ErrorIs(t, s.observe(graphT0.Add(time.Second), graphReading{graphTestUUID: {m: graphMetrics{Nconns: 4}}}, cause), cause)
	assert.True(t, s.series[0][1].OK, "a failed request keeps the instances that were answered")
}

func TestGraphObserveRates(t *testing.T) {
	t.Parallel()
	s := newTestSessionOf(t, nil, twoTargets(), "rx", "cpu")
	slow := 1500 * time.Millisecond
	// The second metro answers 1.5 s after the first in the first poll.
	require.NoError(t, s.observe(graphT0.Add(slow), graphReading{
		graphTestUUID:  {m: graphMetrics{}, at: graphT0},
		graphTestUUID2: {m: graphMetrics{}, at: graphT0.Add(slow)},
	}, nil))
	require.NoError(t, s.observe(graphT0.Add(2*time.Second), graphReading{
		graphTestUUID:  {m: graphMetrics{RxBytes: 2000, CpuTimeMs: 2000}, at: graphT0.Add(2 * time.Second)},
		graphTestUUID2: {m: graphMetrics{RxBytes: 500, CpuTimeMs: 1000}, at: graphT0.Add(2 * time.Second), instance: &platform.Instance{Vcpus: 4}},
	}, nil))

	assert.InDelta(t, 1000, s.series[0][1].V, 1e-9, "a rate uses the time of its own answer")
	assert.True(t, s.series[0][1].T.Equal(graphT0.Add(2*time.Second)), "the points are at the time of the poll")
	assert.True(t, s.series[1][1].OK)
	assert.False(t, s.series[3][1].OK, "the allocation of the answer resizes the series")
}

func TestGraphWithoutTerminalPrintsOneFrame(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		script := &graphScript{steps: []graphStep{mem(100), mem(140), {err: errors.New("bad\x1b[31m gateway\nretry")}}}
		var stdout, stderr, logs bytes.Buffer
		ctx := log.WithLogger(t.Context(), logfmt.New(&logs, log.JSONType, log.InfoLevel))
		c := &InstancesGraphCmd{Interval: 2 * time.Second, Samples: new(3)}
		require.NoError(t, c.run(ctx, xstdio.Stdio{Stdout: &stdout, Stderr: &stderr}, newTestSession(t, script.fetch, "memory")))

		out := stdout.String()
		assert.Equal(t, 3, script.count(), "one poll for each sample")
		assert.Equal(t, ansi.Strip(out), out, "no escape sequences")
		assert.Equal(t, 1, strings.Count(out, "my-instance  memory (bytes)"), "one frame")
		assert.Contains(t, out, "256Mi┤", "the memory of the instance tops the axis")
		assert.NotContains(t, out, "error", "the last error is not in the frame")
		assert.Empty(t, stderr.String())

		var record map[string]any
		require.NoError(t, json.Unmarshal(logs.Bytes(), &record))
		assert.Equal(t, "the last poll failed: bad gateway retry", record["message"], "the last error goes to the log")
	})
}

func TestGraphEveryPollFailingIsAnError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		script := &graphScript{steps: []graphStep{{err: errors.New("unauthorized")}}}
		out, err := runGraph(t, &InstancesGraphCmd{Interval: time.Second, Samples: new(3)}, newTestSession(t, script.fetch, "memory"))
		require.EqualError(t, err, "unauthorized")
		assert.Empty(t, out)
	})
}

func TestGraphTimeoutPrintsWhatWasCollectedAndFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		script := &graphScript{steps: []graphStep{mem(100)}}
		var out bytes.Buffer
		c := &InstancesGraphCmd{Interval: time.Second, Samples: new(0), Output: cmd.Printer{Type: cmd.PrinterTypeJSON}}
		require.ErrorIs(t, c.run(ctx, xstdio.Stdio{Stdout: &out, Stderr: &out}, newTestSession(t, script.fetch, "memory")), context.DeadlineExceeded)

		var rows []map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &rows))
		assert.Len(t, rows, 3, "the samples at 0 s, 2 s and 4 s")
	})
}

func TestGraphInterruptPrintsWhatWasCollected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		script := &graphScript{steps: []graphStep{mem(100)}}
		s := newTestSession(t, func(ctx context.Context) (graphReading, error) {
			reading, err := script.fetch(ctx)
			if script.count() == 3 {
				cancel()
			}
			return reading, err
		}, "memory")
		var out bytes.Buffer
		c := &InstancesGraphCmd{Interval: time.Second, Samples: new(0), Output: cmd.Printer{Type: cmd.PrinterTypeJSON}}
		require.NoError(t, c.run(ctx, xstdio.Stdio{Stdout: &out, Stderr: &out}, s))

		var rows []map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &rows))
		assert.Len(t, rows, 2, "the poll that the interrupt stopped is dropped")
	})
}

func TestFinishGraphLive(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("unauthorized")
		failed := newTestSession(t, (&graphScript{steps: []graphStep{{err: cause}}}).fetch, "memory")
		failed.collect(t.Context(), 2)
		require.ErrorIs(t, finishGraphLive(t.Context(), failed, nil), cause, "no value is an error")

		s := newTestSession(t, (&graphScript{steps: []graphStep{mem(100), {err: errors.New("bad gateway")}}}).fetch, "memory")
		s.collect(t.Context(), 2)
		var logs bytes.Buffer
		ctx := log.WithLogger(t.Context(), logfmt.New(&logs, log.JSONType, log.InfoLevel))
		require.NoError(t, finishGraphLive(ctx, s, nil))
		assert.Contains(t, logs.String(), "the last poll failed: bad gateway")
	})
}

func TestGraphOutputJSON(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		script := &graphScript{steps: []graphStep{mem(0), {omit: true}, {err: errors.New("boom")}, mem(7)}}
		c := &InstancesGraphCmd{Interval: time.Second, Samples: new(4), Output: cmd.Printer{Type: cmd.PrinterTypeJSON}}
		out, err := runGraph(t, c, newTestSession(t, script.fetch, "memory"))
		require.NoError(t, err)

		var rows []struct {
			Metro    string   `json:"metro"`
			Instance string   `json:"instance"`
			UUID     string   `json:"uuid"`
			Value    *float64 `json:"value"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &rows), "one document")
		require.Len(t, rows, 4)
		assert.InDelta(t, 0, *rows[0].Value, 0, "a zero is a number")
		assert.Nil(t, rows[1].Value, "a missing instance is null")
		assert.Nil(t, rows[2].Value, "a failed poll is null")
		assert.InDelta(t, float64(7<<20), *rows[3].Value, 0)
		assert.Equal(t, "fra", rows[0].Metro)
		assert.Equal(t, "my-instance", rows[0].Instance)
		assert.Equal(t, graphTestUUID, rows[0].UUID)
	})
}

func TestGraphOutputTemplate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		script := &graphScript{steps: []graphStep{mem(0), {err: errors.New("boom")}}}
		c := &InstancesGraphCmd{Interval: time.Second, Samples: new(2), Output: cmd.Printer{Type: cmd.PrinterTypeTemplate, Value: "{{.time}} {{.value}}"}}
		out, err := runGraph(t, c, newTestSession(t, script.fetch, "memory"))
		require.NoError(t, err)
		assert.Equal(t, "2000-01-01T00:00:00Z 0\n2000-01-01T00:00:02Z -\n", out)
	})
}

func TestGraphSparkRows(t *testing.T) {
	t.Parallel()
	s := newTestSessionOf(t, nil, twoTargets(), "memory", "conns")
	observeMemory(t, s, 10, 20, 40, 30)
	want := `web-1 memory                  ▃▅█▆  last 30 MiB / max 40 MiB
web-2 memory                  ▂▃▅▄  last 15 MiB / max 20 MiB
web-1 conns                   ▁▁▁▂  last 3 / max 3
web-2 conns                   ▁▃▆█  last 30 / max 30`
	assert.Equal(t, want, s.frame(60, 0, termchart.Style{}), "the rows of a field are together and share a scale")

	lines := strings.Split(s.frame(60, 3, termchart.Style{}), "\n")
	assert.Equal(t, []string{"+2 more"}, lines[2:], "the rows that do not fit are counted")

	byTarget := newTestSessionOf(t, nil, twoTargets(), "memory")
	observeMemory(t, byTarget, 10)
	assert.NotContains(t, byTarget.frame(60, 0, termchart.Style{}), "memory", "a part that is the same in every row is left out")
	byField := newTestSession(t, nil, "memory", "conns")
	require.NoError(t, byField.observe(graphT0, graphReading{graphTestUUID: {}}, nil))
	assert.NotContains(t, byField.frame(60, 0, termchart.Style{}), "my-instance")
}

func TestGraphSparkRowsFitTheWidth(t *testing.T) {
	t.Parallel()
	long := []graphTarget{
		testTarget("a-rather-long-instance-name-1", graphTestUUID),
		testTarget("a-rather-long-instance-name-2", graphTestUUID2),
	}
	fields := []string{"cpu", "memory", "rx", "tx", "conns", "reqs", "queued", "handled"}
	s := newTestSessionOf(t, nil, long, fields...)
	for i := range 12 {
		big := uint64(i+1) * 987654321
		_ = s.observe(graphT0.Add(time.Duration(i)*s.interval), graphReading{
			graphTestUUID:  {m: graphMetrics{RssBytes: big, RxBytes: big * 3, TxBytes: big, CpuTimeMs: big, Ntotal: big, Nconns: big, Nreqs: big, Nqueued: big}},
			graphTestUUID2: {m: graphMetrics{RssBytes: big / 7, RxBytes: big, TxBytes: big / 5, CpuTimeMs: big / 3, Ntotal: big / 9, Nconns: big / 3, Nreqs: big / 4, Nqueued: big / 5}},
		}, nil)
	}
	for width := minSparkFrame; width <= 120; width++ {
		for r, line := range strings.Split(s.frame(width, 0, termchart.Style{}), "\n") {
			assert.LessOrEqual(t, ansi.StringWidth(line), width, "width %d: %q", width, line)
			assert.Contains(t, line, " "+fields[r/len(long)]+" ", "width %d: the metric stays in the label", width)
		}
	}
}

func TestGraphSparkRowsStatOfTheDrawnPoints(t *testing.T) {
	t.Parallel()
	s := newTestSessionOf(t, nil, twoTargets(), "memory")
	// All points give "max 1 GiB", and the drawn points the wider "max 1000 MiB".
	for i := range 100 {
		mib := uint64(1000)
		if i == 0 {
			mib = 1024
		}
		require.NoError(t, s.observe(graphT0.Add(time.Duration(i)*s.interval), graphReading{
			graphTestUUID:  {m: graphMetrics{RssBytes: mib << 20}},
			graphTestUUID2: {m: graphMetrics{RssBytes: mib << 20}},
		}, nil))
	}
	for line := range strings.SplitSeq(s.frame(60, 0, termchart.Style{}), "\n") {
		assert.Contains(t, line, "last 1000 MiB / max 1000 MiB", "the stat is not cut")
	}
	for width := minSparkFrame; width <= 120; width++ {
		for line := range strings.SplitSeq(s.frame(width, 0, termchart.Style{}), "\n") {
			assert.LessOrEqual(t, ansi.StringWidth(line), width, "width %d: %q", width, line)
			assert.GreaterOrEqual(t, strings.Count(line, "█"), minSparkWidth, "width %d: the sparkline keeps its width", width)
		}
	}
}

func newTestModel(t *testing.T, script *graphScript, samples int, names ...string) *graphModel {
	t.Helper()
	return &graphModel{ctx: t.Context(), session: newTestSession(t, script.fetch, names...), samples: samples}
}

// runCmds runs a command and the commands of a batch, and returns their
// messages. Run it in a synctest bubble.
func runCmds(cmd tea.Cmd) []tea.Msg {
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var msgs []tea.Msg
	for _, c := range batch {
		wg.Go(func() {
			got := runCmds(c)
			mu.Lock()
			defer mu.Unlock()
			msgs = append(msgs, got...)
		})
	}
	wg.Wait()
	return msgs
}

func TestGraphModelPollsOnAFixedSchedule(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		script := &graphScript{steps: []graphStep{mem(10)}}
		m := newTestModel(t, script, 0, "memory")
		start := time.Now()

		msgs := runCmds(m.Init())
		require.Len(t, msgs, 2, "the first request and the first tick")

		// A tick during a request only arms the next tick.
		_, cmd := m.Update(graphTickMsg{})
		assert.Equal(t, []tea.Msg{graphTickMsg{}}, runCmds(cmd))
		assert.Equal(t, 1, script.count(), "one request at a time")

		// The answer after a missed tick starts the next request at once.
		_, cmd = m.Update(graphSampleMsg{at: time.Now(), reading: graphReading{graphTestUUID: {}}})
		require.NotNil(t, cmd)
		msgs = runCmds(cmd)
		assert.IsType(t, graphSampleMsg{}, msgs[0])
		assert.Equal(t, 2, script.count())

		// Without a missed tick, the answer starts nothing and the tick does.
		_, cmd = m.Update(msgs[0])
		assert.Nil(t, cmd)
		_, cmd = m.Update(graphTickMsg{})
		assert.Len(t, runCmds(cmd), 2)
		assert.Equal(t, 3, script.count())
		assert.Equal(t, 3*m.session.interval, time.Since(start), "the ticks are one interval apart")
	})
}

func TestGraphModelQuits(t *testing.T) {
	t.Parallel()
	m := newTestModel(t, &graphScript{steps: []graphStep{mem(1)}}, 2, "memory")
	_, cmd := m.Update(graphSampleMsg{at: graphT0, reading: graphReading{graphTestUUID: {}}})
	assert.Nil(t, cmd)
	_, cmd = m.Update(graphSampleMsg{at: graphT0.Add(time.Second), reading: graphReading{graphTestUUID: {}}})
	assert.Equal(t, tea.QuitMsg{}, cmd(), "the chart stops after the samples")

	_, cmd = newTestModel(t, &graphScript{steps: []graphStep{mem(1)}}, 0, "memory").Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	assert.Equal(t, tea.QuitMsg{}, cmd())
}

func TestGraphModelView(t *testing.T) {
	t.Parallel()
	m := newTestModel(t, &graphScript{steps: []graphStep{mem(10)}}, 0, "memory")
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m.Update(graphSampleMsg{at: graphT0, reading: graphReading{graphTestUUID: {m: graphMetrics{RssBytes: 64 << 20}}}})
	_, cmd := m.Update(graphSampleMsg{at: graphT0.Add(2 * time.Second), err: errors.New("503 \x1b[2Junavailable")})
	assert.Nil(t, cmd, "a failed poll does not stop the chart")
	view := ansi.Strip(m.View().Content)
	assert.Contains(t, view, "my-instance  memory (bytes)")
	assert.Contains(t, view, "error: 503 unavailable")

	for height := 1; height <= 4; height++ {
		m.Update(tea.WindowSizeMsg{Width: 70, Height: height})
		assert.LessOrEqual(t, len(strings.Split(m.View().Content, "\n")), height, "height %d", height)
	}
	m.Update(tea.WindowSizeMsg{Width: 20, Height: 1})
	m.err = nil
	assert.LessOrEqual(t, ansi.StringWidth(m.View().Content), 20, "the status line fits the width")

	s := newTestSessionOf(t, nil, twoTargets(), "memory", "conns", "rx")
	observeMemory(t, s, 10, 20)
	m = &graphModel{ctx: t.Context(), session: s}
	m.Update(tea.WindowSizeMsg{Width: 70, Height: 30})
	assert.Len(t, strings.Split(m.View().Content, "\n"), 6+1, "six rows and the status line")
}
