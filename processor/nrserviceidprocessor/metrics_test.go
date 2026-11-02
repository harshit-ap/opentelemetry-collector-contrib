// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

// metricKinds builds a metric of each data point type and returns an appender of its points' attributes.
var metricKinds = []struct {
	name string
	add  func(pmetric.Metric) func() pcommon.Map
}{
	{"gauge", func(m pmetric.Metric) func() pcommon.Map {
		dps := m.SetEmptyGauge().DataPoints()
		return func() pcommon.Map { return dps.AppendEmpty().Attributes() }
	}},
	{"sum", func(m pmetric.Metric) func() pcommon.Map {
		dps := m.SetEmptySum().DataPoints()
		return func() pcommon.Map { return dps.AppendEmpty().Attributes() }
	}},
	{"histogram", func(m pmetric.Metric) func() pcommon.Map {
		dps := m.SetEmptyHistogram().DataPoints()
		return func() pcommon.Map { return dps.AppendEmpty().Attributes() }
	}},
	{"exponential histogram", func(m pmetric.Metric) func() pcommon.Map {
		dps := m.SetEmptyExponentialHistogram().DataPoints()
		return func() pcommon.Map { return dps.AppendEmpty().Attributes() }
	}},
	{"summary", func(m pmetric.Metric) func() pcommon.Map {
		dps := m.SetEmptySummary().DataPoints()
		return func() pcommon.Map { return dps.AppendEmpty().Attributes() }
	}},
}

func TestMetricDataPoints(t *testing.T) {
	const cid = testContainerID
	obiResource := func() map[string]any {
		return map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1"}
	}
	tests := []struct {
		name      string
		resource  map[string]any
		hits      map[string]string
		points    []map[string]any
		want      []map[string]any // nil: the points are left as received
		wantCalls []string
	}{
		{
			name:     "rule 2 hit renames the points that repeat the old name",
			resource: obiResource(),
			hits:     map[string]string{"ByOBI(svc,i1)": agentName},
			points: []map[string]any{
				{"service.name": "svc", "job": "svc", "k": "v"},
				{"service.name": "svc", "job": "ns/svc"},
				{"service.name": "other", "job": "other"},
				{"job": "ns/xsvc"},
				{"service.name": int64(1)},
				{},
			},
			want: []map[string]any{
				{"service.name": agentName, "job": agentName, "k": "v"},
				{"service.name": agentName, "job": "ns/" + agentName},
				{"service.name": "other", "job": "other"},
				{"job": "ns/xsvc"},
				{"service.name": int64(1)},
				{},
			},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:      "rule 2 miss leaves the points",
			resource:  obiResource(),
			points:    []map[string]any{{"service.name": "svc", "job": "svc"}},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:      "a hit under another rule leaves the points",
			resource:  map[string]any{"container.id": cid, "service.name": "svc"},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			points:    []map[string]any{{"service.name": "svc", "job": "svc"}},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},
		{
			name:     "a target.info point under a resource without the OBI key is renamed from its own service.name",
			resource: map[string]any{},
			hits:     map[string]string{"ByOBI(svc,i1)": agentName},
			points: []map[string]any{
				{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1", "job": "ns/svc", "k": "v"},
			},
			want: []map[string]any{
				{"telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1", "job": "ns/" + agentName, "k": "v"},
			},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:      "a target.info point that misses is left alone",
			resource:  map[string]any{},
			points:    []map[string]any{{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1", "job": "svc"}},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:     "a target.info point is looked up whatever rule the resource selected",
			resource: map[string]any{"container.id": cid},
			hits:     map[string]string{"ByContainer(" + cid + ")": "x", "ByOBI(svc,i1)": agentName},
			points: []map[string]any{
				{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1"},
			},
			want: []map[string]any{
				{"telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1"},
			},
			wantCalls: []string{"ByContainer(" + cid + ")", "ByOBI(svc,i1)"},
		},
		{
			name:     "a point with its own OBI key is renamed from its own lookup, not the resource's",
			resource: map[string]any{"telemetry.distro.name": testDistro, "service.name": "A", "service.instance.id": "i1"},
			hits:     map[string]string{"ByOBI(A,i1)": "NA", "ByOBI(B,i2)": "NB"},
			points: []map[string]any{
				{"telemetry.distro.name": testDistro, "service.name": "B", "service.instance.id": "i2", "job": "B"},
				{"service.name": "A", "job": "A"},
			},
			want: []map[string]any{
				{"telemetry.distro.name": testDistro, "service.name": "NB", "service.instance.id": "i2", "job": "NB"},
				{"service.name": "NA", "job": "NA"},
			},
			wantCalls: []string{"ByOBI(A,i1)", "ByOBI(B,i2)"},
		},
		{
			name:     "a point whose own lookup misses is left alone even when it repeats the resource's old name",
			resource: map[string]any{"telemetry.distro.name": testDistro, "service.name": "A", "service.instance.id": "i1"},
			hits:     map[string]string{"ByOBI(A,i1)": "NA"},
			points: []map[string]any{
				{"telemetry.distro.name": testDistro, "service.name": "A", "service.instance.id": "i9", "job": "A"},
			},
			wantCalls: []string{"ByOBI(A,i1)", "ByOBI(A,i9)"},
		},
		{
			name:     "a point without service.instance.id has no OBI key and takes the resource's rename",
			resource: obiResource(),
			hits:     map[string]string{"ByOBI(svc,i1)": agentName},
			points: []map[string]any{
				{"telemetry.distro.name": testDistro, "service.name": "svc", "job": "svc"},
			},
			want: []map[string]any{
				{"telemetry.distro.name": testDistro, "service.name": agentName, "job": agentName},
			},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:     "a point with another distro name has no OBI key",
			resource: map[string]any{},
			hits:     map[string]string{"ByOBI(svc,i1)": agentName},
			points: []map[string]any{
				{"telemetry.distro.name": "other", "service.name": "svc", "service.instance.id": "i1"},
			},
		},
	}
	for _, tt := range tests {
		for _, kind := range metricKinds {
			t.Run(tt.name+"/"+kind.name, func(t *testing.T) {
				md := pmetric.NewMetrics()
				rm := md.ResourceMetrics().AppendEmpty()
				require.NoError(t, rm.Resource().Attributes().FromRaw(tt.resource))
				add := kind.add(rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty())
				points := make([]pcommon.Map, len(tt.points))
				for i, attrs := range tt.points {
					points[i] = add()
					require.NoError(t, points[i].FromRaw(attrs))
				}

				r := &fakeResolver{hits: tt.hits}
				_, err := (&nrServiceID{resolver: r}).processMetrics(t.Context(), md)
				require.NoError(t, err)

				want := tt.want
				if want == nil {
					want = tt.points
				}
				got := make([]map[string]any, len(points))
				for i, attrs := range points {
					got[i] = attrs.AsRaw()
				}
				assert.Equal(t, want, got)
				assert.Equal(t, tt.wantCalls, r.calls)
			})
		}
	}
}

// A rename found for one resource must not reach the points of the next.
func TestMetricRenameStaysWithinItsResource(t *testing.T) {
	md := pmetric.NewMetrics()
	var points []pcommon.Map
	for _, resource := range []map[string]any{
		{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1"},
		{"host.name": "h1"},
	} {
		rm := md.ResourceMetrics().AppendEmpty()
		require.NoError(t, rm.Resource().Attributes().FromRaw(resource))
		dp := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty()
		require.NoError(t, dp.Attributes().FromRaw(map[string]any{"service.name": "svc", "job": "svc"}))
		points = append(points, dp.Attributes())
	}

	r := &fakeResolver{hits: map[string]string{"ByOBI(svc,i1)": agentName}}
	_, err := (&nrServiceID{resolver: r}).processMetrics(t.Context(), md)
	require.NoError(t, err)

	assert.Equal(t, map[string]any{"service.name": agentName, "job": agentName}, points[0].AsRaw())
	assert.Equal(t, map[string]any{"service.name": "svc", "job": "svc"}, points[1].AsRaw())
}
