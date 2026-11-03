// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidextension // import "github.com/newrelic-forks/opentelemetry-collector-contrib/extension/nrserviceidextension"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/newrelic-forks/opentelemetry-collector-contrib/pkg/nrserviceid"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"
	"go.uber.org/zap"
)

// maxBodyBytes caps a response; API §6.6 sizes 2000 entities at about 2.4 MB.
const maxBodyBytes = 64 << 20

type serviceIDExtension struct {
	cfg      *Config
	settings component.TelemetrySettings
	url      string
	procRoot string
	snap     atomic.Pointer[snapshot]
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	failing  bool // touched only by the poller goroutine
	permWarn sync.Once
	bootWarn sync.Once
}

var (
	_ extension.Extension  = (*serviceIDExtension)(nil)
	_ nrserviceid.Resolver = (*serviceIDExtension)(nil)
)

func newExtension(cfg *Config, settings component.TelemetrySettings) *serviceIDExtension {
	x := &serviceIDExtension{cfg: cfg, settings: settings, url: strings.TrimSuffix(cfg.ClientConfig.Endpoint, "/") + "/v1/entities", procRoot: "/proc"}
	x.snap.Store(&snapshot{})
	return x
}

// Start fails only when the client cannot be built: the agent may come up after the collector (API §7.2).
func (x *serviceIDExtension) Start(ctx context.Context, host component.Host) error {
	client, err := x.cfg.ClientConfig.ToClient(ctx, host.GetExtensions(), x.settings)
	if err != nil {
		return fmt.Errorf("failed to create HTTP client: %w", err)
	}
	// Not derived from ctx: the collector may cancel Start's context once Start returns.
	pollCtx, cancel := context.WithCancel(context.Background())
	x.cancel = cancel
	x.wg.Go(func() { x.run(pollCtx, client) })
	return nil
}

func (x *serviceIDExtension) Shutdown(context.Context) error {
	if x.cancel != nil {
		x.cancel()
	}
	x.wg.Wait()
	return nil
}

func (x *serviceIDExtension) run(ctx context.Context, client *http.Client) {
	x.poll(ctx, client)
	t := time.NewTicker(x.cfg.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			x.poll(ctx, client)
		}
	}
}

// poll replaces the snapshot on success and logs only when the endpoint flips between healthy and failing.
func (x *serviceIDExtension) poll(ctx context.Context, client *http.Client) {
	snap, err := x.fetch(ctx, client)
	if err == nil {
		x.snap.Store(snap)
		if x.failing {
			x.failing = false
			x.settings.Logger.Info("entity endpoint recovered", zap.String("url", x.url))
		}
		return
	}
	// A cancelled context is shutdown, not an outage.
	if ctx.Err() != nil || x.failing {
		return
	}
	x.failing = true
	var status statusError
	// 400 and 404 mean a wrong endpoint or another server on the port (API §7.2).
	if errors.As(err, &status) && (status == http.StatusBadRequest || status == http.StatusNotFound) {
		x.settings.Logger.Error("entity endpoint rejected the request; check the endpoint setting", zap.String("url", x.url), zap.Error(err))
		return
	}
	x.settings.Logger.Warn("entity endpoint poll failed; keeping the last snapshot", zap.String("url", x.url), zap.Error(err))
}

type statusError int

func (e statusError) Error() string { return "unexpected HTTP status " + strconv.Itoa(int(e)) }

func (x *serviceIDExtension) fetch(ctx context.Context, client *http.Client) (*snapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, x.url, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBodyBytes {
		return nil, fmt.Errorf("response body exceeds %d bytes", maxBodyBytes)
	}
	var r response
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	// API §4 always sends entities, so a 200 without them is some other server, not an empty host.
	if r.Entities == nil {
		return nil, errors.New("response has no entities")
	}
	return newSnapshot(&r, x.bootTime()), nil
}
