// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidprocessor

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

// attachedKey is the one OBI key the tests here report as attached.
const attachedKey = "APMAttachedByOBI(svc,i1)"

func obiKeyAttrs(instance string) map[string]any {
	return map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": instance}
}

func newDropResolver() *fakeResolver {
	return &fakeResolver{
		hits:     map[string]string{"ByOBI(svc,i2)": agentName, "ByUPID(1:2:3)": agentName},
		attached: map[string]bool{attachedKey: true},
	}
}

func TestAttachedOBIResourcesAreDropped(t *testing.T) {
	upidOBI := with(obiKeyAttrs("i1"), "upid", "1:2:3")
	// An SDK in the attached process can send OBI's key without OBI's distro name.
	sdk := with(obiKeyAttrs("i1"), "telemetry.distro.name", "opentelemetry-java-instrumentation")
	noDistro := map[string]any{"service.name": "svc", "service.instance.id": "i1"}
	in := []map[string]any{
		obiKeyAttrs("i1"),
		obiKeyAttrs("i2"),
		{"container.id": testContainerID, "service.name": "old"},
		upidOBI, // rule 1 owns it, so it is no OBI resource
		sdk,
		noDistro,
		{},
	}
	want := []map[string]any{
		with(obiKeyAttrs("i2"), "service.name", agentName),
		{"container.id": testContainerID, "service.name": "old"},
		with(upidOBI, "service.name", agentName),
		sdk,
		noDistro,
		{},
	}
	wantCalls := []string{"ByOBI(svc,i2)", "ByContainer(" + testContainerID + ")", "ByUPID(1:2:3)"}
	wantAttachedCalls := []string{attachedKey, "APMAttachedByOBI(svc,i2)"}

	t.Run("traces", func(t *testing.T) {
		td := ptrace.NewTraces()
		for _, attrs := range in {
			rs := td.ResourceSpans().AppendEmpty()
			require.NoError(t, rs.Resource().Attributes().FromRaw(attrs))
			rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		}
		r := newDropResolver()

		out, err := (&nrServiceID{resolver: r}).processTraces(t.Context(), td)
		require.NoError(t, err)

		var got []map[string]any
		for _, rs := range out.ResourceSpans().All() {
			got = append(got, rs.Resource().Attributes().AsRaw())
		}
		assert.Equal(t, want, got)
		assert.Equal(t, len(want), out.SpanCount())
		assert.Equal(t, wantCalls, r.calls)
		assert.Equal(t, wantAttachedCalls, r.attachedCalls)
	})
	t.Run("logs", func(t *testing.T) {
		ld := plog.NewLogs()
		for _, attrs := range in {
			rl := ld.ResourceLogs().AppendEmpty()
			require.NoError(t, rl.Resource().Attributes().FromRaw(attrs))
			rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		}
		r := newDropResolver()

		out, err := (&nrServiceID{resolver: r}).processLogs(t.Context(), ld)
		require.NoError(t, err)

		var got []map[string]any
		for _, rl := range out.ResourceLogs().All() {
			got = append(got, rl.Resource().Attributes().AsRaw())
		}
		assert.Equal(t, want, got)
		assert.Equal(t, len(want), out.LogRecordCount())
		assert.Equal(t, wantCalls, r.calls)
		assert.Equal(t, wantAttachedCalls, r.attachedCalls)
	})
	t.Run("metrics", func(t *testing.T) {
		md := pmetric.NewMetrics()
		for _, attrs := range in {
			rm := md.ResourceMetrics().AppendEmpty()
			require.NoError(t, rm.Resource().Attributes().FromRaw(attrs))
			rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty().Attributes().PutStr("k", "v")
		}
		r := newDropResolver()

		out, err := (&nrServiceID{resolver: r}).processMetrics(t.Context(), md)
		require.NoError(t, err)

		var got []map[string]any
		for _, rm := range out.ResourceMetrics().All() {
			got = append(got, rm.Resource().Attributes().AsRaw())
		}
		assert.Equal(t, want, got)
		assert.Equal(t, len(want), out.DataPointCount())
		assert.Equal(t, wantCalls, r.calls)
		assert.Equal(t, wantAttachedCalls, r.attachedCalls)
	})
}

// OBI sends no profiles, and no profile is ever dropped: an attached OBI key still only renames.
func TestProfilesAreNeverDropped(t *testing.T) {
	r := newDropResolver()
	r.hits["ByOBI(svc,i1)"] = agentName

	got := rewriteProfile(t, r, "", obiKeyAttrs("i1"))

	assert.Equal(t, with(obiKeyAttrs("i1"), "service.name", agentName), got)
	assert.Empty(t, r.attachedCalls)
}

// scopeList is one resource's scopes, each a list of metrics, each a list of point attributes.
type scopeList = [][][]map[string]any

type resourceShape struct {
	attrs  map[string]any
	scopes scopeList
}

// putSorted puts string attributes in key order, so that two batches built from one shape compare equal.
func putSorted(m pcommon.Map, attrs map[string]any) {
	for _, k := range slices.Sorted(maps.Keys(attrs)) {
		m.PutStr(k, attrs[k].(string))
	}
}

func metricsOfShape(add func(pmetric.Metric) func() pcommon.Map, resources []resourceShape) pmetric.Metrics {
	md := pmetric.NewMetrics()
	for _, r := range resources {
		rm := md.ResourceMetrics().AppendEmpty()
		putSorted(rm.Resource().Attributes(), r.attrs)
		for _, scope := range r.scopes {
			ms := rm.ScopeMetrics().AppendEmpty().Metrics()
			for _, points := range scope {
				appendPoint := add(ms.AppendEmpty())
				for _, attrs := range points {
					putSorted(appendPoint(), attrs)
				}
			}
		}
	}
	return md
}

// metricsJSON compares batches without telling a nil slice from an emptied one.
func metricsJSON(t *testing.T, md pmetric.Metrics) string {
	t.Helper()
	b, err := (&pmetric.JSONMarshaler{}).MarshalMetrics(md)
	require.NoError(t, err)
	return string(b)
}

func TestAttachedOBIPointsAreDropped(t *testing.T) {
	attachedPoint := obiKeyAttrs("i1")
	point := map[string]any{"k": "v"}
	tests := []struct {
		name     string
		in, want []resourceShape
	}{
		{
			name: "the point goes, with the metric, scope and resource it empties",
			in:   []resourceShape{{scopes: scopeList{{{attachedPoint}}}}},
		},
		{
			name: "a metric keeps its other points",
			in:   []resourceShape{{scopes: scopeList{{{attachedPoint, point}}}}},
			want: []resourceShape{{scopes: scopeList{{{point}}}}},
		},
		{
			name: "a scope keeps its other metrics",
			in:   []resourceShape{{scopes: scopeList{{{attachedPoint}, {point}}}}},
			want: []resourceShape{{scopes: scopeList{{{point}}}}},
		},
		{
			name: "a resource keeps its other scopes",
			in:   []resourceShape{{scopes: scopeList{{{attachedPoint}}, {{point}}}}},
			want: []resourceShape{{scopes: scopeList{{{point}}}}},
		},
		{
			name: "the batch keeps its other resources",
			in: []resourceShape{
				{attrs: map[string]any{"host.name": "a"}, scopes: scopeList{{{attachedPoint}}}},
				{attrs: map[string]any{"host.name": "b"}, scopes: scopeList{{{point}}}},
			},
			want: []resourceShape{{attrs: map[string]any{"host.name": "b"}, scopes: scopeList{{{point}}}}},
		},
		{
			name: "a resource, scope or metric that arrived empty stays",
			in: []resourceShape{
				{attrs: map[string]any{"host.name": "a"}},
				{attrs: map[string]any{"host.name": "b"}, scopes: scopeList{{}, {{}}, {{attachedPoint}}}},
			},
			want: []resourceShape{
				{attrs: map[string]any{"host.name": "a"}},
				{attrs: map[string]any{"host.name": "b"}, scopes: scopeList{{}, {{}}}},
			},
		},
		{
			name: "under a kept OBI resource the attached point goes and the rest is renamed",
			in: []resourceShape{{
				attrs:  obiKeyAttrs("i2"),
				scopes: scopeList{{{attachedPoint, {"service.name": "svc", "job": "svc"}}}},
			}},
			want: []resourceShape{{
				attrs:  with(obiKeyAttrs("i2"), "service.name", agentName),
				scopes: scopeList{{{{"service.name": agentName, "job": agentName}}}},
			}},
		},
		{
			name: "a point with the attached key but no OBI distro name stays",
			in: []resourceShape{{scopes: scopeList{{{
				with(attachedPoint, "telemetry.distro.name", "opentelemetry-java-instrumentation"),
				{"service.name": "svc", "service.instance.id": "i1"},
			}}}}},
			want: []resourceShape{{scopes: scopeList{{{
				with(attachedPoint, "telemetry.distro.name", "opentelemetry-java-instrumentation"),
				{"service.name": "svc", "service.instance.id": "i1"},
			}}}}},
		},
		{
			name: "a point of an unattached process stays",
			in:   []resourceShape{{scopes: scopeList{{{obiKeyAttrs("i3")}}}}},
			want: []resourceShape{{scopes: scopeList{{{obiKeyAttrs("i3")}}}}},
		},
	}
	for _, tt := range tests {
		for _, kind := range metricKinds {
			t.Run(tt.name+"/"+kind.name, func(t *testing.T) {
				r := newDropResolver()

				out, err := (&nrServiceID{resolver: r}).processMetrics(t.Context(), metricsOfShape(kind.add, tt.in))
				require.NoError(t, err)

				assert.JSONEq(t, metricsJSON(t, metricsOfShape(kind.add, tt.want)), metricsJSON(t, out))
				assert.NotContains(t, r.calls, "ByOBI(svc,i1)")
			})
		}
	}
}

// A metric without a data type has no points to drop, so emptying its neighbor leaves it in place.
func TestMetricWithoutATypeStays(t *testing.T) {
	md := pmetric.NewMetrics()
	ms := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
	ms.AppendEmpty().SetName("untyped")
	putSorted(ms.AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty().Attributes(), obiKeyAttrs("i1"))

	out, err := (&nrServiceID{resolver: newDropResolver()}).processMetrics(t.Context(), md)
	require.NoError(t, err)

	require.Equal(t, 1, out.ResourceMetrics().Len())
	ms = out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	require.Equal(t, 1, ms.Len())
	assert.Equal(t, "untyped", ms.At(0).Name())
}
