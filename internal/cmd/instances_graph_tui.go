// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

//go:build !js

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"unikraft.com/x/colors"
	xio "unikraft.com/x/io"
	xstdio "unikraft.com/x/stdio"
	"unikraft.com/x/termchart"

	"unikraft.com/cli/internal/tui/styles"
)

const graphLiveSupported = true

// defaultGraphWidth is the width until the terminal gives its size.
const defaultGraphWidth = 80

var graphStyle = termchart.Style{
	Line: lipgloss.NewStyle().Foreground(colors.Primary),
	Axis: styles.Hint,
	Note: styles.Hint,
}

type (
	graphTickMsg   struct{}
	graphSampleMsg struct {
		at      time.Time
		reading graphReading
		err     error
	}
)

// graphModel is the live chart. The ticks come on a fixed schedule, and a tick
// during a request starts the next request when the answer comes.
type graphModel struct {
	ctx     context.Context
	session *graphSession
	// samples is the number of polls before the chart stops. Zero means none.
	samples int

	width, height int
	fetching      bool
	// missed is set when a tick came while a request was running.
	missed bool
	taken  int
	// err is why the last poll gave no values.
	err error
}

func (m *graphModel) Init() tea.Cmd {
	m.fetching = true
	return tea.Batch(m.fetchCmd(), m.tickCmd())
}

func (m *graphModel) tickCmd() tea.Cmd {
	return tea.Tick(m.session.interval, func(time.Time) tea.Msg { return graphTickMsg{} })
}

func (m *graphModel) fetchCmd() tea.Cmd {
	return func() tea.Msg {
		reading, err := m.session.fetch(m.ctx)
		return graphSampleMsg{at: time.Now(), reading: reading, err: err}
	}
}

func (m *graphModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.session.limit = max(graphRingSize, 2*msg.Width)
	case graphSampleMsg:
		m.fetching = false
		m.err = m.session.observe(msg.at, msg.reading, msg.err)
		m.taken++
		if m.samples > 0 && m.taken >= m.samples {
			return m, tea.Quit
		}
		if m.missed {
			m.missed = false
			m.fetching = true
			return m, m.fetchCmd()
		}
		return m, nil
	case graphTickMsg:
		if m.fetching {
			m.missed = true
			return m, m.tickCmd()
		}
		m.fetching = true
		return m, tea.Batch(m.fetchCmd(), m.tickCmd())
	case tea.KeyPressMsg:
		if k := msg.Keystroke(); k == "ctrl+c" || k == "q" {
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m *graphModel) View() tea.View {
	width := cmp.Or(m.width, defaultGraphWidth)
	if m.height == 1 {
		return tea.NewView(m.status(width))
	}
	height := 0
	if m.height > 0 {
		// One row is for the status line.
		height = m.height - 1
		if len(m.session.lines) == 1 {
			height = min(height, termchart.PlotHeight+2)
		}
	}
	return tea.NewView(m.session.frame(width, height, graphStyle) + "\n" + m.status(width))
}

// status is the line below the chart.
func (m *graphModel) status(width int) string {
	if m.err != nil {
		line := ansi.Truncate("error: "+cleanLine(m.err.Error()), width, "…")
		return styles.Error.Render(line)
	}
	return styles.Hint.Render(ansi.Truncate(fmt.Sprintf("every %s  ctrl+c to quit", m.session.interval), width, "…"))
}

// runGraphLive shows the chart until a quit or the last sample.
func runGraphLive(ctx context.Context, stdio xstdio.Stdio, s *graphSession, samples int) error {
	out := xio.Unwrap(stdio.Stdout)
	program := tea.NewProgram(
		&graphModel{ctx: ctx, session: s, samples: samples},
		tea.WithOutput(out),
		tea.WithContext(ctx),
	)
	_, err := program.Run()
	if errors.Is(err, tea.ErrInterrupted) || errors.Is(err, tea.ErrProgramKilled) {
		err = nil
	}
	return finishGraphLive(ctx, s, err)
}
