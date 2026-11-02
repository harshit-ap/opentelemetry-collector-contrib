// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidextension

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap/confmaptest"
)

func TestDefaultConfig(t *testing.T) {
	cfg := createDefaultConfig().(*Config)

	assert.Equal(t, "http://127.0.0.1:9445", cfg.ClientConfig.Endpoint)
	assert.Equal(t, 2*time.Second, cfg.ClientConfig.Timeout)
	assert.Equal(t, 10*time.Second, cfg.PollInterval)
	assert.NoError(t, cfg.Validate())
}

func TestConfigKeysAreTopLevel(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	cfg := createDefaultConfig().(*Config)
	require.NoError(t, cm.Unmarshal(cfg))

	assert.Equal(t, "http://10.0.0.5:9000", cfg.ClientConfig.Endpoint)
	assert.Equal(t, 3*time.Second, cfg.ClientConfig.Timeout)
	assert.Equal(t, 30*time.Second, cfg.PollInterval)
	assert.NoError(t, cfg.Validate())
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{name: "defaults", mutate: func(*Config) {}},
		{name: "timeout just under poll_interval", mutate: func(c *Config) { c.ClientConfig.Timeout = c.PollInterval - time.Nanosecond }},
		{name: "empty endpoint", mutate: func(c *Config) { c.ClientConfig.Endpoint = "" }, wantErr: "endpoint must be set"},
		{name: "zero poll_interval", mutate: func(c *Config) { c.PollInterval = 0 }, wantErr: "poll_interval must be greater than 0"},
		{name: "negative poll_interval", mutate: func(c *Config) { c.PollInterval = -time.Second }, wantErr: "poll_interval must be greater than 0"},
		{name: "zero timeout", mutate: func(c *Config) { c.ClientConfig.Timeout = 0 }, wantErr: "timeout must be greater than 0 and less than poll_interval"},
		{name: "negative timeout", mutate: func(c *Config) { c.ClientConfig.Timeout = -time.Second }, wantErr: "timeout must be greater than 0 and less than poll_interval"},
		{name: "timeout equal to poll_interval", mutate: func(c *Config) { c.ClientConfig.Timeout = c.PollInterval }, wantErr: "timeout must be greater than 0 and less than poll_interval"},
		{name: "timeout above poll_interval", mutate: func(c *Config) { c.ClientConfig.Timeout = c.PollInterval + time.Second }, wantErr: "timeout must be greater than 0 and less than poll_interval"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			tt.mutate(cfg)

			err := cfg.Validate()
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
