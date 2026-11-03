// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidprocessor

import (
	"fmt"
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pprofile"
)

const (
	profileTime     = pcommon.Timestamp(1_700_002_000_000_000_000)
	profileDuration = 5_000_000_000
	profilerScope   = "go.opentelemetry.io/ebpf-profiler"
)

// rewriteProfile runs one resource, holding one profile under a scope named scope, through the profiles path.
func rewriteProfile(t *testing.T, r *fakeResolver, scope string, attrs map[string]any) map[string]any {
	t.Helper()
	pd := pprofile.NewProfiles()
	rp := pd.ResourceProfiles().AppendEmpty()
	require.NoError(t, rp.Resource().Attributes().FromRaw(attrs))
	sp := rp.ScopeProfiles().AppendEmpty()
	sp.Scope().SetName(scope)
	profile := sp.Profiles().AppendEmpty()
	profile.SetTime(profileTime)
	profile.SetDurationNano(profileDuration)
	out, err := (&nrServiceID{resolver: r}).processProfiles(t.Context(), pd)
	require.NoError(t, err)
	return out.ResourceProfiles().At(0).Resource().Attributes().AsRaw()
}

func with(attrs map[string]any, key string, value any) map[string]any {
	out := maps.Clone(attrs)
	out[key] = value
	return out
}

func TestProfilerRule(t *testing.T) {
	const cid = testContainerID
	profiler := func(containerID string, pid int, exe string) string {
		return fmt.Sprintf("ByProfilerPID(%s,%d,%s,%d,%d)", containerID, pid, exe, profileTime, profileTime+profileDuration)
	}
	sampled := map[string]any{"container.id": cid, "process.pid": int64(5000), "process.executable.name": "python3.11"}
	tests := []struct {
		name      string
		scope     string
		attrs     map[string]any
		hits      map[string]string
		want      map[string]any // nil: the resource is left as received
		wantCalls []string
	}{
		{
			name:  "the profiler as a collector receiver",
			scope: profilerScope, attrs: sampled,
			hits:      map[string]string{profiler(cid, 5000, "python3.11"): agentName},
			want:      with(sampled, "service.name", agentName),
			wantCalls: []string{profiler(cid, 5000, "python3.11")},
		},
		{
			name:  "the standalone profiler",
			scope: "/usr/local/bin/ebpf-profiler", attrs: sampled,
			hits:      map[string]string{profiler(cid, 5000, "python3.11"): agentName},
			want:      with(sampled, "service.name", agentName),
			wantCalls: []string{profiler(cid, 5000, "python3.11")},
		},
		{
			name:  "the standalone profiler started from its directory",
			scope: "./ebpf-profiler", attrs: sampled,
			hits:      map[string]string{profiler(cid, 5000, "python3.11"): agentName},
			want:      with(sampled, "service.name", agentName),
			wantCalls: []string{profiler(cid, 5000, "python3.11")},
		},
		{
			name:  "a service.name from the process's environment is rewritten",
			scope: profilerScope, attrs: with(sampled, "service.name", "from-env"),
			hits:      map[string]string{profiler(cid, 5000, "python3.11"): agentName},
			want:      with(sampled, "service.name", agentName),
			wantCalls: []string{profiler(cid, 5000, "python3.11")},
		},
		{
			name:  "a non-string service.name is left",
			scope: profilerScope, attrs: with(sampled, "service.name", int64(7)),
			hits:      map[string]string{profiler(cid, 5000, "python3.11"): agentName},
			wantCalls: []string{profiler(cid, 5000, "python3.11")},
		},
		{
			name:  "a host process",
			scope: profilerScope, attrs: map[string]any{"process.pid": int64(5000), "process.executable.name": "nginx"},
			hits:      map[string]string{profiler("", 5000, "nginx"): agentName},
			want:      map[string]any{"process.pid": int64(5000), "process.executable.name": "nginx", "service.name": agentName},
			wantCalls: []string{profiler("", 5000, "nginx")},
		},
		{
			name:  "the executable from its path",
			scope: profilerScope, attrs: map[string]any{"process.pid": int64(5000), "process.executable.path": "/usr/sbin/nginx"},
			hits:      map[string]string{profiler("", 5000, "nginx"): agentName},
			want:      map[string]any{"process.pid": int64(5000), "process.executable.path": "/usr/sbin/nginx", "service.name": agentName},
			wantCalls: []string{profiler("", 5000, "nginx")},
		},
		{
			// rule 3 would read the profiler's host PID as container-local and could name a sibling.
			name:  "a miss tries no resource rule",
			scope: profilerScope, attrs: with(sampled, "service.name", "old"),
			hits: map[string]string{
				fmt.Sprintf("ByContainerPID(%s,5000,python3.11)", cid): "sibling", "ByContainer(" + cid + ")": "x",
			},
			wantCalls: []string{profiler(cid, 5000, "python3.11")},
		},
		{
			name:  "no process.pid",
			scope: profilerScope, attrs: map[string]any{"container.id": cid, "service.name": "old"},
			hits: map[string]string{"ByContainer(" + cid + ")": "x"},
		},
		{
			name:  "process.pid out of range",
			scope: profilerScope, attrs: with(sampled, "process.pid", int64(0)),
		},
		{
			name:  "a scope that only starts with the profiler's name",
			scope: "ebpf-profiler-fork", attrs: sampled,
			hits:      map[string]string{fmt.Sprintf("ByContainerPID(%s,5000,python3.11)", cid): agentName},
			want:      with(sampled, "service.name", agentName),
			wantCalls: []string{fmt.Sprintf("ByContainerPID(%s,5000,python3.11)", cid)},
		},
		{
			name:  "another sender's profile gets a name added by the resource rules",
			scope: "io.pyroscope", attrs: map[string]any{"container.id": cid, "process.pid": int64(7), "process.executable.name": "java"},
			hits:      map[string]string{fmt.Sprintf("ByContainerPID(%s,7,java)", cid): agentName},
			want:      map[string]any{"container.id": cid, "process.pid": int64(7), "process.executable.name": "java", "service.name": agentName},
			wantCalls: []string{fmt.Sprintf("ByContainerPID(%s,7,java)", cid)},
		},
		{
			name:  "another sender's miss adds nothing",
			attrs: map[string]any{"container.id": cid}, wantCalls: []string{"ByContainer(" + cid + ")"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeResolver{hits: tt.hits}
			want := tt.want
			if want == nil {
				want = tt.attrs
			}
			assert.Equal(t, want, rewriteProfile(t, r, tt.scope, tt.attrs))
			assert.Equal(t, tt.wantCalls, r.calls)
		})
	}
}

// The lookup window runs from the earliest profile's start to the latest profile's end.
func TestProfilerWindowSpansEveryProfile(t *testing.T) {
	pd := pprofile.NewProfiles()
	rp := pd.ResourceProfiles().AppendEmpty()
	rp.Resource().Attributes().PutInt("process.pid", 5000)
	rp.Resource().Attributes().PutStr("process.executable.name", "nginx")
	sp := rp.ScopeProfiles().AppendEmpty()
	sp.Scope().SetName(profilerScope)
	for _, offset := range []pcommon.Timestamp{10_000_000_000, 0} {
		p := sp.Profiles().AppendEmpty()
		p.SetTime(profileTime + offset)
		p.SetDurationNano(profileDuration)
	}
	r := &fakeResolver{}

	_, err := (&nrServiceID{resolver: r}).processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Equal(t, []string{fmt.Sprintf("ByProfilerPID(,5000,nginx,%d,%d)", profileTime, profileTime+10_000_000_000+profileDuration)}, r.calls)
}

func TestProfilerResourceWithoutProfilesIsNotLookedUp(t *testing.T) {
	pd := pprofile.NewProfiles()
	rp := pd.ResourceProfiles().AppendEmpty()
	rp.Resource().Attributes().PutInt("process.pid", 5000)
	rp.Resource().Attributes().PutStr("process.executable.name", "nginx")
	rp.ScopeProfiles().AppendEmpty().Scope().SetName(profilerScope)
	r := &fakeResolver{}

	_, err := (&nrServiceID{resolver: r}).processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Empty(t, r.calls)
}

// The profiler copies the process's OTEL_RESOURCE_ATTRIBUTES, so a key can repeat, which pcommon.Map's
// Put methods cannot build but OTLP can carry.
func TestProfilerHitRewritesEveryServiceNameKey(t *testing.T) {
	pd, err := (&pprofile.JSONUnmarshaler{}).UnmarshalProfiles(fmt.Appendf(nil, `{"resourceProfiles":[{
		"resource":{"attributes":[
			{"key":"service.name","value":{"stringValue":"a"}},
			{"key":"service.name","value":{"stringValue":"b"}},
			{"key":"service.name","value":{"intValue":"7"}},
			{"key":"process.pid","value":{"intValue":"5000"}},
			{"key":"process.executable.name","value":{"stringValue":"nginx"}}]},
		"scopeProfiles":[{"scope":{"name":%q},"profiles":[{"timeUnixNano":"%d","durationNano":"%d"}]}]}]}`,
		profilerScope, profileTime, profileDuration))
	require.NoError(t, err)
	r := &fakeResolver{hits: map[string]string{fmt.Sprintf("ByProfilerPID(,5000,nginx,%d,%d)", profileTime, profileTime+profileDuration): agentName}}

	out, err := (&nrServiceID{resolver: r}).processProfiles(t.Context(), pd)
	require.NoError(t, err)

	assert.Equal(t, [][2]any{
		{"service.name", agentName},
		{"service.name", agentName},
		{"service.name", int64(7)},
		{"process.pid", int64(5000)},
		{"process.executable.name", "nginx"},
	}, entries(out.ResourceProfiles().At(0).Resource().Attributes()))
}
