// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidextension

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const (
	ctr22 = "fedcba9876543210fedcba"                                           // 22 characters
	ctr64 = "fedcba9876543210fedcba0123456789abcdef0123456789abcdef0123456789" // 64 characters, ctr22 is its prefix
	ctrX  = "fedcba9876543210ffffff"                                           // shares only the first 16 characters with ctr22
	ctr12 = "fedcba987654"                                                     // the first 12 characters of ctr22
	ctrB  = "0123456789abcdef0123"                                             // a different container
)

func newTestExtension(t *testing.T, entities ...entity) (*serviceIDExtension, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zap.DebugLevel)
	settings := componenttest.NewNopTelemetrySettings()
	settings.Logger = zap.New(core)
	x := newExtension(createDefaultConfig().(*Config), settings)
	x.procRoot = t.TempDir()
	x.snap.Store(newSnapshot(&response{HostName: "node-a", Entities: entities}, testBootTime))
	return x, logs
}

// statLine builds a /proc/<pid>/stat line whose field 22 is startTS.
func statLine(pid uint32, comm string, startTS uint64) string {
	fields := []string{"S", "1", "1", "1", "0", "-1", "0", "0", "0", "0", "0", "0", "0", "0", "0", "20", "0", "1", "0"}
	fields = append(fields, strconv.FormatUint(startTS, 10), "4096", "100")
	return fmt.Sprintf("%d (%s) %s\n", pid, comm, strings.Join(fields, " "))
}

func writeStat(t *testing.T, root string, pid uint32, content string) string {
	t.Helper()
	dir := filepath.Join(root, strconv.FormatUint(uint64(pid), 10))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, "stat")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func named(name string) entity { return entity{EntityName: name} }

func TestByUPID(t *testing.T) {
	tests := []struct {
		name     string
		upid     string
		entity   entity
		wantName string
		wantOK   bool
	}{
		{name: "named", upid: "0:100:5", entity: entity{UPID: "0:100:5", EntityName: "billing"}, wantName: "billing", wantOK: true},
		{name: "other upid", upid: "0:101:5", entity: entity{UPID: "0:100:5", EntityName: "billing"}},
		{name: "not parsed", upid: "00:100:5", entity: entity{UPID: "0:100:5", EntityName: "billing"}},
		{name: "empty name", upid: "0:100:5", entity: entity{UPID: "0:100:5"}},
		{name: "unknown placeholder", upid: "0:100:5", entity: entity{UPID: "0:100:5", EntityName: "unknown"}},
		{name: "k8s-case placeholder", upid: "0:100:5", entity: entity{UPID: "0:100:5", EntityName: "k8s-case"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, _ := newTestExtension(t, tt.entity)

			name, ok := x.ByUPID(tt.upid)

			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantName, name)
		})
	}
}

func TestByUPIDBeforeFirstPoll(t *testing.T) {
	x := newExtension(createDefaultConfig().(*Config), componenttest.NewNopTelemetrySettings())

	name, ok := x.ByUPID("0:100:5")

	assert.False(t, ok)
	assert.Empty(t, name)
}

func obiEntity(entityName string) entity {
	return entity{EntityName: entityName, OBIIdentity: &obiIdentity{Name: "cart", Instance: "i-1"}}
}

func TestByOBI(t *testing.T) {
	tests := []struct {
		name     string
		entities []entity
		svc, id  string
		wantName string
		wantOK   bool
	}{
		{name: "one named", entities: []entity{obiEntity("cart-otel")}, svc: "cart", id: "i-1", wantName: "cart-otel", wantOK: true},
		{
			name:     "all agree",
			entities: []entity{obiEntity("cart-otel"), obiEntity("cart-otel")},
			svc:      "cart", id: "i-1", wantName: "cart-otel", wantOK: true,
		},
		{
			name:     "names disagree",
			entities: []entity{obiEntity("cart-otel"), obiEntity("cart-apm")},
			svc:      "cart", id: "i-1",
		},
		{
			name:     "unnamed ones skipped",
			entities: []entity{obiEntity(""), obiEntity("cart-otel"), obiEntity("")},
			svc:      "cart", id: "i-1", wantName: "cart-otel", wantOK: true,
		},
		{
			name:     "unnamed skipped, named agree",
			entities: []entity{obiEntity(""), obiEntity(""), obiEntity("cart-otel"), obiEntity("cart-otel")},
			svc:      "cart", id: "i-1", wantName: "cart-otel", wantOK: true,
		},
		{
			name:     "unknown placeholder skipped",
			entities: []entity{obiEntity("cart-otel"), obiEntity("unknown")},
			svc:      "cart", id: "i-1", wantName: "cart-otel", wantOK: true,
		},
		{
			name:     "k8s-case placeholder skipped",
			entities: []entity{obiEntity("k8s-case"), obiEntity("cart-otel")},
			svc:      "cart", id: "i-1", wantName: "cart-otel", wantOK: true,
		},
		{
			name:     "unnamed skipped, names disagree",
			entities: []entity{obiEntity("cart-otel"), obiEntity(""), obiEntity("cart-apm")},
			svc:      "cart", id: "i-1",
		},
		{name: "only placeholder", entities: []entity{obiEntity("unknown")}, svc: "cart", id: "i-1"},
		{name: "only unnamed", entities: []entity{obiEntity("")}, svc: "cart", id: "i-1"},
		{
			name:     "all unnamed",
			entities: []entity{obiEntity(""), obiEntity("")},
			svc:      "cart", id: "i-1",
		},
		{
			name:     "all the same placeholder",
			entities: []entity{obiEntity("k8s-case"), obiEntity("k8s-case")},
			svc:      "cart", id: "i-1",
		},
		{name: "other instance", entities: []entity{obiEntity("cart-otel")}, svc: "cart", id: "i-2"},
		{name: "other service", entities: []entity{obiEntity("cart-otel")}, svc: "pay", id: "i-1"},
		{name: "null identity not indexed", entities: []entity{named("cart-otel")}, svc: "", id: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, _ := newTestExtension(t, tt.entities...)

			name, ok := x.ByOBI(tt.svc, tt.id)

			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantName, name)
		})
	}
}

func TestByOBIKeepsTheSnapshot(t *testing.T) {
	x, _ := newTestExtension(t, obiEntity("cart-otel"), apmOBIEntity("", true))

	_, _ = x.ByOBI("cart", "i-1")

	assert.True(t, x.APMAttachedByOBI("cart", "i-1"))
}

func apmOBIEntity(entityName string, apm bool) entity {
	e := obiEntity(entityName)
	e.APMAttached = apm
	return e
}

func TestAPMAttachedByOBI(t *testing.T) {
	keyless := named("cart-otel")
	keyless.APMAttached = true
	tests := []struct {
		name     string
		entities []entity
		svc, id  string
		want     bool
	}{
		{name: "attached", entities: []entity{apmOBIEntity("cart-apm", true)}, svc: "cart", id: "i-1", want: true},
		{name: "not attached", entities: []entity{apmOBIEntity("cart-apm", false)}, svc: "cart", id: "i-1"},
		{
			name:     "one of several attached",
			entities: []entity{apmOBIEntity("cart-apm", false), apmOBIEntity("cart-apm", true), apmOBIEntity("cart-apm", false)},
			svc:      "cart", id: "i-1", want: true,
		},
		{
			name:     "none of several attached",
			entities: []entity{apmOBIEntity("cart-apm", false), apmOBIEntity("cart-apm", false)},
			svc:      "cart", id: "i-1",
		},
		{
			name:     "one of several attached, names disagreeing",
			entities: []entity{apmOBIEntity("cart-a", false), apmOBIEntity("cart-b", true)},
			svc:      "cart", id: "i-1", want: true,
		},
		{name: "attached but unnamed", entities: []entity{apmOBIEntity("", true)}, svc: "cart", id: "i-1", want: true},
		{name: "other instance", entities: []entity{apmOBIEntity("cart-apm", true)}, svc: "cart", id: "i-2"},
		{name: "other service", entities: []entity{apmOBIEntity("cart-apm", true)}, svc: "pay", id: "i-1"},
		{name: "null identity not indexed", entities: []entity{keyless}, svc: "", id: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, _ := newTestExtension(t, tt.entities...)

			assert.Equal(t, tt.want, x.APMAttachedByOBI(tt.svc, tt.id))
		})
	}
}

func TestAPMAttachedByOBIBeforeFirstPoll(t *testing.T) {
	x := newExtension(createDefaultConfig().(*Config), componenttest.NewNopTelemetrySettings())

	assert.False(t, x.APMAttachedByOBI("cart", "i-1"))
}

func ctrEntity(containerID string, nsPID uint32, entityName string) entity {
	return entity{ContainerID: containerID, NSPID: nsPID, PID: nsPID + 1000, EntityName: entityName, ExePath: "/usr/local/bin/python3.11"}
}

func TestByContainer(t *testing.T) {
	tests := []struct {
		name     string
		entities []entity
		lookup   string
		wantName string
		wantOK   bool
	}{
		{name: "exact id", entities: []entity{ctrEntity(ctr22, 1, "cart")}, lookup: ctr22, wantName: "cart", wantOK: true},
		{name: "runtime prefix", entities: []entity{ctrEntity(ctr22, 1, "cart")}, lookup: "containerd://" + ctr22, wantName: "cart", wantOK: true},
		{name: "lookup is a prefix of the entity id", entities: []entity{ctrEntity(ctr22, 1, "cart")}, lookup: ctr12, wantName: "cart", wantOK: true},
		{name: "entity id is a prefix of the lookup", entities: []entity{ctrEntity(ctr12, 1, "cart")}, lookup: ctr64, wantName: "cart", wantOK: true},
		{name: "same first 12 characters, neither a prefix", entities: []entity{ctrEntity(ctr22, 1, "cart")}, lookup: ctrX},
		{name: "lookup of 11 characters", entities: []entity{ctrEntity(ctr22, 1, "cart")}, lookup: ctr12[:11]},
		{name: "entity id of 11 characters", entities: []entity{ctrEntity(ctr12[:11], 1, "cart")}, lookup: ctr12},
		{name: "empty lookup", entities: []entity{ctrEntity(ctr22, 1, "cart")}, lookup: ""},
		{name: "empty entity id", entities: []entity{ctrEntity("", 1, "cart")}, lookup: ""},
		{name: "other container", entities: []entity{ctrEntity(ctr22, 1, "cart")}, lookup: ctrB},
		{
			name:     "entities agree",
			entities: []entity{ctrEntity(ctr22, 1, "cart"), ctrEntity(ctr22, 2, "cart")},
			lookup:   ctr22, wantName: "cart", wantOK: true,
		},
		{
			name:     "entities disagree",
			entities: []entity{ctrEntity(ctr22, 1, "cart"), ctrEntity(ctr22, 2, "cart-sidecar")},
			lookup:   ctr22,
		},
		{
			name:     "one unnamed",
			entities: []entity{ctrEntity(ctr22, 1, "cart"), ctrEntity(ctr22, 2, "")},
			lookup:   ctr22,
		},
		{
			name:     "one unknown placeholder",
			entities: []entity{ctrEntity(ctr22, 1, "cart"), ctrEntity(ctr22, 2, "unknown")},
			lookup:   ctr22,
		},
		{
			name:     "one k8s-case placeholder",
			entities: []entity{ctrEntity(ctr22, 1, "k8s-case"), ctrEntity(ctr22, 2, "cart")},
			lookup:   ctr22,
		},
		{name: "only unnamed", entities: []entity{ctrEntity(ctr22, 1, "")}, lookup: ctr22},
		{
			name:     "all unnamed",
			entities: []entity{ctrEntity(ctr22, 1, ""), ctrEntity(ctr22, 2, "")},
			lookup:   ctr22,
		},
		{
			name:     "all the same placeholder",
			entities: []entity{ctrEntity(ctr22, 1, "unknown"), ctrEntity(ctr22, 2, "unknown")},
			lookup:   ctr22,
		},
		{
			name:     "an unrelated container does not spoil agreement",
			entities: []entity{ctrEntity(ctr22, 1, "cart"), ctrEntity(ctrX, 1, "other")},
			lookup:   ctr22, wantName: "cart", wantOK: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, _ := newTestExtension(t, tt.entities...)

			name, ok := x.ByContainer(tt.lookup)

			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantName, name)
		})
	}
}

func TestByContainerPID(t *testing.T) {
	tests := []struct {
		name      string
		entities  []entity
		container string
		nsPID     uint32
		exeName   string
		wantName  string
		wantOK    bool
	}{
		{name: "hit", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: ctr22, nsPID: 1, exeName: "python", wantName: "cart", wantOK: true},
		{name: "runtime prefix", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: "containerd://" + ctr22, nsPID: 1, exeName: "python", wantName: "cart", wantOK: true},
		{name: "short lookup id", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: ctr12, nsPID: 1, wantName: "cart", wantOK: true},
		{name: "long lookup id", entities: []entity{ctrEntity(ctr12, 1, "cart")}, container: ctr64, nsPID: 1, wantName: "cart", wantOK: true},
		{name: "no executable name skips the check", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: ctr22, nsPID: 1, wantName: "cart", wantOK: true},
		{name: "executable mismatch", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: ctr22, nsPID: 1, exeName: "java"},
		{name: "other ns_pid", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: ctr22, nsPID: 2},
		{name: "ns_pid 0 on both sides", entities: []entity{ctrEntity(ctr22, 0, "cart")}, container: ctr22, nsPID: 0},
		{name: "ns_pid 0 in the lookup", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: ctr22, nsPID: 0},
		{name: "other container", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: ctrB, nsPID: 1},
		{name: "same first 12 characters, neither a prefix", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: ctrX, nsPID: 1},
		{name: "lookup of 11 characters", entities: []entity{ctrEntity(ctr22, 1, "cart")}, container: ctr12[:11], nsPID: 1},
		{
			name:      "two entities share the ns_pid",
			entities:  []entity{ctrEntity(ctr22, 1, "cart"), ctrEntity(ctr22, 1, "cart")},
			container: ctr22, nsPID: 1,
		},
		{
			name:      "same ns_pid in another container",
			entities:  []entity{ctrEntity(ctr22, 1, "cart"), ctrEntity(ctrB, 1, "pay")},
			container: ctrB, nsPID: 1, wantName: "pay", wantOK: true,
		},
		{
			name:      "siblings with another ns_pid",
			entities:  []entity{ctrEntity(ctr22, 1, "cart"), ctrEntity(ctr22, 2, "sidecar")},
			container: ctr22, nsPID: 2, wantName: "sidecar", wantOK: true,
		},
		{name: "unnamed", entities: []entity{ctrEntity(ctr22, 1, "")}, container: ctr22, nsPID: 1},
		{name: "unknown placeholder", entities: []entity{ctrEntity(ctr22, 1, "unknown")}, container: ctr22, nsPID: 1},
		{name: "k8s-case placeholder", entities: []entity{ctrEntity(ctr22, 1, "k8s-case")}, container: ctr22, nsPID: 1},
		{
			name: "deleted executable",
			entities: []entity{{
				ContainerID: ctr22, NSPID: 1, EntityName: "cart", ExePath: "/usr/local/bin/python3.11 (deleted)",
			}},
			container: ctr22, nsPID: 1, exeName: "python", wantName: "cart", wantOK: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, _ := newTestExtension(t, tt.entities...)

			name, ok := x.ByContainerPID(tt.container, tt.nsPID, tt.exeName)

			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantName, name)
		})
	}
}

func TestExeMatches(t *testing.T) {
	tests := []struct {
		name    string
		exeName string
		exePath string
		want    bool
	}{
		{name: "version suffix on the path", exeName: "python", exePath: "/usr/local/bin/python3.11", want: true},
		{name: "version suffix on the name", exeName: "python3.11", exePath: "/usr/bin/python", want: true},
		{name: "version suffix on both", exeName: "python3", exePath: "/usr/bin/python3.11", want: true},
		{name: "same name", exeName: "nginx", exePath: "/usr/sbin/nginx", want: true},
		{name: "names are reduced to their base name", exeName: "/opt/py/python", exePath: "/usr/bin/python3.11", want: true},
		{name: "deleted binary", exeName: "nginx", exePath: "/usr/sbin/nginx (deleted)", want: true},
		{name: "deleted binary with a version", exeName: "python", exePath: "/usr/bin/python3.11 (deleted)", want: true},
		{name: "different runtimes", exeName: "java", exePath: "/usr/bin/node", want: false},
		{name: "digits in the middle are kept", exeName: "py", exePath: "/usr/bin/py3thon", want: false},
		{name: "only the trailing run is trimmed", exeName: "python3-config", exePath: "/usr/bin/python-config", want: false},
		{name: "empty name", exeName: "", exePath: "/usr/bin/python", want: false},
		{name: "empty path", exeName: "python", exePath: "", want: false},
		{name: "both reduce to nothing", exeName: "3.11", exePath: "/usr/bin/3.12", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, exeMatches(tt.exeName, tt.exePath))
		})
	}
}

func hostEntity(nsPID uint32, entityName string) entity {
	return entity{
		UPID: "0:200:2000", PID: 200, StartTS: 2000, NSPID: nsPID,
		ExePath: "/usr/local/bin/python3.11", EntityName: entityName,
	}
}

func TestByHostPID(t *testing.T) {
	tests := []struct {
		name     string
		entity   entity
		stat     string // content of /proc/200/stat; empty means no such file
		host     string
		pid      uint32
		exeName  string
		wantName string
		wantOK   bool
	}{
		{name: "hit", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "node-a", pid: 200, exeName: "python", wantName: "cart", wantOK: true},
		{name: "host name in upper case", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "NODE-A", pid: 200, exeName: "python", wantName: "cart", wantOK: true},
		{name: "fully qualified host name", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "node-a.example.com", pid: 200, exeName: "python", wantName: "cart", wantOK: true},
		{name: "fully qualified upper-case host name", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "NODE-A.Example.COM", pid: 200, exeName: "python", wantName: "cart", wantOK: true},
		{name: "foreign host", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "node-b", pid: 200, exeName: "python"},
		{name: "host name that only starts with this host's", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "node-ab", pid: 200, exeName: "python"},
		{name: "foreign domain of a longer name", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "node-a-2.example.com", pid: 200, exeName: "python"},
		{name: "no host name", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "", pid: 200, exeName: "python"},
		{name: "no executable name", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "node-a", pid: 200},
		{name: "executable mismatch", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "node-a", pid: 200, exeName: "java"},
		{name: "reused pid", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2001), host: "node-a", pid: 200, exeName: "python"},
		{name: "no stat file", entity: hostEntity(200, "cart"), host: "node-a", pid: 200, exeName: "python"},
		{name: "other pid", entity: hostEntity(200, "cart"), stat: statLine(200, "python", 2000), host: "node-a", pid: 201, exeName: "python"},
		{name: "comm holding a closing parenthesis and spaces", entity: hostEntity(200, "cart"), stat: statLine(200, "a) (b c", 2000), host: "node-a", pid: 200, exeName: "python", wantName: "cart", wantOK: true},
		{name: "stat without enough fields", entity: hostEntity(200, "cart"), stat: "200 (python) S 1 1\n", host: "node-a", pid: 200, exeName: "python"},
		{name: "stat without a closing parenthesis", entity: hostEntity(200, "cart"), stat: "200 python S 1 1\n", host: "node-a", pid: 200, exeName: "python"},
		{name: "stat start time is not a number", entity: hostEntity(200, "cart"), stat: strings.Replace(statLine(200, "python", 2000), "2000", "soon", 1), host: "node-a", pid: 200, exeName: "python"},
		{name: "ns_pid differs from pid", entity: hostEntity(7, "cart"), stat: statLine(200, "python", 2000), host: "node-a", pid: 200, exeName: "python"},
		{name: "ns_pid unread", entity: hostEntity(0, "cart"), stat: statLine(200, "python", 2000), host: "node-a", pid: 200, exeName: "python"},
		{name: "unnamed", entity: hostEntity(200, ""), stat: statLine(200, "python", 2000), host: "node-a", pid: 200, exeName: "python"},
		{name: "unknown placeholder", entity: hostEntity(200, "unknown"), stat: statLine(200, "python", 2000), host: "node-a", pid: 200, exeName: "python"},
		{name: "k8s-case placeholder", entity: hostEntity(200, "k8s-case"), stat: statLine(200, "python", 2000), host: "node-a", pid: 200, exeName: "python"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, _ := newTestExtension(t, tt.entity)
			if tt.stat != "" {
				writeStat(t, x.procRoot, 200, tt.stat)
			}

			name, ok := x.ByHostPID(tt.host, tt.pid, tt.exeName)

			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantName, name)
		})
	}
}

func TestByHostPIDBeforeFirstPoll(t *testing.T) {
	x := newExtension(createDefaultConfig().(*Config), componenttest.NewNopTelemetrySettings())
	x.procRoot = t.TempDir()
	writeStat(t, x.procRoot, 200, statLine(200, "python", 2000))

	name, ok := x.ByHostPID("node-a", 200, "python")

	assert.False(t, ok)
	assert.Empty(t, name)
}

// newDeniedStatExtension stages /proc/200/stat so that reading it fails with a permission error.
func newDeniedStatExtension(t *testing.T) (*serviceIDExtension, *observer.ObservedLogs) {
	t.Helper()
	x, logs := newTestExtension(t, hostEntity(200, "cart"))
	path := writeStat(t, x.procRoot, 200, statLine(200, "python", 2000))
	require.NoError(t, os.Chmod(path, 0))
	if _, err := os.ReadFile(path); err == nil {
		t.Skip("this user can read a file with mode 0, so a denied read cannot be staged")
	}
	return x, logs
}

func TestByHostPIDWithoutExecutableNameDoesNotReadStat(t *testing.T) {
	x, logs := newDeniedStatExtension(t)

	_, ok := x.ByHostPID("node-a", 200, "")

	assert.False(t, ok)
	assert.Zero(t, logs.Len())
}

func TestByHostPIDStatPermissionDeniedLogsOnce(t *testing.T) {
	x, logs := newDeniedStatExtension(t)

	for range 2 {
		name, ok := x.ByHostPID("node-a", 200, "python")
		assert.False(t, ok)
		assert.Empty(t, name)
	}

	warns := logs.FilterLevelExact(zap.WarnLevel).All()
	require.Len(t, warns, 1)
	assert.Contains(t, warns[0].Message, "hidepid")
	assert.Contains(t, warns[0].Message, "ProtectProc")
}

func TestByHostPIDMissingStatDoesNotLog(t *testing.T) {
	x, logs := newTestExtension(t, hostEntity(200, "cart"))

	_, ok := x.ByHostPID("node-a", 200, "python")

	assert.False(t, ok)
	assert.Zero(t, logs.Len())
}

func TestStartTimeIsReadAfterTheLastParenthesis(t *testing.T) {
	x, _ := newTestExtension(t)
	writeStat(t, x.procRoot, 200, statLine(200, "a) (b c", 2000))
	writeStat(t, x.procRoot, 201, statLine(201, "plain", 77))

	got, ok := x.startTime(200)
	assert.True(t, ok)
	assert.Equal(t, uint64(2000), got)

	got, ok = x.startTime(201)
	assert.True(t, ok)
	assert.Equal(t, uint64(77), got)
}

func TestByHostPIDWithAnEmptyAgentHostName(t *testing.T) {
	for _, host := range []string{"", ".", ".node-a"} {
		t.Run(fmt.Sprintf("%q", host), func(t *testing.T) {
			x, _ := newTestExtension(t)
			x.snap.Store(newSnapshot(&response{HostName: "", Entities: []entity{hostEntity(200, "cart")}}, testBootTime))
			writeStat(t, x.procRoot, 200, statLine(200, "python", 2000))

			_, ok := x.ByHostPID(host, 200, "python")
			assert.False(t, ok)
		})
	}
}

var testBootTime = time.Unix(1_700_000_000, 0)

// ticksAt converts the agent's start_ts, clock ticks since boot at USER_HZ=100, to the test host's wall clock.
func ticksAt(ticks int64) time.Time {
	return testBootTime.Add(time.Duration(ticks) * 10 * time.Millisecond)
}

// profiledEntity is a process holding host PID 5000.
func profiledEntity(containerID string, startTS int64, entityName string) entity {
	return entity{ContainerID: containerID, PID: 5000, NSPID: 1, StartTS: startTS, ExePath: "/usr/local/bin/python3.11", EntityName: entityName}
}

func TestByProfilerPID(t *testing.T) {
	// The profile covers 2000 s to 2005 s after boot.
	start := ticksAt(200_000)
	end := start.Add(5 * time.Second)
	tests := []struct {
		name      string
		entities  []entity
		container string
		pid       uint32
		exeName   string
		wantName  string
		wantOK    bool
	}{
		{name: "host process", entities: []entity{profiledEntity("", 100_000, "cart")}, pid: 5000, exeName: "python", wantName: "cart", wantOK: true},
		{name: "container process", entities: []entity{profiledEntity(ctr22, 100_000, "cart")}, container: ctr22, pid: 5000, exeName: "python", wantName: "cart", wantOK: true},
		{name: "runtime prefix", entities: []entity{profiledEntity(ctr22, 100_000, "cart")}, container: "containerd://" + ctr22, pid: 5000, exeName: "python", wantName: "cart", wantOK: true},
		{
			name: "sibling whose ns_pid equals the host pid",
			entities: []entity{
				profiledEntity(ctr22, 100_000, "cart-api"),
				{ContainerID: ctr22, PID: 9000, NSPID: 5000, StartTS: 100_000, ExePath: "/usr/local/bin/python3.11", EntityName: "cart-worker"},
			},
			container: ctr22, pid: 5000, exeName: "python3.11", wantName: "cart-api", wantOK: true,
		},
		{name: "other container", entities: []entity{profiledEntity(ctrB, 100_000, "cart")}, container: ctr22, pid: 5000, exeName: "python"},
		{name: "containerized process, profile without container.id", entities: []entity{profiledEntity(ctr22, 100_000, "cart")}, pid: 5000, exeName: "python", wantName: "cart", wantOK: true},
		{name: "other pid", entities: []entity{profiledEntity("", 100_000, "cart")}, pid: 5001, exeName: "python"},
		{name: "no executable name", entities: []entity{profiledEntity("", 100_000, "cart")}, pid: 5000},
		{name: "executable mismatch", entities: []entity{profiledEntity("", 100_000, "cart")}, pid: 5000, exeName: "java"},
		{name: "another version of the executable", entities: []entity{profiledEntity("", 100_000, "cart")}, pid: 5000, exeName: "python3.12", wantName: "cart", wantOK: true},
		{name: "unnamed", entities: []entity{profiledEntity("", 100_000, "")}, pid: 5000, exeName: "python"},
		{name: "unknown placeholder", entities: []entity{profiledEntity("", 100_000, "unknown")}, pid: 5000, exeName: "python"},
		{name: "started after the profile", entities: []entity{profiledEntity("", 200_700, "cart")}, pid: 5000, exeName: "python"},
		{name: "started during the profile", entities: []entity{profiledEntity("", 200_100, "cart")}, pid: 5000, exeName: "python", wantName: "cart", wantOK: true},
		// btime truncates to whole seconds, so a converted start is a lower bound on the real one.
		{name: "started as the profile ended", entities: []entity{profiledEntity("", 200_500, "cart")}, pid: 5000, exeName: "python", wantName: "cart", wantOK: true},
		{name: "started one tick after the profile ended", entities: []entity{profiledEntity("", 200_501, "cart")}, pid: 5000, exeName: "python"},
		{
			name:     "reused pid, the newer holder started a full resolution before the profile",
			entities: []entity{profiledEntity("", 100_000, "old"), profiledEntity("", 199_900, "new")},
			pid:      5000, exeName: "python", wantName: "new", wantOK: true,
		},
		{
			name:     "reused pid, the newer holder started one tick inside the resolution",
			entities: []entity{profiledEntity("", 100_000, "old"), profiledEntity("", 199_901, "new")},
			pid:      5000, exeName: "python",
		},
		{
			name:     "reused pid, the newer holder started one tick after the profile",
			entities: []entity{profiledEntity("", 100_000, "old"), profiledEntity("", 200_501, "new")},
			pid:      5000, exeName: "python", wantName: "old", wantOK: true,
		},
		{
			name:     "reused pid, the newer holder held it during the profile",
			entities: []entity{profiledEntity("", 100_000, "old"), profiledEntity("", 150_000, "new")},
			pid:      5000, exeName: "python", wantName: "new", wantOK: true,
		},
		{
			name:     "reused pid, the profile predates the newer holder",
			entities: []entity{profiledEntity("", 100_000, "old"), profiledEntity("", 206_500, "new")},
			pid:      5000, exeName: "python", wantName: "old", wantOK: true,
		},
		{
			name:     "reused pid, the newer holder started during the profile",
			entities: []entity{profiledEntity("", 100_000, "old"), profiledEntity("", 200_100, "new")},
			pid:      5000, exeName: "python",
		},
		{
			name:     "reused pid, the newer holder started within the boot time's resolution of the profile",
			entities: []entity{profiledEntity("", 100_000, "old"), profiledEntity("", 199_950, "new")},
			pid:      5000, exeName: "python",
		},
		{
			name:     "reused pid, the newer holder is unnamed",
			entities: []entity{profiledEntity("", 100_000, "old"), profiledEntity("", 150_000, "")},
			pid:      5000, exeName: "python",
		},
		{
			name:      "reused pid inside one container",
			entities:  []entity{profiledEntity(ctr22, 100_000, "old"), profiledEntity(ctr22, 150_000, "new")},
			container: ctr22, pid: 5000, exeName: "python", wantName: "new", wantOK: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, _ := newTestExtension(t, tt.entities...)

			name, ok := x.ByProfilerPID(tt.container, tt.pid, tt.exeName, start, end)

			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantName, name)
		})
	}
}

func TestByProfilerPIDWithoutABootTime(t *testing.T) {
	x, _ := newTestExtension(t)
	x.snap.Store(newSnapshot(&response{HostName: "node-a", Entities: []entity{profiledEntity("", 100_000, "cart")}}, time.Time{}))

	_, ok := x.ByProfilerPID("", 5000, "python", ticksAt(200_000), ticksAt(200_500))

	assert.False(t, ok)
}
