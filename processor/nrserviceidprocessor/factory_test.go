// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidprocessor

import (
	"testing"

	"github.com/newrelic-forks/opentelemetry-collector-contrib/processor/nrserviceidprocessor/internal/metadata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/collector/processor/xprocessor"
)

func TestStart(t *testing.T) {
	tests := []struct {
		name       string
		extensions map[component.ID]component.Component
		wantErr    string
	}{
		{
			name:       "extension is a Resolver",
			extensions: map[component.ID]component.Component{extID: &fakeResolver{}},
		},
		{
			name:       "no extensions",
			extensions: map[component.ID]component.Component{},
			wantErr:    `extension "nrserviceid" not found`,
		},
		{
			name: "same type under another name",
			extensions: map[component.ID]component.Component{
				component.MustNewIDWithName("nrserviceid", "other"): &fakeResolver{},
			},
			wantErr: `extension "nrserviceid" not found`,
		},
		{
			name:       "extension is not a Resolver",
			extensions: map[component.ID]component.Component{extID: plainComponent{}},
			wantErr:    `extension "nrserviceid" is not an nrserviceid.Resolver`,
		},
	}
	set := processortest.NewNopSettings(metadata.Type)
	cfg := &Config{Extension: extID}
	f := NewFactory()
	for _, tt := range tests {
		traces, err := f.CreateTraces(t.Context(), set, cfg, consumertest.NewNop())
		require.NoError(t, err)
		metrics, err := f.CreateMetrics(t.Context(), set, cfg, consumertest.NewNop())
		require.NoError(t, err)
		logs, err := f.CreateLogs(t.Context(), set, cfg, consumertest.NewNop())
		require.NoError(t, err)
		profiles, err := f.(xprocessor.Factory).CreateProfiles(t.Context(), set, cfg, consumertest.NewNop())
		require.NoError(t, err)

		for signal, p := range map[string]component.Component{"traces": traces, "metrics": metrics, "logs": logs, "profiles": profiles} {
			t.Run(tt.name+"/"+signal, func(t *testing.T) {
				err := p.Start(t.Context(), hostWith(tt.extensions))
				if tt.wantErr != "" {
					require.EqualError(t, err, tt.wantErr)
					return
				}
				require.NoError(t, err)
			})
		}
	}
}

// TestPipelines runs each signal through a processor built by the factory and started on a host, to
// check the wiring: Start resolves the extension and the processor declares that it mutates data.
func TestPipelines(t *testing.T) {
	ctx := t.Context()
	resolver := &fakeResolver{hits: map[string]string{"ByContainer(" + testContainerID + ")": "agent-name"}}
	host := hostWith(map[component.ID]component.Component{extID: resolver})
	set := processortest.NewNopSettings(metadata.Type)
	cfg := &Config{Extension: extID}
	f := NewFactory()
	resource := map[string]any{"container.id": testContainerID, "service.name": "old"}
	want := map[string]any{"container.id": testContainerID, "service.name": "agent-name"}

	t.Run("traces", func(t *testing.T) {
		sink := new(consumertest.TracesSink)
		p, err := f.CreateTraces(ctx, set, cfg, sink)
		require.NoError(t, err)
		require.NoError(t, p.Start(ctx, host))
		assert.True(t, p.Capabilities().MutatesData)

		td := ptrace.NewTraces()
		require.NoError(t, td.ResourceSpans().AppendEmpty().Resource().Attributes().FromRaw(resource))
		require.NoError(t, p.ConsumeTraces(ctx, td))

		require.Len(t, sink.AllTraces(), 1)
		assert.Equal(t, want, sink.AllTraces()[0].ResourceSpans().At(0).Resource().Attributes().AsRaw())
		require.NoError(t, p.Shutdown(ctx))
	})

	t.Run("metrics", func(t *testing.T) {
		sink := new(consumertest.MetricsSink)
		p, err := f.CreateMetrics(ctx, set, cfg, sink)
		require.NoError(t, err)
		require.NoError(t, p.Start(ctx, host))
		assert.True(t, p.Capabilities().MutatesData)

		md := pmetric.NewMetrics()
		require.NoError(t, md.ResourceMetrics().AppendEmpty().Resource().Attributes().FromRaw(resource))
		require.NoError(t, p.ConsumeMetrics(ctx, md))

		require.Len(t, sink.AllMetrics(), 1)
		assert.Equal(t, want, sink.AllMetrics()[0].ResourceMetrics().At(0).Resource().Attributes().AsRaw())
		require.NoError(t, p.Shutdown(ctx))
	})

	t.Run("logs", func(t *testing.T) {
		sink := new(consumertest.LogsSink)
		p, err := f.CreateLogs(ctx, set, cfg, sink)
		require.NoError(t, err)
		require.NoError(t, p.Start(ctx, host))
		assert.True(t, p.Capabilities().MutatesData)

		ld := plog.NewLogs()
		require.NoError(t, ld.ResourceLogs().AppendEmpty().Resource().Attributes().FromRaw(resource))
		require.NoError(t, p.ConsumeLogs(ctx, ld))

		require.Len(t, sink.AllLogs(), 1)
		assert.Equal(t, want, sink.AllLogs()[0].ResourceLogs().At(0).Resource().Attributes().AsRaw())
		require.NoError(t, p.Shutdown(ctx))
	})

	t.Run("profiles", func(t *testing.T) {
		sink := new(consumertest.ProfilesSink)
		p, err := f.(xprocessor.Factory).CreateProfiles(ctx, set, cfg, sink)
		require.NoError(t, err)
		require.NoError(t, p.Start(ctx, host))
		assert.True(t, p.Capabilities().MutatesData)

		pd := pprofile.NewProfiles()
		require.NoError(t, pd.ResourceProfiles().AppendEmpty().Resource().Attributes().FromRaw(resource))
		require.NoError(t, p.ConsumeProfiles(ctx, pd))

		require.Len(t, sink.AllProfiles(), 1)
		assert.Equal(t, want, sink.AllProfiles()[0].ResourceProfiles().At(0).Resource().Attributes().AsRaw())
		require.NoError(t, p.Shutdown(ctx))
	})
}
