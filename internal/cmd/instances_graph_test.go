// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/x/series"

	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
)

func TestInstanceGraphFields(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.True(t, strings.HasSuffix(r.URL.Path, "/metrics"), r.URL.Path)
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"partial_success","message":"partial","data":{"instances":[` +
			`{"status":"success","uuid":"u1","name":"web-1","rss_bytes":5000,"cpu_time_ms":1500},` +
			`{"status":"error","uuid":"u2","name":"web-2","error":11,"message":"metrics unavailable"}]}}`))
	}))
	t.Cleanup(srv.Close)
	cfg := &config.Config{Profiles: map[string]config.Profile{
		config.DefaultProfile: {Name: config.DefaultProfile, Metros: []config.Metro{{Name: "fra", Endpoint: srv.URL}}},
	}}
	cfg.OverrideCurrentProfile(config.DefaultProfile)

	instances := []model.Model{
		Instance{Metro: "fra", Name: "web-1", UUID: "u1"},
		Instance{Metro: "fra", Name: "web-2", UUID: "u2"},
	}
	got := Instance{}.GraphFields(config.WithConfig(t.Context(), cfg), instances)
	assert.Equal(t, int32(1), requests.Load(), "one request for the metro")
	require.Len(t, got, 2)

	require.NoError(t, got[0].Err)
	assert.False(t, got[0].At.IsZero())
	cpu := model.GetFieldByPathString(got[0].Fields, "metrics.cpu-time")
	require.Len(t, cpu, 1)
	v, ok, err := series.ValueOf(cpu[0].Value)
	require.NoError(t, err)
	require.True(t, ok)
	assert.InDelta(t, 1.5, v.V, 1e-9)

	require.EqualError(t, got[1].Err, "web-2: metrics unavailable")
}

func TestInstanceGraphPresets(t *testing.T) {
	t.Parallel()
	instance := Instance{}
	// Only the vCPUs scale: the memory has no maximum.
	instance.Resources.VCPUs = InstanceVCPUs{Current: 2, Min: 1, Max: 4}
	instance.Resources.Memory = InstanceMemory{Current: 64}
	fields, err := instance.Fields(t.Context())
	require.NoError(t, err)
	want := map[string]series.Unit{
		"cpu":            {Base: series.Ratio},
		"memory":         {Base: series.Bytes},
		"memory-percent": {Base: series.Ratio},
		"rx":             {Base: series.Bytes, PerSecond: true},
		"tx":             {Base: series.Bytes, PerSecond: true},
		"conns":          {},
		"reqs":           {},
		"queued":         {},
		"handled":        {PerSecond: true},
	}
	for _, p := range instance.GraphPresets() {
		require.Contains(t, want, p.Name)
		expr, err := series.Parse(p.Expr)
		require.NoError(t, err, p.Name)
		ev := expr.Eval()
		var last series.Value
		for i := range 2 {
			at := time.Unix(int64(i), 0)
			metrics := metricsOf(platform.GetInstancesMetricsResponseInstanceMetrics{
				Status: new(platform.ResponseStatusSuccess), RssBytes: 1, CpuTimeMs: uint64(1000 * i), RxBytes: 1, TxBytes: 1, Ntotal: 1,
			}, at)
			all := append(model.CloneFields(fields), metrics.Fields...)
			v, ok, err := ev.Next(at, func(path []string) (series.Value, bool, error) {
				found := model.GetFieldByPath(all, path)
				if len(found) != 1 {
					return series.Value{}, false, nil
				}
				return series.ValueOf(found[0].Value)
			})
			require.NoError(t, err, p.Name)
			require.True(t, ok || i == 0, p.Name)
			last = v
		}
		assert.Equal(t, want[p.Name], last.Unit, p.Name)
		if p.Name == "cpu" {
			assert.InDelta(t, 0.25, last.V, 1e-9, "1000 ms of CPU each second on up to 4 vCPUs")
		}
	}
}

func TestInstanceGraphFieldsTwoMetros(t *testing.T) {
	t.Parallel()
	fra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"instances":[` +
			`{"status":"success","uuid":"u1","name":"web-1","rss_bytes":5000}]}}`))
	}))
	t.Cleanup(fra.Close)
	dal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(dal.Close)
	cfg := &config.Config{Profiles: map[string]config.Profile{
		config.DefaultProfile: {Name: config.DefaultProfile, Metros: []config.Metro{
			{Name: "fra", Endpoint: fra.URL}, {Name: "dal", Endpoint: dal.URL},
		}},
	}}
	cfg.OverrideCurrentProfile(config.DefaultProfile)

	got := Instance{}.GraphFields(config.WithConfig(t.Context(), cfg), []model.Model{
		Instance{Metro: "fra", Name: "web-1", UUID: "u1"},
		Instance{Metro: "fra", Name: "web-3", UUID: "u3"},
		Instance{Metro: "dal", Name: "web-2", UUID: "u2"},
	})
	require.Len(t, got, 3)
	require.ErrorIs(t, got[1].Err, errNoMetrics, "the error of dal is not on an instance of fra")
	require.ErrorContains(t, got[2].Err, `failed on "dal" client`)
}
