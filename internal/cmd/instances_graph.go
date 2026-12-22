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
	"sync"
	"time"

	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"

	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
)

// instanceMetrics is the fields that only graphs of instances read.
type instanceMetrics struct {
	Metrics struct {
		RSS       types.SizeBytes  `field:"rss,long" help:"Resident set size of the VMM: the memory that the instance touched."`
		CPUTime   types.DurationMS `field:"cpu-time,long" help:"CPU time of all vCPUs since the start."`
		RX        types.SizeBytes  `field:"rx,long" help:"Bytes received since the start."`
		RXPackets uint64           `field:"rx-packets,long" help:"Packets received since the start."`
		TX        types.SizeBytes  `field:"tx,long" help:"Bytes sent since the start."`
		TXPackets uint64           `field:"tx-packets,long" help:"Packets sent since the start."`
		Conns     uint64           `field:"conns,long" help:"Open connections that are not HTTP."`
		Reqs      uint64           `field:"reqs,long" help:"HTTP requests in flight."`
		Queued    uint64           `field:"queued,long" help:"Connections and requests in the queue."`
		Handled   uint64           `field:"handled,long" help:"Connections and requests handled since the start."`
	} `field:",long" help:"Live metrics of the instance."`
}

var errNoMetrics = errors.New("no answer from the platform")

func (Instance) GraphFieldList() []model.Field {
	fields, _ := model.FieldsFromStruct(instanceMetrics{})
	return fields
}

// GraphFields reads the metrics of the instances, with one request for each
// metro.
func (Instance) GraphFields(ctx context.Context, resources []model.Model) []cmd.GraphFields {
	out := make([]cmd.GraphFields, len(resources))
	index := map[string]int{}
	keys := make(multimetro.Keys, 0, len(resources))
	for i, res := range resources {
		if instance, ok := res.(Instance); ok {
			index[instance.UUID] = i
			keys = append(keys, multimetro.Key{Metro: string(instance.Metro), UUID: instance.UUID})
		}
	}

	// asked has an entry for each metro that got a request: its error, or nil.
	asked := map[string]error{}
	g, err := multimetro.NewClient(ctx)
	if err == nil {
		var mu sync.Mutex
		err = group.DoRefs(ctx, g, keys.Refs(), func(ctx context.Context, c multimetro.MetroClient, refs group.Refs) (group.Refs, error) {
			resp, err := c.GetInstanceMetrics(ctx, refs.NameOrUUIDs(), platform.GetInstanceMetricsOpts{})
			at := time.Now()
			mu.Lock()
			defer mu.Unlock()
			asked[c.Metro.Name] = nil
			// A partial_success answer has an API error and items that worked.
			var apiErr *platform.APIError
			if (err == nil || errors.As(err, &apiErr)) && resp != nil && resp.Data != nil && len(resp.Data.Instances) > 0 {
				for _, m := range resp.Data.Instances {
					if i, ok := index[m.Uuid]; ok {
						out[i] = metricsOf(m, at)
					}
				}
				return refs, nil
			}
			if err != nil && !platform.ErrorContainsOnly(err, platform.APIHTTPErrorNotFound) {
				asked[c.Metro.Name] = fmt.Errorf("failed on %q client: %w", c.Metro.Name, err)
				return nil, err
			}
			return refs, nil
		})
	}

	for i, res := range resources {
		if out[i].Fields != nil || out[i].Err != nil {
			continue
		}
		// The error of a metro is only for the instances of that metro.
		instance, _ := res.(Instance)
		cause, ok := asked[string(instance.Metro)]
		if !ok {
			cause = err
		}
		out[i].Err = cmp.Or(cause, fmt.Errorf("%s: %w", res.Key(), errNoMetrics))
	}
	return out
}

// metricsOf returns the fields of the metrics of one instance.
func metricsOf(m platform.GetInstancesMetricsResponseInstanceMetrics, at time.Time) cmd.GraphFields {
	if m.Status == nil || *m.Status != platform.ResponseStatusSuccess {
		cause := errNoMetrics
		if m.Message != nil && *m.Message != "" {
			cause = errors.New(*m.Message)
		}
		return cmd.GraphFields{Err: fmt.Errorf("%s: %w", cmp.Or(m.Name, m.Uuid), cause)}
	}
	var v instanceMetrics
	v.Metrics.RSS = types.SizeBytes(m.RssBytes)
	v.Metrics.CPUTime = types.DurationMS(m.CpuTimeMs)
	v.Metrics.RX = types.SizeBytes(m.RxBytes)
	v.Metrics.RXPackets = m.RxPackets
	v.Metrics.TX = types.SizeBytes(m.TxBytes)
	v.Metrics.TXPackets = m.TxPackets
	v.Metrics.Conns = m.Nconns
	v.Metrics.Reqs = m.Nreqs
	v.Metrics.Queued = m.Nqueued
	v.Metrics.Handled = m.Ntotal
	fields, _ := model.FieldsFromStruct(v)
	return cmd.GraphFields{Fields: fields, At: at}
}

func (Instance) GraphPresets() []cmd.GraphPreset {
	// The max is 0 without scaling: that division has no value, and or takes
	// the next one.
	return []cmd.GraphPreset{
		{Name: "cpu", Expr: "percent(or(rate(metrics.cpu-time) / resources.vcpus.max, rate(metrics.cpu-time) / resources.vcpus))", Help: "Usage of all vCPUs (of max-vcpus when it scales). 100% means all are busy."},
		{Name: "memory", Expr: "metrics.rss", Help: "Resident set size of the VMM.", Default: true},
		{Name: "memory-percent", Expr: "percent(or(metrics.rss / resources.memory.max, metrics.rss / resources.memory))", Help: "Usage of the memory (of max-memory when it scales). 100% means all is in use."},
		{Name: "rx", Expr: "rate(metrics.rx)", Help: "Bytes received each second."},
		{Name: "tx", Expr: "rate(metrics.tx)", Help: "Bytes sent each second."},
		{Name: "conns", Expr: "metrics.conns", Help: "Open connections that are not HTTP."},
		{Name: "reqs", Expr: "metrics.reqs", Help: "HTTP requests in flight."},
		{Name: "queued", Expr: "metrics.queued", Help: "Connections and requests in the queue."},
		{Name: "handled", Expr: "rate(metrics.handled)", Help: "Connections and requests handled each second."},
	}
}
