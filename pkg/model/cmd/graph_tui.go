// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

//go:build !js

package cmd

import (
	"context"
	"errors"
	"time"

	xio "unikraft.com/x/io"
	xstdio "unikraft.com/x/stdio"
	"unikraft.com/x/termchart"
	"unikraft.com/x/termchart/live"
)

const graphLiveSupported = true

// runGraphLive shows the chart until a quit or the last sample.
func runGraphLive(ctx context.Context, stdio xstdio.Stdio, s *graphSession, samples int) error {
	chart := live.Chart{
		Interval: s.interval,
		Samples:  samples,
		Kind:     s.kind,
		Poll: func(ctx context.Context) func() (bool, error) {
			readings, pollErr := s.poll(ctx)
			at := time.Now()
			return func() (bool, error) {
				err := s.observe(at, readings, pollErr)
				return s.fatal != nil, err
			}
		},
		Frame: func(width, height int) (string, error) {
			s.limit = max(graphRingSize, 2*width)
			return s.frame(width, height, termchart.DefaultStyle)
		},
	}
	if err := chart.Run(ctx, xio.Unwrap(stdio.Stdout)); err != nil {
		return err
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
