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
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/cloud/sdk/platform/metrics"
	"unikraft.com/x/guesstermwidth"
	xio "unikraft.com/x/io"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"
	xstdio "unikraft.com/x/stdio"
	"unikraft.com/x/termchart"

	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
)

const (
	minGraphInterval = time.Second
	// graphRingSize is the fewest samples of a series that are kept.
	graphRingSize = 512

	defaultPlainSamples = 30
	defaultRowSamples   = 10
)

// InstancesGraphCmd graphs the live metrics of instances. The platform gives
// only the current values, so the command polls them.
type InstancesGraphCmd struct {
	Targets []string `arg:"" name:"target" completion-predictor:"resource-key-instance" help:"Instances to graph."`

	Metric   []string      `placeholder:"metric" help:"Metric to graph. Repeat the flag or separate the metrics with commas. One of: cpu (percent of all vCPUs, or of max-vcpus for an instance with vertical scaling; 100 means all are busy), memory, rx, tx, conns, reqs, queued, handled. Defaults to memory."`
	Interval time.Duration `short:"i" default:"2s" placeholder:"duration" help:"Time between samples. At least 1s."`
	Samples  *int          `short:"n" placeholder:"count" help:"Stop after this many samples. 0 runs until interrupted. Defaults to 0 on a terminal, 30 without one, and 10 with --output. A rate (cpu, rx, tx, handled) has no value at the first sample, so give it at least 2."`
	Output   cmd.Printer   `short:"o" placeholder:"format" help:"Print the samples as rows instead of drawing a chart. One of: kv, table, json, yaml, raw, template."`
}

func (c InstancesGraphCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Graph the memory use of an instance",
			Commands:    []string{"unikraft instances graph my-instance"},
		},
		{
			Description: "Graph CPU use, sampled every 5 seconds",
			Commands:    []string{"unikraft instances graph my-instance --metric cpu -i 5s"},
		},
		{
			Description: "Compare the memory and CPU use of two instances as sparklines",
			Commands:    []string{"unikraft instances graph web-1 web-2 --metric memory,cpu"},
		},
		{
			Description: "Print 10 samples of the received bytes per second as JSON",
			Commands:    []string{"unikraft instances graph my-instance --metric rx -n 10 -o json"},
		},
	}
}

func (c *InstancesGraphCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	fields, err := c.validate()
	if err != nil {
		return err
	}

	found, err := Instance{}.Get(ctx, c.Targets)
	if err != nil {
		return err
	}
	targets, err := graphTargets(found)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return errors.New("no instances to graph")
	}

	g, err := multimetro.NewClient(ctx)
	if err != nil {
		return err
	}
	keys := make(multimetro.Keys, len(targets))
	for i, t := range targets {
		keys[i] = t.key
	}
	session := newGraphSession(targets, fields, c.Interval, newGraphFetch(g, keys), time.Local)
	return c.run(ctx, stdio, session)
}

// graphTargets returns each instance one time. An instance that has the name
// of another instance gets its metro in its label, as in fra/web.
func graphTargets(found []model.Model) ([]graphTarget, error) {
	var targets []graphTarget
	count := map[string]int{}
	for _, res := range found {
		instance, ok := res.(Instance)
		if !ok {
			return nil, fmt.Errorf("unexpected resource %T", res)
		}
		if slices.ContainsFunc(targets, func(t graphTarget) bool { return t.key.UUID == instance.UUID }) {
			continue
		}
		name := cmp.Or(instance.Name, instance.UUID)
		count[name]++
		targets = append(targets, graphTarget{
			key:      multimetro.Key{Metro: string(instance.Metro), UUID: instance.UUID},
			name:     name,
			label:    name,
			capacity: metrics.CapacityOf(instance.Instance),
		})
	}
	for i, t := range targets {
		if count[t.name] > 1 {
			targets[i].label = t.key.Metro + multimetro.MetroKeySeparator + t.name
		}
	}
	return targets, nil
}

// validate refuses bad flag values and returns the fields to graph.
func (c *InstancesGraphCmd) validate() ([]graphField, error) {
	if c.Interval < minGraphInterval {
		return nil, fmt.Errorf("--interval must be at least %s, got %s", minGraphInterval, c.Interval)
	}
	if c.Samples != nil && *c.Samples < 0 {
		return nil, fmt.Errorf("--samples must not be negative, got %d", *c.Samples)
	}
	switch c.Output.Type {
	case cmd.PrinterTypeQuiet, cmd.PrintTypeDebug:
		return nil, fmt.Errorf("--output %s is not supported here", c.Output.Type)
	}
	fields, err := parseGraphFields(c.Metric)
	if err != nil {
		return nil, err
	}
	if c.Samples != nil && *c.Samples == 1 {
		var rates []string
		for _, f := range fields {
			if f.Counter {
				rates = append(rates, f.Name)
			}
		}
		if len(rates) > 0 {
			return nil, fmt.Errorf("--samples must be 0 or at least 2 for %s: a rate needs two samples", strings.Join(rates, ", "))
		}
	}
	return fields, nil
}

// samplesOr returns --samples, or def when the flag is not set.
func (c *InstancesGraphCmd) samplesOr(def int) int {
	if c.Samples == nil {
		return def
	}
	return *c.Samples
}

// run draws the live chart on a terminal. The other modes collect the samples
// and then print one time.
func (c *InstancesGraphCmd) run(ctx context.Context, stdio xstdio.Stdio, s *graphSession) error {
	if c.Output.Type != "" {
		s.limit = 0
		s.collect(ctx, c.samplesOr(defaultRowSamples))
		if err := s.collectFailure(ctx); err != nil {
			return err
		}
		if err := c.Output.Print(context.WithoutCancel(ctx), stdio.Stdout, nil, GraphSample{}, s.rows()...); err != nil {
			return err
		}
		return timedOut(ctx)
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
	if _, err := fmt.Fprintln(stdio.Stdout, s.frame(width, 0, termchart.Style{})); err != nil {
		return err
	}
	s.reportLastErr(ctx)
	return timedOut(ctx)
}

// finishGraphLive returns the result of a live chart. A nil runErr is a quit
// by the user.
func finishGraphLive(ctx context.Context, s *graphSession, runErr error) error {
	if runErr != nil {
		return runErr
	}
	if err := ctx.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	if err := s.failure(); err != nil {
		return err
	}
	s.reportLastErr(ctx)
	return nil
}

// reportLastErr logs why the last poll gave no values.
func (s *graphSession) reportLastErr(ctx context.Context) {
	if s.lastErr != nil {
		log.G(ctx).Warn().Msg("the last poll failed: " + cleanLine(s.lastErr.Error()))
	}
}

// timedOut returns the error of a run that --timeout stopped.
func timedOut(ctx context.Context) error {
	if err := ctx.Err(); errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// graphTarget is an instance that is graphed.
type graphTarget struct {
	key  multimetro.Key
	name string
	// label is the unique name in charts and errors.
	label    string
	capacity metrics.Capacity
}

// graphAnswer is the metrics of one instance and the time they arrived.
type graphAnswer struct {
	m graphMetrics
	// at is zero for the time of the poll.
	at time.Time
	// instance is nil when the platform did not describe the instance.
	instance *platform.Instance
}

type graphMetrics = platform.GetInstancesMetricsResponseInstanceMetrics

// graphReading holds the answers of one poll, by UUID.
type graphReading map[string]graphAnswer

// graphFetch reads the current metrics one time.
type graphFetch func(ctx context.Context) (graphReading, error)

// graphField is a metric and how to draw it.
type graphField struct {
	metrics.Metric
	title string
	kind  termchart.Unit
}

var graphFields = []graphField{
	{metrics.CPU, "cpu (%)", termchart.UnitPercent},
	{metrics.Memory, "memory (bytes)", termchart.UnitBytes},
	{metrics.RX, "received (bytes/s)", termchart.UnitBytesPerSecond},
	{metrics.TX, "transmitted (bytes/s)", termchart.UnitBytesPerSecond},
	{metrics.Conns, "open connections", termchart.UnitCount},
	{metrics.Reqs, "in-flight requests", termchart.UnitCount},
	{metrics.Queued, "queued requests", termchart.UnitCount},
	{metrics.Handled, "handled (per second)", termchart.UnitPerSecond},
}

// parseGraphFields returns the fields of the names of --metric. No name means
// memory.
func parseGraphFields(names []string) ([]graphField, error) {
	if len(names) == 0 {
		names = []string{metrics.Memory.Name}
	}
	var fields []graphField
	for _, name := range names {
		i := slices.IndexFunc(graphFields, func(f graphField) bool { return f.Name == name })
		if i < 0 {
			valid := make([]string, len(graphFields))
			for j, f := range graphFields {
				valid[j] = f.Name
			}
			return nil, fmt.Errorf("unknown metric %q: valid metrics are %s", name, strings.Join(valid, ", "))
		}
		if slices.ContainsFunc(fields, func(f graphField) bool { return f.Name == name }) {
			return nil, fmt.Errorf("metric %q is given twice", name)
		}
		fields = append(fields, graphFields[i])
	}
	return fields, nil
}

// newGraphFetch reads the metrics and the allocation of the instances, with
// one grouped request each.
func newGraphFetch(g *group.Group[multimetro.MetroClient], keys multimetro.Keys) graphFetch {
	return func(ctx context.Context) (graphReading, error) {
		var mu sync.Mutex
		reading := graphReading{}
		var failed []error
		err := group.DoRefs(ctx, g, keys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
			var instances []platform.Instance
			var wg sync.WaitGroup
			wg.Go(func() {
				if resp, _ := c.GetInstances(ctx, refs.NameOrUUIDs(), platform.GetInstancesOpts{}); resp != nil && resp.Data != nil {
					instances = resp.Data.Instances
				}
			})
			resp, err := c.GetInstanceMetrics(ctx, refs.NameOrUUIDs(), platform.GetInstanceMetricsOpts{})
			at := time.Now()
			wg.Wait()
			// A partial_success answer has an API error and items that worked.
			var apiErr *platform.APIError
			if (err == nil || errors.As(err, &apiErr)) && resp != nil && resp.Data != nil && len(resp.Data.Instances) > 0 {
				mu.Lock()
				defer mu.Unlock()
				failed = append(failed, readInstances(reading, resp.Data.Instances, at))
				for _, instance := range instances {
					if answer, ok := reading[instance.Uuid]; ok && instance.Status != nil && *instance.Status == platform.ResponseStatusSuccess {
						answer.instance = &instance
						reading[instance.Uuid] = answer
					}
				}
				return refs, nil
			}
			if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
				return nil, err
			}
			return refs, nil
		})
		return reading, errors.Join(append(failed, err)...)
	}
}

// readInstances adds the answers that arrived at the given time to reading.
// It returns the message of each instance without metrics.
func readInstances(reading graphReading, instances []graphMetrics, at time.Time) error {
	var failed []error
	for _, m := range instances {
		if m.Status != nil && *m.Status == platform.ResponseStatusSuccess {
			reading[m.Uuid] = graphAnswer{m: m, at: at}
			continue
		}
		name := cmp.Or(m.Name, m.Uuid)
		cause := errGraphMissing
		if m.Message != nil && cleanLine(*m.Message) != "" {
			cause = errors.New(cleanLine(*m.Message))
		}
		failed = append(failed, fmt.Errorf("%s: %w", name, cause))
	}
	return errors.Join(failed...)
}

var errGraphMissing = errors.New("no answer from the platform")

// graphLine is the series of one field of one instance.
type graphLine struct {
	target, field int
}

// graphSession collects the samples of the instances.
type graphSession struct {
	targets  []graphTarget
	fields   []graphField
	interval time.Duration
	fetch    graphFetch
	loc      *time.Location

	// lines, samplers, series and seen have an entry for each field of each
	// instance. The fields of an instance are together.
	lines    []graphLine
	samplers []*metrics.Series
	series   [][]termchart.Point
	// seen is set for a series that had a value, also out of the ring.
	seen []bool
	// limit is the most points of a series. Zero means no limit.
	limit   int
	lastErr error
}

func newGraphSession(targets []graphTarget, fields []graphField, interval time.Duration, fetch graphFetch, loc *time.Location) *graphSession {
	s := &graphSession{
		targets:  targets,
		fields:   fields,
		interval: interval,
		fetch:    fetch,
		loc:      loc,
		limit:    graphRingSize,
	}
	for ti, t := range targets {
		for fi, f := range fields {
			s.lines = append(s.lines, graphLine{target: ti, field: fi})
			s.samplers = append(s.samplers, metrics.NewSeries(f.Metric, t.capacity))
		}
	}
	s.series = make([][]termchart.Point, len(s.lines))
	s.seen = make([]bool, len(s.lines))
	return s
}

// observe records a poll that ended at t, and returns why some series got no
// value. A series without a value gets a gap, never a zero.
func (s *graphSession) observe(t time.Time, reading graphReading, fetchErr error) error {
	cause := fetchErr
	for i, line := range s.lines {
		target := s.targets[line.target]
		answer, found := reading[target.key.UUID]
		if !found {
			if cause == nil {
				cause = fmt.Errorf("%s: %w", target.label, errGraphMissing)
			}
			s.add(i, termchart.Point{T: t})
			continue
		}
		if answer.instance != nil {
			s.samplers[i].Resize(metrics.CapacityOf(*answer.instance))
		}
		v, ok := s.samplers[i].Add(metrics.Sample{Metrics: answer.m, At: cmp.Or(answer.at, t)})
		s.add(i, termchart.Point{T: t, V: v, OK: ok})
	}
	s.lastErr = cause
	return cause
}

func (s *graphSession) add(i int, p termchart.Point) {
	if p.OK {
		s.seen[i] = true
	}
	s.series[i] = append(s.series[i], p)
	if s.limit > 0 && len(s.series[i]) > s.limit {
		s.series[i] = slices.Delete(s.series[i], 0, len(s.series[i])-s.limit)
	}
}

// failure returns the last error when no poll gave a value.
func (s *graphSession) failure() error {
	if slices.Contains(s.seen, true) {
		return nil
	}
	return s.lastErr
}

// collectFailure returns the error of a run that prints one time, when no
// poll gave a value.
func (s *graphSession) collectFailure(ctx context.Context) error {
	if err := s.failure(); err != nil {
		return err
	}
	if !slices.Contains(s.seen, true) && ctx.Err() == nil {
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
		reading, err := s.fetch(ctx)
		if ctx.Err() != nil {
			return
		}
		_ = s.observe(time.Now(), reading, err)
	}
}

const (
	// maxSparkRows is the most sparkline rows without a terminal height.
	maxSparkRows = 20
	// maxSparkLabel is the widest label of a sparkline row.
	maxSparkLabel = 24
	// minSparkInstance is the fewest cells of an instance name in a label.
	minSparkInstance = 4
	minSparkWidth    = 8
	minSparkFrame    = 40
	// sparkGap is the space between the columns of a row.
	sparkGap = 2
)

// statMode is how much text follows a sparkline.
type statMode int

const (
	// statFull is the newest and the largest value.
	statFull statMode = iota
	// statLast is the newest value.
	statLast
	statNone
)

// frame draws a chart for one series, or a sparkline row for each series.
func (s *graphSession) frame(width, height int, style termchart.Style) string {
	if len(s.lines) == 1 {
		return s.chart(width, height, style)
	}
	return s.sparkRows(width, height, style)
}

// chart draws the first series as a line chart.
func (s *graphSession) chart(width, height int, style termchart.Style) string {
	target, f := s.targets[s.lines[0].target], s.fields[s.lines[0].field]
	o := termchart.Options{
		Title:    target.label + "  " + f.title,
		Unit:     f.kind,
		Ceiling:  f.Ceiling(s.samplers[0].Capacity()),
		Width:    width,
		Height:   height,
		Interval: s.interval,
		Loc:      s.loc,
		Empty:    "waiting for the first sample",
		HadValue: s.seen[0],
		Style:    style,
	}
	if f.Counter {
		o.Empty = "waiting for a second sample"
	}
	return termchart.Chart(s.series[0], o)
}

// sparkRow is the label of a sparkline row. A part that is the same in every
// row is empty.
type sparkRow struct {
	instance, metric string
}

func (r sparkRow) width() int {
	w := ansi.StringWidth(r.instance) + ansi.StringWidth(r.metric)
	if r.instance != "" && r.metric != "" {
		w++
	}
	return w
}

// label cuts the instance name to fit the label in w cells.
func (r sparkRow) label(w int) string {
	if r.instance == "" {
		return r.metric
	}
	if r.metric == "" {
		return shortenMiddle(r.instance, w)
	}
	return shortenMiddle(r.instance, w-1-ansi.StringWidth(r.metric)) + " " + r.metric
}

// shortenMiddle cuts the middle of s to fit in w cells.
func shortenMiddle(s string, w int) string {
	if ansi.StringWidth(s) <= w {
		return s
	}
	if w < 1 {
		return ""
	}
	tail := (w - 1) / 2
	head := w - 1 - tail
	return ansi.Truncate(s, head, "") + "…" + ansi.TruncateLeft(s, ansi.StringWidth(s)-tail, "")
}

// sparkRows draws each series as a row no wider than width. The rows of one
// field share a scale, and the last line counts the rows that do not fit.
func (s *graphSession) sparkRows(width, height int, style termchart.Style) string {
	if width < minSparkFrame {
		return style.Note.Render(ansi.Truncate(fmt.Sprintf("too small for sparklines (needs %d columns)", minSparkFrame), max(width, 1), ""))
	}

	order := make([]int, len(s.lines))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(s.lines[a].field, s.lines[b].field), cmp.Compare(s.lines[a].target, s.lines[b].target))
	})
	budget := maxSparkRows
	if height > 0 {
		budget = max(height, 1)
	}
	hidden := 0
	if len(order) > budget {
		hidden = len(order) - (budget - 1)
		order = order[:budget-1]
	}

	rows := make([]sparkRow, len(order))
	natLabelW, minLabelW := 0, 0
	for r, i := range order {
		rows[r] = s.sparkRow(i)
		natLabelW = max(natLabelW, rows[r].width())
		w := ansi.StringWidth(rows[r].metric)
		if rows[r].instance != "" {
			w += minSparkInstance
			if rows[r].metric != "" {
				w++
			}
		}
		minLabelW = max(minLabelW, w)
	}
	natLabelW = min(natLabelW, maxSparkLabel)

	// Pick the longest stat that leaves a label and a sparkline. The stat of
	// the drawn points can be wider than the stat of all points.
	var mode statMode
	var labelW, statW, sparkW int
layout:
	for mode = statFull; ; mode++ {
		statW = 0
		if mode < statNone {
			for _, i := range order {
				statW = max(statW, ansi.StringWidth(s.stat(i, mode, graphRingSize)))
			}
			if width-minSparkWidth-2*sparkGap-statW < minLabelW {
				continue
			}
		}
		room := width - minSparkWidth - sparkGap
		if statW > 0 {
			room -= sparkGap + statW
		}
		labelW = max(min(natLabelW, room), minLabelW)
		sparkW = width - labelW - sparkGap
		if statW > 0 {
			sparkW -= sparkGap + statW
		}
		for changed := statW > 0; changed; {
			changed = false
			for _, i := range order {
				w := ansi.StringWidth(s.stat(i, mode, sparkW))
				if w <= statW {
					continue
				}
				if sparkW-(w-statW) < minSparkWidth {
					continue layout
				}
				sparkW -= w - statW
				statW = w
				changed = true
			}
		}
		break
	}

	scale := make([]float64, len(s.fields))
	for fi := range s.fields {
		var points [][]termchart.Point
		for i, line := range s.lines {
			if line.field == fi {
				points = append(points, s.series[i][max(0, len(s.series[i])-sparkW):])
			}
		}
		scale[fi] = termchart.Ceiling(points...)
	}

	out := make([]string, 0, len(order)+1)
	for r, i := range order {
		label := rows[r].label(labelW)
		pad := strings.Repeat(" ", labelW-ansi.StringWidth(label))
		spark := termchart.Sparkline(s.series[i], sparkW, scale[s.lines[i].field])
		row := style.Axis.Render(label+pad) + strings.Repeat(" ", sparkGap) + style.Line.Render(spark)
		if statW > 0 {
			stat := ansi.Truncate(s.stat(i, mode, sparkW), statW, "")
			row += strings.Repeat(" ", sparkGap) + style.Note.Render(stat)
		}
		out = append(out, row)
	}
	if hidden > 0 {
		out = append(out, style.Note.Render(fmt.Sprintf("+%d more", hidden)))
	}
	return strings.Join(out, "\n")
}

// sparkRow returns the label of a series, without the part that is the same
// in every row.
func (s *graphSession) sparkRow(i int) sparkRow {
	line := s.lines[i]
	row := sparkRow{instance: s.targets[line.target].label, metric: s.fields[line.field].Name}
	switch {
	case len(s.targets) == 1:
		row.instance = ""
	case len(s.fields) == 1:
		row.metric = ""
	}
	return row
}

// stat is the text after a sparkline, for the newest window points.
func (s *graphSession) stat(i int, mode statMode, window int) string {
	if mode == statNone {
		return ""
	}
	f := s.fields[s.lines[i].field]
	points := s.series[i][max(0, len(s.series[i])-window):]
	if !slices.ContainsFunc(points, func(p termchart.Point) bool { return p.OK }) {
		return "no value"
	}
	last := "-"
	if p := points[len(points)-1]; p.OK {
		last = termchart.FormatReading(p.V, f.kind)
	}
	if mode == statLast {
		return "last " + last
	}
	return "last " + last + " / max " + termchart.FormatReading(termchart.Ceiling(points), f.kind)
}

// cleanLine removes escape sequences and control characters from server text.
func cleanLine(s string) string {
	return strings.Join(strings.FieldsFunc(ansi.Strip(s), unicode.IsControl), " ")
}

// rows returns the samples as resources, oldest first.
func (s *graphSession) rows() []model.Model {
	var rows []GraphSample
	for i, line := range s.lines {
		target, f := s.targets[line.target], s.fields[line.field]
		for _, p := range s.series[i] {
			row := GraphSample{
				Time:     GraphTime(p.T.In(s.loc)),
				Metro:    LinkName[Metro](target.key.Metro),
				Instance: target.name,
				Metric:   f.Name,
				Unit:     f.Unit,
				UUID:     target.key.UUID,
				key:      target.key,
			}
			if p.OK {
				row.Value = NewGraphValue(p.V)
			}
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(rows, func(a, b GraphSample) int { return time.Time(a.Time).Compare(time.Time(b.Time)) })
	out := make([]model.Model, len(rows))
	for i, row := range rows {
		out[i] = row
	}
	return out
}
