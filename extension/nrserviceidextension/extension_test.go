// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidextension

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

const emptyBody = `{"host_name":"node-a","entities":[]}`

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(b)
}

func serveBody(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func serveStatus(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

// serveSequence answers request i with handlers[i] and every later request with the last one.
func serveSequence(handlers ...http.HandlerFunc) http.Handler {
	var n atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1)) - 1
		handlers[min(i, len(handlers)-1)](w, r)
	})
}

type pollFixture struct {
	t      *testing.T
	x      *serviceIDExtension
	client *http.Client
	logs   *observer.ObservedLogs
	srv    *httptest.Server
}

func newPollFixture(t *testing.T, h http.Handler, mutate ...func(*Config)) *pollFixture {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	cfg := createDefaultConfig().(*Config)
	cfg.ClientConfig.Endpoint = srv.URL
	for _, m := range mutate {
		m(cfg)
	}
	core, logs := observer.New(zap.DebugLevel)
	settings := componenttest.NewNopTelemetrySettings()
	settings.Logger = zap.New(core)

	client, err := cfg.ClientConfig.ToClient(t.Context(), nil, settings)
	require.NoError(t, err)
	t.Cleanup(client.CloseIdleConnections)
	x := newExtension(cfg, settings)
	x.procRoot = t.TempDir()
	writeProcStat(t, x.procRoot, fmt.Sprintf("btime %d\n", testBootTime.Unix()))
	return &pollFixture{t: t, x: x, client: client, logs: logs, srv: srv}
}

// writeProcStat writes /proc/stat with content between the cpu lines and the counters that surround btime.
func writeProcStat(t *testing.T, root, content string) {
	t.Helper()
	stat := "cpu  10 0 20 300 0 0 0 0 0 0\ncpu0 10 0 20 300 0 0 0 0 0 0\n" + content + "processes 4242\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "stat"), []byte(stat), 0o600))
}

func TestPollReadsTheBootTime(t *testing.T) {
	f := newPollFixture(t, serveBody(readTestdata(t, "k8s_entity.json")))

	f.poll()

	assert.Equal(t, testBootTime, f.x.snap.Load().bootTime)
	assert.Zero(t, f.logs.Len())
}

// Without a boot time only the profiler lookup misses, so the poll still publishes and warns once.
func TestPollWithoutABootTimeWarnsOnce(t *testing.T) {
	for name, stat := range map[string]string{
		"no stat file":        "",
		"no btime line":       "intr 0\n",
		"btime not a number":  "btime soon\n",
		"btime without value": "btime\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newPollFixture(t, serveBody(readTestdata(t, "k8s_entity.json")))
			f.x.procRoot = t.TempDir()
			if stat != "" {
				writeProcStat(t, f.x.procRoot, stat)
			}

			f.poll()
			f.poll()

			assert.True(t, f.x.snap.Load().bootTime.IsZero())
			_, ok := f.x.ByUPID("0:200:2000")
			assert.True(t, ok)
			warns := f.logs.FilterLevelExact(zap.WarnLevel).All()
			require.Len(t, warns, 1)
			assert.Contains(t, warns[0].Message, "btime")
		})
	}
}

func (f *pollFixture) poll() { f.x.poll(f.t.Context(), f.client) }

func TestPollPublishesTheAgentExamples(t *testing.T) {
	var requests []*http.Request
	h := serveSequence(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r)
		serveBody(readTestdata(t, "k8s_entity.json"))(w, r)
	})
	f := newPollFixture(t, h)

	f.poll()

	require.Len(t, requests, 1)
	assert.Equal(t, http.MethodGet, requests[0].Method)
	assert.Equal(t, "/v1/entities", requests[0].URL.Path)
	assert.Empty(t, requests[0].URL.RawQuery)

	name, ok := f.x.ByUPID("0:200:2000")
	assert.True(t, ok)
	assert.Equal(t, "cart-otel", name)
	name, ok = f.x.ByContainer("containerd://fedcba9876543210fedcba")
	assert.True(t, ok)
	assert.Equal(t, "cart-otel", name)
	name, ok = f.x.ByContainerPID("fedcba9876543210fedcba", 1, "python")
	assert.True(t, ok)
	assert.Equal(t, "cart-otel", name)

	// ns_pid 1 differs from pid 200, so the host-process index leaves the entity out even when /proc agrees.
	f.x.procRoot = t.TempDir()
	writeStat(t, f.x.procRoot, 200, statLine(200, "python", 2000))
	_, ok = f.x.ByHostPID("node-a", 200, "python")
	assert.False(t, ok)
	_, ok = f.x.ByOBI("cart", "i-1")
	assert.False(t, ok)
}

// The API example has an OTel SDK attached and apm_data_reporting false; only apm_attached counts.
func TestPollDecodesAPMAttached(t *testing.T) {
	withOBI := strings.Replace(readTestdata(t, "k8s_entity.json"),
		`"obi_identity": null`, `"obi_identity": {"name": "cart", "instance": "i-1"}`, 1)
	tests := []struct {
		name                 string
		apm, otel, reporting string
		wantAttached         bool
	}{
		{name: "OTel SDK only, as served", apm: `"apm_attached": false`, otel: `"otel_attached": true`, reporting: `"apm_data_reporting": false`},
		{name: "APM agent", apm: `"apm_attached": true`, otel: `"otel_attached": false`, reporting: `"apm_data_reporting": false`, wantAttached: true},
		{name: "APM agent, agent reporting APM data", apm: `"apm_attached": true`, otel: `"otel_attached": false`, reporting: `"apm_data_reporting": true`, wantAttached: true},
		{name: "neither", apm: `"apm_attached": false`, otel: `"otel_attached": false`, reporting: `"apm_data_reporting": false`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := strings.Replace(withOBI, `"apm_attached": false`, tt.apm, 1)
			body = strings.Replace(body, `"otel_attached": true`, tt.otel, 1)
			body = strings.Replace(body, `"apm_data_reporting": false`, tt.reporting, 1)
			for _, field := range []string{tt.apm, tt.otel, tt.reporting} {
				require.Contains(t, body, field)
			}
			f := newPollFixture(t, serveBody(body))

			f.poll()

			assert.Equal(t, tt.wantAttached, f.x.APMAttachedByOBI("cart", "i-1"))
			name, ok := f.x.ByOBI("cart", "i-1")
			assert.True(t, ok)
			assert.Equal(t, "cart-otel", name)
		})
	}
}

func TestPollPublishesAnUnnamedHostEntity(t *testing.T) {
	f := newPollFixture(t, serveBody(readTestdata(t, "host_entity.json")))
	f.x.procRoot = t.TempDir()
	writeStat(t, f.x.procRoot, 675, statLine(675, "systemd-resolve", 461))

	f.poll()

	snap := f.x.snap.Load()
	assert.Equal(t, "ip-192-168-6-32", snap.hostName)
	e := snap.byUPID["0:675:461"]
	require.NotNil(t, e)
	assert.Equal(t, "/usr/lib/systemd/systemd-resolved", e.ExePath)
	assert.NotNil(t, snap.byHost[hostKey{675, 461}])

	_, ok := f.x.ByUPID("0:675:461")
	assert.False(t, ok)
	_, ok = f.x.ByHostPID("ip-192-168-6-32", 675, "systemd-resolved")
	assert.False(t, ok)
}

func TestPollIgnoresUnknownKeys(t *testing.T) {
	body := strings.Replace(readTestdata(t, "k8s_entity.json"), `{"host_name"`, `{"schema":"v2","host_name"`, 1)
	body = strings.Replace(body, `"upid": "0:200:2000"`, `"upid": "0:200:2000", "new_field": {"a": [1, 2]}`, 1)
	f := newPollFixture(t, serveBody(body))

	f.poll()

	name, ok := f.x.ByUPID("0:200:2000")
	assert.True(t, ok)
	assert.Equal(t, "cart-otel", name)
	assert.Zero(t, f.logs.Len())
}

func TestPollReplacesTheSnapshotWithAnEmptyOne(t *testing.T) {
	h := serveSequence(serveBody(readTestdata(t, "k8s_entity.json")), serveBody(emptyBody))
	f := newPollFixture(t, h)

	f.poll()
	_, ok := f.x.ByUPID("0:200:2000")
	require.True(t, ok)
	f.poll()

	_, ok = f.x.ByUPID("0:200:2000")
	assert.False(t, ok)
	assert.Zero(t, f.logs.Len())
}

func TestFailedPollKeepsTheLastGoodSnapshot(t *testing.T) {
	// Valid JSON that only the length check rejects: a truncated body would fail to parse anyway.
	overCap := emptyBody + strings.Repeat(" ", maxBodyBytes)
	tests := []struct {
		name      string
		failure   http.HandlerFunc
		wantLevel zapcore.Level
		wantErr   string
		setup     func(*Config)
	}{
		{name: "503", failure: serveStatus(http.StatusServiceUnavailable), wantLevel: zap.WarnLevel, wantErr: "unexpected HTTP status 503"},
		{name: "500", failure: serveStatus(http.StatusInternalServerError), wantLevel: zap.WarnLevel, wantErr: "unexpected HTTP status 500"},
		{name: "404", failure: serveStatus(http.StatusNotFound), wantLevel: zap.ErrorLevel, wantErr: "unexpected HTTP status 404"},
		{name: "400", failure: serveStatus(http.StatusBadRequest), wantLevel: zap.ErrorLevel, wantErr: "unexpected HTTP status 400"},
		{name: "body that does not parse", failure: serveBody("<html>not json"), wantLevel: zap.WarnLevel, wantErr: "failed to decode response"},
		{name: "truncated body", failure: serveBody(`{"host_name":"node-a","entities":[{"upid":`), wantLevel: zap.WarnLevel, wantErr: "failed to decode response"},
		{name: "body over the cap", failure: serveBody(overCap), wantLevel: zap.WarnLevel, wantErr: "exceeds"},
		{name: "JSON null", failure: serveBody("null"), wantLevel: zap.WarnLevel, wantErr: "no entities"},
		{name: "object without entities", failure: serveBody(`{"host_name":"node-a"}`), wantLevel: zap.WarnLevel, wantErr: "no entities"},
		{name: "null entities", failure: serveBody(`{"host_name":"node-a","entities":null}`), wantLevel: zap.WarnLevel, wantErr: "no entities"},
		{
			name: "connection closed mid-body",
			failure: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "1000")
				_, _ = w.Write([]byte(`{"host_name"`))
			},
			wantLevel: zap.WarnLevel,
			wantErr:   "unexpected EOF",
		},
		{
			name: "timeout",
			failure: func(_ http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
			},
			wantLevel: zap.WarnLevel,
			wantErr:   "exceeded", // "context deadline exceeded" or "Client.Timeout exceeded", depending on the phase
			setup:     func(c *Config) { c.ClientConfig.Timeout = 50 * time.Millisecond },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := serveSequence(serveBody(readTestdata(t, "k8s_entity.json")), tt.failure)
			var mutate []func(*Config)
			if tt.setup != nil {
				mutate = append(mutate, tt.setup)
			}
			f := newPollFixture(t, h, mutate...)

			f.poll()
			require.Zero(t, f.logs.Len())
			f.poll()

			name, ok := f.x.ByUPID("0:200:2000")
			assert.True(t, ok)
			assert.Equal(t, "cart-otel", name)
			require.Equal(t, 1, f.logs.Len())
			logged := f.logs.All()[0]
			assert.Equal(t, tt.wantLevel, logged.Level)
			assert.Contains(t, logged.ContextMap()["error"], tt.wantErr)
		})
	}
}

func TestPollWithAnUnparsableEndpointLogsOnce(t *testing.T) {
	f := newPollFixture(t, serveStatus(http.StatusOK), func(c *Config) { c.ClientConfig.Endpoint = "http://bad host" })

	f.poll()
	f.poll()

	require.Equal(t, 1, f.logs.Len())
	assert.Equal(t, zap.WarnLevel, f.logs.All()[0].Level)
}

func TestRefusedConnectionKeepsTheLastGoodSnapshot(t *testing.T) {
	f := newPollFixture(t, serveBody(readTestdata(t, "k8s_entity.json")))

	f.poll()
	f.srv.Close()
	f.poll()

	name, ok := f.x.ByUPID("0:200:2000")
	assert.True(t, ok)
	assert.Equal(t, "cart-otel", name)
	require.Equal(t, 1, f.logs.Len())
	assert.Equal(t, zap.WarnLevel, f.logs.All()[0].Level)
}

func TestFailureAndRecoveryAreLoggedOncePerOutage(t *testing.T) {
	good := serveBody(readTestdata(t, "k8s_entity.json"))
	down := serveStatus(http.StatusServiceUnavailable)
	h := serveSequence([]http.HandlerFunc{down, down, down, good, good, down, down}...)
	f := newPollFixture(t, h)

	var levels []zapcore.Level
	for range 7 {
		f.poll()
		for _, e := range f.logs.TakeAll() {
			levels = append(levels, e.Level)
		}
	}

	// warn on the first failure, info on recovery, warn on the next outage, nothing in between.
	assert.Equal(t, []zapcore.Level{zap.WarnLevel, zap.InfoLevel, zap.WarnLevel}, levels)
}

func TestFirstSuccessfulPollLogsNothing(t *testing.T) {
	f := newPollFixture(t, serveBody(readTestdata(t, "k8s_entity.json")))

	f.poll()

	assert.Zero(t, f.logs.Len())
}

func TestCancelledPollLogsNothing(t *testing.T) {
	f := newPollFixture(t, serveStatus(http.StatusOK))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	f.x.poll(ctx, f.client)

	assert.Zero(t, f.logs.Len())
}

func fastPolling(c *Config) {
	c.PollInterval = 50 * time.Millisecond
	c.ClientConfig.Timeout = 40 * time.Millisecond
}

// serveCounting answers each request with one entity named svc-<request number>.
func serveCounting() (http.Handler, *atomic.Int32) {
	var n atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"host_name":"node-a","entities":[{"upid":"0:1:1","pid":1,"start_ts":1,"ns_pid":1,"entity_name":"svc-%d"}]}`, n.Add(1))
	}), &n
}

func startFixture(t *testing.T, f *pollFixture) {
	t.Helper()
	require.NoError(t, f.x.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, f.x.Shutdown(t.Context())) })
}

func TestStartPollsAtOnce(t *testing.T) {
	h, _ := serveCounting()
	f := newPollFixture(t, h, func(c *Config) { c.PollInterval = time.Hour })

	startFixture(t, f)

	require.Eventually(t, func() bool {
		name, ok := f.x.ByUPID("0:1:1")
		return ok && name == "svc-1"
	}, 5*time.Second, 5*time.Millisecond)
}

func TestStartPollsOnEveryTick(t *testing.T) {
	h, hits := serveCounting()
	f := newPollFixture(t, h, fastPolling)

	startFixture(t, f)

	require.Eventually(t, func() bool {
		name, ok := f.x.ByUPID("0:1:1")
		return ok && name != "svc-1" && hits.Load() >= 3
	}, 5*time.Second, 5*time.Millisecond)
}

func TestShutdownStopsPolling(t *testing.T) {
	h, hits := serveCounting()
	f := newPollFixture(t, h, fastPolling)
	require.NoError(t, f.x.Start(t.Context(), componenttest.NewNopHost()))
	require.Eventually(t, func() bool { return hits.Load() >= 2 }, 5*time.Second, 5*time.Millisecond)

	require.NoError(t, f.x.Shutdown(t.Context()))
	stopped := hits.Load()
	time.Sleep(4 * f.x.cfg.PollInterval)

	assert.Equal(t, stopped, hits.Load())
}

func TestShutdownIsSafeWithoutStartAndTwice(t *testing.T) {
	h, _ := serveCounting()
	f := newPollFixture(t, h, fastPolling)

	assert.NoError(t, f.x.Shutdown(t.Context()))

	require.NoError(t, f.x.Start(t.Context(), componenttest.NewNopHost()))
	assert.NoError(t, f.x.Shutdown(t.Context()))
	assert.NoError(t, f.x.Shutdown(t.Context()))
}

func TestPollerOutlivesTheStartContext(t *testing.T) {
	release := make(chan struct{})
	body := serveBody(`{"host_name":"node-a","entities":[{"upid":"0:1:1","pid":1,"start_ts":1,"ns_pid":1,"entity_name":"svc"}]}`)
	f := newPollFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		body(w, r)
	}), func(c *Config) { c.PollInterval = time.Hour })
	ctx, cancel := context.WithCancel(t.Context())
	require.NoError(t, f.x.Start(ctx, componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, f.x.Shutdown(t.Context())) })

	cancel()
	close(release)

	require.Eventually(t, func() bool {
		_, ok := f.x.ByUPID("0:1:1")
		return ok
	}, 5*time.Second, 5*time.Millisecond)
}

func TestStartSucceedsWhileTheAgentIsDown(t *testing.T) {
	h, _ := serveCounting()
	f := newPollFixture(t, h, fastPolling)
	f.srv.Close()

	require.NoError(t, f.x.Start(t.Context(), componenttest.NewNopHost()))
	require.Eventually(t, func() bool { return f.logs.Len() > 0 }, 5*time.Second, 5*time.Millisecond)

	assert.NoError(t, f.x.Shutdown(t.Context()))
	_, ok := f.x.ByUPID("0:1:1")
	assert.False(t, ok)
}

func TestStartFailsWhenTheClientCannotBeBuilt(t *testing.T) {
	h, _ := serveCounting()
	f := newPollFixture(t, h)
	f.x.cfg.ClientConfig.ProxyURL = "://no-scheme"

	err := f.x.Start(t.Context(), componenttest.NewNopHost())

	require.ErrorContains(t, err, "failed to create HTTP client")
	assert.NoError(t, f.x.Shutdown(t.Context()))
}

func TestShutdownDuringARequestLogsNothing(t *testing.T) {
	entered := make(chan struct{})
	f := newPollFixture(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}), func(c *Config) { c.PollInterval = time.Hour })
	require.NoError(t, f.x.Start(t.Context(), componenttest.NewNopHost()))
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the poller never requested the endpoint")
	}

	require.NoError(t, f.x.Shutdown(t.Context()))

	assert.Zero(t, f.logs.Len())
}

func TestEndpointWithATrailingSlash(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/entities" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		serveBody(readTestdata(t, "host_entity.json"))(w, r)
	})
	f := newPollFixture(t, h)
	procRoot := f.x.procRoot
	f.x = newExtension(func() *Config { c := *f.x.cfg; c.ClientConfig.Endpoint = f.srv.URL + "/"; return &c }(), f.x.settings)
	f.x.procRoot = procRoot

	f.poll()

	assert.Zero(t, f.logs.Len())
	assert.Len(t, f.x.snap.Load().byUPID, 1, "the trailing slash must not change the request path")
}
