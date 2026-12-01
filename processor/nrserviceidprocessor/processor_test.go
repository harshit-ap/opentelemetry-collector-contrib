// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidprocessor

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/newrelic-forks/opentelemetry-collector-contrib/pkg/nrserviceid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

const (
	testContainerID = "0123456789abcdef"
	testDistro      = "opentelemetry-ebpf-instrumentation"
)

var extID = component.MustNewID("nrserviceid")

// fakeResolver records each call as "Method(arg,...)" and hits only the calls named in hits.
// APMAttachedByOBI calls go to attachedCalls, so calls holds only the name lookups rule selection made.
type fakeResolver struct {
	component.StartFunc
	component.ShutdownFunc

	hits          map[string]string
	calls         []string
	attached      map[string]bool
	attachedCalls []string
}

var _ nrserviceid.Resolver = (*fakeResolver)(nil)

func (f *fakeResolver) look(call string) (string, bool) {
	f.calls = append(f.calls, call)
	name, ok := f.hits[call]
	return name, ok
}

func (f *fakeResolver) ByUPID(upid string) (string, bool) {
	return f.look("ByUPID(" + upid + ")")
}

func (f *fakeResolver) ByOBI(serviceName, instanceID string) (string, bool) {
	return f.look("ByOBI(" + serviceName + "," + instanceID + ")")
}

func (f *fakeResolver) APMAttachedByOBI(serviceName, instanceID string) bool {
	call := "APMAttachedByOBI(" + serviceName + "," + instanceID + ")"
	f.attachedCalls = append(f.attachedCalls, call)
	return f.attached[call]
}

func (f *fakeResolver) ByContainerPID(containerID string, nsPID uint32, exeName string) (string, bool) {
	return f.look(fmt.Sprintf("ByContainerPID(%s,%d,%s)", containerID, nsPID, exeName))
}

func (f *fakeResolver) ByContainer(containerID string) (string, bool) {
	return f.look("ByContainer(" + containerID + ")")
}

func (f *fakeResolver) ByHostPID(hostName string, pid uint32, exeName string) (string, bool) {
	return f.look(fmt.Sprintf("ByHostPID(%s,%d,%s)", hostName, pid, exeName))
}

func (f *fakeResolver) ByProfilerPID(containerID string, pid uint32, exeName string, start, end time.Time) (string, bool) {
	return f.look(fmt.Sprintf("ByProfilerPID(%s,%d,%s,%d,%d)", containerID, pid, exeName, start.UnixNano(), end.UnixNano()))
}

// plainComponent is an extension that is not a Resolver.
type plainComponent struct {
	component.StartFunc
	component.ShutdownFunc
}

type extHost struct {
	component.Host

	extensions map[component.ID]component.Component
}

func (h extHost) GetExtensions() map[component.ID]component.Component {
	return h.extensions
}

func hostWith(extensions map[component.ID]component.Component) component.Host {
	return extHost{Host: componenttest.NewNopHost(), extensions: extensions}
}

const agentName = "agent-name"

// rewriteResource runs one resource through the traces path and returns its attributes after.
func rewriteResource(t *testing.T, r *fakeResolver, attrs map[string]any) map[string]any {
	t.Helper()
	td := ptrace.NewTraces()
	require.NoError(t, td.ResourceSpans().AppendEmpty().Resource().Attributes().FromRaw(attrs))
	out, err := (&nrServiceID{resolver: r}).processTraces(t.Context(), td)
	require.NoError(t, err)
	return out.ResourceSpans().At(0).Resource().Attributes().AsRaw()
}

func TestResourceRules(t *testing.T) {
	const cid = testContainerID
	tests := []struct {
		name      string
		attrs     map[string]any
		hits      map[string]string
		want      map[string]any // nil: the resource is left as received
		wantCalls []string
	}{
		// Rule 1: upid.
		{
			name:      "rule 1 hit rewrites service.name and appName",
			attrs:     map[string]any{"upid": "1:2:3", "service.name": "old", "appName": "old-app"},
			hits:      map[string]string{"ByUPID(1:2:3)": agentName},
			want:      map[string]any{"upid": "1:2:3", "service.name": agentName, "appName": agentName},
			wantCalls: []string{"ByUPID(1:2:3)"},
		},
		{
			name:      "rule 1 hit adds neither service.name nor appName",
			attrs:     map[string]any{"upid": "1:2:3"},
			hits:      map[string]string{"ByUPID(1:2:3)": agentName},
			wantCalls: []string{"ByUPID(1:2:3)"},
		},
		{
			name:      "rule 1 hit leaves a non-string service.name and appName",
			attrs:     map[string]any{"upid": "1:2:3", "service.name": int64(7), "appName": true},
			hits:      map[string]string{"ByUPID(1:2:3)": agentName},
			wantCalls: []string{"ByUPID(1:2:3)"},
		},
		{
			name: "rule 1 owns the resource over every other key",
			attrs: map[string]any{
				"upid": "1:2:3", "telemetry.distro.name": testDistro, "service.name": "old", "service.instance.id": "i1",
				"container.id": cid, "process.pid": int64(42),
			},
			hits: map[string]string{"ByUPID(1:2:3)": agentName, "ByOBI(old,i1)": "x", "ByContainerPID(" + cid + ",42,)": "x"},
			want: map[string]any{
				"upid": "1:2:3", "telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1",
				"container.id": cid, "process.pid": int64(42),
			},
			wantCalls: []string{"ByUPID(1:2:3)"},
		},
		{
			name:      "rule 1 miss tries no later rule",
			attrs:     map[string]any{"upid": "1:2:3", "container.id": cid, "process.pid": int64(42), "service.name": "old"},
			hits:      map[string]string{"ByContainerPID(" + cid + ",42,)": "x", "ByContainer(" + cid + ")": "x"},
			wantCalls: []string{"ByUPID(1:2:3)"},
		},
		{
			name:      "an empty upid is not a key",
			attrs:     map[string]any{"upid": "", "container.id": cid, "service.name": "old"},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			want:      map[string]any{"upid": "", "container.id": cid, "service.name": agentName},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},
		{
			name:      "a non-string upid is not a key",
			attrs:     map[string]any{"upid": int64(5), "container.id": cid, "service.name": "old"},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			want:      map[string]any{"upid": int64(5), "container.id": cid, "service.name": agentName},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},
		{
			name:      "appName is left alone by the other rules",
			attrs:     map[string]any{"container.id": cid, "service.name": "old", "appName": "keep"},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			want:      map[string]any{"container.id": cid, "service.name": agentName, "appName": "keep"},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},

		// Rule 2: OBI.
		{
			name:      "rule 2 hit renames service.name and a job equal to it",
			attrs:     map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1", "job": "svc"},
			hits:      map[string]string{"ByOBI(svc,i1)": agentName},
			want:      map[string]any{"telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1", "job": agentName},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:      "rule 2 hit keeps the namespace of a namespaced job",
			attrs:     map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1", "job": "ns/svc"},
			hits:      map[string]string{"ByOBI(svc,i1)": agentName},
			want:      map[string]any{"telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1", "job": "ns/" + agentName},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:      "rule 2 hit leaves a job that only ends in the name",
			attrs:     map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1", "job": "xsvc"},
			hits:      map[string]string{"ByOBI(svc,i1)": agentName},
			want:      map[string]any{"telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1", "job": "xsvc"},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:      "rule 2 hit leaves the namespaced job of another service",
			attrs:     map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1", "job": "ns/other"},
			hits:      map[string]string{"ByOBI(svc,i1)": agentName},
			want:      map[string]any{"telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1", "job": "ns/other"},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:      "rule 2 hit leaves a non-string job",
			attrs:     map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1", "job": int64(5)},
			hits:      map[string]string{"ByOBI(svc,i1)": agentName},
			want:      map[string]any{"telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1", "job": int64(5)},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:      "rule 2 hit adds no job",
			attrs:     map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1"},
			hits:      map[string]string{"ByOBI(svc,i1)": agentName},
			want:      map[string]any{"telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1"},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name: "rule 2 miss leaves the resource and tries no later rule",
			attrs: map[string]any{
				"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1", "job": "svc",
				"container.id": cid, "process.pid": int64(42),
			},
			hits:      map[string]string{"ByContainerPID(" + cid + ",42,)": "x", "ByContainer(" + cid + ")": "x"},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name: "rule 2 owns the resource over rule 3",
			attrs: map[string]any{
				"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1",
				"container.id": cid, "process.pid": int64(42),
			},
			hits: map[string]string{"ByOBI(svc,i1)": agentName, "ByContainerPID(" + cid + ",42,)": "x"},
			want: map[string]any{
				"telemetry.distro.name": testDistro, "service.name": agentName, "service.instance.id": "i1",
				"container.id": cid, "process.pid": int64(42),
			},
			wantCalls: []string{"ByOBI(svc,i1)"},
		},
		{
			name:      "rule 2 needs the OBI distro name",
			attrs:     map[string]any{"telemetry.distro.name": "other", "service.name": "svc", "service.instance.id": "i1", "container.id": cid},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			want:      map[string]any{"telemetry.distro.name": "other", "service.name": agentName, "service.instance.id": "i1", "container.id": cid},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},
		{
			name:      "rule 2 needs service.instance.id",
			attrs:     map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "container.id": cid},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			want:      map[string]any{"telemetry.distro.name": testDistro, "service.name": agentName, "container.id": cid},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},
		{
			name:      "rule 2 needs a string service.name",
			attrs:     map[string]any{"telemetry.distro.name": testDistro, "service.name": int64(1), "service.instance.id": "i1", "container.id": cid},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},
		{
			name:      "the job rename belongs to rule 2 alone",
			attrs:     map[string]any{"container.id": cid, "service.name": "old", "job": "old"},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			want:      map[string]any{"container.id": cid, "service.name": agentName, "job": "old"},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},

		// Rule 3: container ID and PID.
		{
			name:      "rule 3 hit passes the executable name",
			attrs:     map[string]any{"container.id": cid, "process.pid": int64(42), "process.executable.name": "java", "service.name": "old"},
			hits:      map[string]string{"ByContainerPID(" + cid + ",42,java)": agentName},
			want:      map[string]any{"container.id": cid, "process.pid": int64(42), "process.executable.name": "java", "service.name": agentName},
			wantCalls: []string{"ByContainerPID(" + cid + ",42,java)"},
		},
		{
			name:      "rule 3 passes no executable name when the resource has none",
			attrs:     map[string]any{"container.id": cid, "process.pid": int64(42), "service.name": "old"},
			hits:      map[string]string{"ByContainerPID(" + cid + ",42,)": agentName},
			want:      map[string]any{"container.id": cid, "process.pid": int64(42), "service.name": agentName},
			wantCalls: []string{"ByContainerPID(" + cid + ",42,)"},
		},
		{
			name:      "the executable is the base name of the path",
			attrs:     map[string]any{"container.id": cid, "process.pid": int64(42), "process.executable.path": "/usr/local/bin/python3.11", "service.name": "old"},
			hits:      map[string]string{"ByContainerPID(" + cid + ",42,python3.11)": agentName},
			want:      map[string]any{"container.id": cid, "process.pid": int64(42), "process.executable.path": "/usr/local/bin/python3.11", "service.name": agentName},
			wantCalls: []string{"ByContainerPID(" + cid + ",42,python3.11)"},
		},
		{
			name: "the executable name wins over the path",
			attrs: map[string]any{
				"container.id": cid, "process.pid": int64(42), "process.executable.name": "java", "process.executable.path": "/x/node", "service.name": "old",
			},
			hits: map[string]string{"ByContainerPID(" + cid + ",42,java)": agentName},
			want: map[string]any{
				"container.id": cid, "process.pid": int64(42), "process.executable.name": "java", "process.executable.path": "/x/node", "service.name": agentName,
			},
			wantCalls: []string{"ByContainerPID(" + cid + ",42,java)"},
		},
		{
			name: "an empty executable name falls back to the path",
			attrs: map[string]any{
				"container.id": cid, "process.pid": int64(42), "process.executable.name": "", "process.executable.path": "/x/node", "service.name": "old",
			},
			hits: map[string]string{"ByContainerPID(" + cid + ",42,node)": agentName},
			want: map[string]any{
				"container.id": cid, "process.pid": int64(42), "process.executable.name": "", "process.executable.path": "/x/node", "service.name": agentName,
			},
			wantCalls: []string{"ByContainerPID(" + cid + ",42,node)"},
		},
		{
			name: "a non-string executable name falls back to the path",
			attrs: map[string]any{
				"container.id": cid, "process.pid": int64(42), "process.executable.name": int64(1), "process.executable.path": "/x/node", "service.name": "old",
			},
			hits: map[string]string{"ByContainerPID(" + cid + ",42,node)": agentName},
			want: map[string]any{
				"container.id": cid, "process.pid": int64(42), "process.executable.name": int64(1), "process.executable.path": "/x/node", "service.name": agentName,
			},
			wantCalls: []string{"ByContainerPID(" + cid + ",42,node)"},
		},
		{
			name: "an empty path leaves the executable empty",
			attrs: map[string]any{
				"container.id": cid, "process.pid": int64(42), "process.executable.path": "", "service.name": "old",
			},
			hits: map[string]string{"ByContainerPID(" + cid + ",42,)": agentName},
			want: map[string]any{
				"container.id": cid, "process.pid": int64(42), "process.executable.path": "", "service.name": agentName,
			},
			wantCalls: []string{"ByContainerPID(" + cid + ",42,)"},
		},
		{
			name:      "rule 3 miss falls through to neither ByContainer nor ByHostPID",
			attrs:     map[string]any{"container.id": cid, "process.pid": int64(42), "service.name": "old"},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName, "ByHostPID(,42,)": agentName},
			wantCalls: []string{"ByContainerPID(" + cid + ",42,)"},
		},
		{
			name:      "rule 3 needs an int process.pid",
			attrs:     map[string]any{"container.id": cid, "process.pid": "42", "service.name": "old"},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			want:      map[string]any{"container.id": cid, "process.pid": "42", "service.name": agentName},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},

		// Rule 4: container ID.
		{
			name:      "rule 4 hit",
			attrs:     map[string]any{"container.id": cid, "service.name": "old"},
			hits:      map[string]string{"ByContainer(" + cid + ")": agentName},
			want:      map[string]any{"container.id": cid, "service.name": agentName},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},
		{
			name:      "rule 4 miss leaves the resource",
			attrs:     map[string]any{"container.id": cid, "service.name": "old"},
			wantCalls: []string{"ByContainer(" + cid + ")"},
		},
		{
			name:  "an empty container.id selects no rule and bars rule 5",
			attrs: map[string]any{"container.id": "", "process.pid": int64(42), "service.name": "old"},
			hits:  map[string]string{"ByHostPID(,42,)": agentName},
		},
		{
			name:  "a non-string container.id selects no rule and bars rule 5",
			attrs: map[string]any{"container.id": int64(5), "process.pid": int64(42), "service.name": "old"},
			hits:  map[string]string{"ByHostPID(,42,)": agentName},
		},

		// Rule 5: host PID.
		{
			name:      "rule 5 hit passes host.name and the executable name",
			attrs:     map[string]any{"process.pid": int64(42), "host.name": "h1", "process.executable.name": "java", "service.name": "old"},
			hits:      map[string]string{"ByHostPID(h1,42,java)": agentName},
			want:      map[string]any{"process.pid": int64(42), "host.name": "h1", "process.executable.name": "java", "service.name": agentName},
			wantCalls: []string{"ByHostPID(h1,42,java)"},
		},
		{
			name:      "rule 5 miss leaves the resource",
			attrs:     map[string]any{"process.pid": int64(42), "host.name": "h1", "process.executable.name": "java", "service.name": "old"},
			wantCalls: []string{"ByHostPID(h1,42,java)"},
		},
		{
			name:      "rule 5 passes an empty host.name when there is none",
			attrs:     map[string]any{"process.pid": int64(42), "service.name": "old"},
			wantCalls: []string{"ByHostPID(,42,)"},
		},
		{
			name:  "rule 5 needs an int process.pid",
			attrs: map[string]any{"process.pid": "42", "host.name": "h1", "service.name": "old"},
			hits:  map[string]string{"ByHostPID(h1,0,)": agentName},
		},
		{
			name:      "keys that only resemble container. and k8s. do not bar rule 5",
			attrs:     map[string]any{"process.pid": int64(42), "host.name": "h1", "container": "x", "k8sfoo": "y", "app.container.id": "z", "my.k8s.pod": "w", "service.name": "old"},
			hits:      map[string]string{"ByHostPID(h1,42,)": agentName},
			want:      map[string]any{"process.pid": int64(42), "host.name": "h1", "container": "x", "k8sfoo": "y", "app.container.id": "z", "my.k8s.pod": "w", "service.name": agentName},
			wantCalls: []string{"ByHostPID(h1,42,)"},
		},

		// No rule.
		{
			name:  "a resource without a rule key is left alone",
			attrs: map[string]any{"service.name": "old", "host.name": "h1"},
			hits:  map[string]string{"ByHostPID(h1,0,)": agentName},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeResolver{hits: tt.hits}
			want := tt.want
			if want == nil {
				want = tt.attrs
			}
			assert.Equal(t, want, rewriteResource(t, r, tt.attrs))
			assert.Equal(t, tt.wantCalls, r.calls)
		})
	}
}

func TestProcessPIDRange(t *testing.T) {
	const cid = testContainerID
	tests := []struct {
		pid   int64
		valid bool
	}{
		{pid: math.MinInt64},
		{pid: -1},
		{pid: 0},
		{pid: 1, valid: true},
		{pid: math.MaxUint32, valid: true},
		{pid: math.MaxUint32 + 1},
		{pid: math.MaxInt64},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.pid), func(t *testing.T) {
			rules := []struct {
				name  string
				attrs map[string]any
				call  string
			}{
				{
					name:  "rule 3",
					attrs: map[string]any{"container.id": cid, "process.pid": tt.pid, "service.name": "old"},
					call:  fmt.Sprintf("ByContainerPID(%s,%d,)", cid, tt.pid),
				},
				{
					name:  "rule 5",
					attrs: map[string]any{"host.name": "h1", "process.pid": tt.pid, "service.name": "old"},
					call:  fmt.Sprintf("ByHostPID(h1,%d,)", tt.pid),
				},
			}
			for _, rule := range rules {
				t.Run(rule.name, func(t *testing.T) {
					// The later rules would hit, so a call or a rewrite would show a fall-through.
					r := &fakeResolver{hits: map[string]string{
						rule.call: agentName, "ByContainer(" + cid + ")": "x", "ByHostPID(h1,0,)": "x",
					}}
					got := rewriteResource(t, r, rule.attrs)
					if tt.valid {
						assert.Equal(t, agentName, got["service.name"])
						assert.Equal(t, []string{rule.call}, r.calls)
						return
					}
					assert.Equal(t, rule.attrs, got)
					assert.Empty(t, r.calls)
				})
			}
		})
	}
}

func TestHostPIDBarredByContainerOrK8sAttributes(t *testing.T) {
	for _, key := range []string{
		"container.name", "container.runtime", "container.image.name",
		"k8s.pod.name", "k8s.pod.uid", "k8s.namespace.name", "k8s.container.name", "k8s.node.name",
	} {
		t.Run(key, func(t *testing.T) {
			attrs := map[string]any{"process.pid": int64(42), "host.name": "h1", key: "v", "service.name": "old"}
			r := &fakeResolver{hits: map[string]string{"ByHostPID(h1,42,)": agentName}}
			assert.Equal(t, attrs, rewriteResource(t, r, attrs))
			assert.Empty(t, r.calls)
		})
	}
}

// entries lists a map in stored order, duplicates included.
func entries(m pcommon.Map) [][2]any {
	var out [][2]any
	for k, v := range m.All() {
		out = append(out, [2]any{k, v.AsRaw()})
	}
	return out
}

// OBI appends the app's own OTEL_RESOURCE_ATTRIBUTES, so a resource can carry a key twice, which
// pcommon.Map's Put methods cannot build but OTLP can carry.
func TestEveryServiceNameKeyIsRewritten(t *testing.T) {
	tests := []struct {
		name  string
		attrs string
		hits  map[string]string
		want  [][2]any
	}{
		{
			name: "rule 1 rewrites every string service.name and appName",
			attrs: `{"key":"upid","value":{"stringValue":"1:2:3"}},
				{"key":"service.name","value":{"stringValue":"a"}},
				{"key":"service.name","value":{"stringValue":"b"}},
				{"key":"service.name","value":{"intValue":"7"}},
				{"key":"appName","value":{"stringValue":"x"}},
				{"key":"appName","value":{"stringValue":"y"}}`,
			hits: map[string]string{"ByUPID(1:2:3)": agentName},
			want: [][2]any{
				{"upid", "1:2:3"},
				{"service.name", agentName},
				{"service.name", agentName},
				{"service.name", int64(7)},
				{"appName", agentName},
				{"appName", agentName},
			},
		},
		{
			name: "rule 2 reads the old name from the first service.name and renames every entry",
			attrs: `{"key":"telemetry.distro.name","value":{"stringValue":"opentelemetry-ebpf-instrumentation"}},
				{"key":"service.name","value":{"stringValue":"svc"}},
				{"key":"service.name","value":{"stringValue":"app-own"}},
				{"key":"service.instance.id","value":{"stringValue":"i1"}},
				{"key":"job","value":{"stringValue":"svc"}},
				{"key":"job","value":{"stringValue":"app-own"}},
				{"key":"job","value":{"stringValue":"ns/svc"}}`,
			hits: map[string]string{"ByOBI(svc,i1)": agentName},
			want: [][2]any{
				{"telemetry.distro.name", testDistro},
				{"service.name", agentName},
				{"service.name", agentName},
				{"service.instance.id", "i1"},
				{"job", agentName},
				{"job", "app-own"},
				{"job", "ns/" + agentName},
			},
		},
		{
			name: "a miss leaves every entry",
			attrs: `{"key":"upid","value":{"stringValue":"1:2:3"}},
				{"key":"service.name","value":{"stringValue":"a"}},
				{"key":"service.name","value":{"stringValue":"b"}}`,
			want: [][2]any{{"upid", "1:2:3"}, {"service.name", "a"}, {"service.name", "b"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			td, err := (&ptrace.JSONUnmarshaler{}).UnmarshalTraces([]byte(`{"resourceSpans":[{"resource":{"attributes":[` + tt.attrs + `]}}]}`))
			require.NoError(t, err)

			out, err := (&nrServiceID{resolver: &fakeResolver{hits: tt.hits}}).processTraces(t.Context(), td)
			require.NoError(t, err)
			assert.Equal(t, tt.want, entries(out.ResourceSpans().At(0).Resource().Attributes()))
		})
	}
}

// Only the resource, and for metrics its data points, are rewritten; telemetry attributes are the
// application's own.
func TestTelemetryAttributesAreNeverTouched(t *testing.T) {
	resource := map[string]any{"container.id": testContainerID, "service.name": "old"}
	own := map[string]any{"service.name": "old", "job": "old", "telemetry.distro.name": testDistro, "service.instance.id": "i1"}
	r := &fakeResolver{hits: map[string]string{"ByContainer(" + testContainerID + ")": agentName, "ByOBI(old,i1)": agentName}}
	p := &nrServiceID{resolver: r}

	t.Run("traces", func(t *testing.T) {
		td := ptrace.NewTraces()
		rs := td.ResourceSpans().AppendEmpty()
		require.NoError(t, rs.Resource().Attributes().FromRaw(resource))
		span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		require.NoError(t, span.Attributes().FromRaw(own))
		require.NoError(t, span.Events().AppendEmpty().Attributes().FromRaw(own))
		require.NoError(t, span.Links().AppendEmpty().Attributes().FromRaw(own))

		out, err := p.processTraces(t.Context(), td)
		require.NoError(t, err)

		rs = out.ResourceSpans().At(0)
		assert.Equal(t, agentName, rs.Resource().Attributes().AsRaw()["service.name"])
		span = rs.ScopeSpans().At(0).Spans().At(0)
		assert.Equal(t, own, span.Attributes().AsRaw())
		assert.Equal(t, own, span.Events().At(0).Attributes().AsRaw())
		assert.Equal(t, own, span.Links().At(0).Attributes().AsRaw())
	})

	t.Run("logs", func(t *testing.T) {
		ld := plog.NewLogs()
		rl := ld.ResourceLogs().AppendEmpty()
		require.NoError(t, rl.Resource().Attributes().FromRaw(resource))
		require.NoError(t, rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Attributes().FromRaw(own))

		out, err := p.processLogs(t.Context(), ld)
		require.NoError(t, err)

		rl = out.ResourceLogs().At(0)
		assert.Equal(t, agentName, rl.Resource().Attributes().AsRaw()["service.name"])
		assert.Equal(t, own, rl.ScopeLogs().At(0).LogRecords().At(0).Attributes().AsRaw())
	})

	t.Run("profiles", func(t *testing.T) {
		pd := pprofile.NewProfiles()
		rp := pd.ResourceProfiles().AppendEmpty()
		require.NoError(t, rp.Resource().Attributes().FromRaw(resource))
		dict := pd.Dictionary()
		dict.StringTable().Append("", "service.name")
		dict.AttributeTable().AppendEmpty()
		attr := dict.AttributeTable().AppendEmpty()
		attr.SetKeyStrindex(1)
		attr.Value().SetStr("old")
		profile := rp.ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
		profile.AttributeIndices().Append(1)
		profile.Samples().AppendEmpty().AttributeIndices().Append(1)
		want := pprofile.NewProfiles()
		pd.CopyTo(want)
		want.ResourceProfiles().At(0).Resource().Attributes().PutStr("service.name", agentName)

		out, err := p.processProfiles(t.Context(), pd)
		require.NoError(t, err)

		assert.Equal(t, want, out)
	})
}

// When every lookup misses, the attach check included, each signal comes out exactly as it went in.
func TestMissPassesEverySignalThrough(t *testing.T) {
	resources := []map[string]any{
		{"upid": "1:2:3", "service.name": "old", "appName": "old-app"},
		{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1", "job": "svc"},
		{"container.id": testContainerID, "process.pid": int64(42), "process.executable.name": "java", "service.name": "old"},
		{"container.id": testContainerID, "service.name": "old"},
		{"process.pid": int64(42), "host.name": "h1", "service.name": "old"},
		{"service.name": "old"},
	}
	// Five resources select a rule; every metric also has one point with the OBI key.
	const wantCalls = 5 + 6

	tracesOf := func() ptrace.Traces {
		td := ptrace.NewTraces()
		for _, resource := range resources {
			rs := td.ResourceSpans().AppendEmpty()
			require.NoError(t, rs.Resource().Attributes().FromRaw(resource))
			rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty().Attributes().PutStr("service.name", "old")
		}
		return td
	}
	logsOf := func() plog.Logs {
		ld := plog.NewLogs()
		for _, resource := range resources {
			rl := ld.ResourceLogs().AppendEmpty()
			require.NoError(t, rl.Resource().Attributes().FromRaw(resource))
			rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Attributes().PutStr("service.name", "old")
		}
		return ld
	}
	metricsOf := func() pmetric.Metrics {
		md := pmetric.NewMetrics()
		for _, resource := range resources {
			rm := md.ResourceMetrics().AppendEmpty()
			require.NoError(t, rm.Resource().Attributes().FromRaw(resource))
			dps := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints()
			require.NoError(t, dps.AppendEmpty().Attributes().FromRaw(map[string]any{"service.name": "svc", "job": "svc"}))
			require.NoError(t, dps.AppendEmpty().Attributes().FromRaw(
				map[string]any{"telemetry.distro.name": testDistro, "service.name": "svc", "service.instance.id": "i1"},
			))
		}
		return md
	}
	profilesOf := func() pprofile.Profiles {
		pd := pprofile.NewProfiles()
		for _, resource := range resources {
			rp := pd.ResourceProfiles().AppendEmpty()
			require.NoError(t, rp.Resource().Attributes().FromRaw(resource))
			rp.ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
		}
		return pd
	}

	t.Run("traces", func(t *testing.T) {
		in, want := tracesOf(), ptrace.NewTraces()
		in.CopyTo(want)
		r := &fakeResolver{}
		out, err := (&nrServiceID{resolver: r}).processTraces(t.Context(), in)
		require.NoError(t, err)
		assert.Equal(t, want, out)
		assert.Len(t, r.calls, 5)
		assert.Equal(t, []string{"APMAttachedByOBI(svc,i1)"}, r.attachedCalls)
	})
	t.Run("logs", func(t *testing.T) {
		in, want := logsOf(), plog.NewLogs()
		in.CopyTo(want)
		r := &fakeResolver{}
		out, err := (&nrServiceID{resolver: r}).processLogs(t.Context(), in)
		require.NoError(t, err)
		assert.Equal(t, want, out)
		assert.Len(t, r.calls, 5)
		assert.Equal(t, []string{"APMAttachedByOBI(svc,i1)"}, r.attachedCalls)
	})
	t.Run("metrics", func(t *testing.T) {
		in, want := metricsOf(), pmetric.NewMetrics()
		in.CopyTo(want)
		r := &fakeResolver{}
		out, err := (&nrServiceID{resolver: r}).processMetrics(t.Context(), in)
		require.NoError(t, err)
		assert.Equal(t, want, out)
		assert.Len(t, r.calls, wantCalls)
		// The OBI resource and the six points that carry their own OBI key.
		assert.Len(t, r.attachedCalls, 1+6)
	})
	t.Run("profiles", func(t *testing.T) {
		in, want := profilesOf(), pprofile.NewProfiles()
		in.CopyTo(want)
		r := &fakeResolver{}
		out, err := (&nrServiceID{resolver: r}).processProfiles(t.Context(), in)
		require.NoError(t, err)
		assert.Equal(t, want, out)
		assert.Len(t, r.calls, 5)
		assert.Empty(t, r.attachedCalls)
	})
}
