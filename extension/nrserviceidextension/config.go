// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidextension // import "github.com/newrelic-forks/opentelemetry-collector-contrib/extension/nrserviceidextension"

import (
	"errors"
	"time"

	"go.opentelemetry.io/collector/config/confighttp"
)

// Config defines the extension's settings.
type Config struct {
	// A named field, not an embedded one: ClientConfig's promoted Unmarshal would swallow poll_interval.
	ClientConfig confighttp.ClientConfig `mapstructure:",squash"`
	PollInterval time.Duration           `mapstructure:"poll_interval"`
}

// Validate checks the settings the poller depends on.
func (c *Config) Validate() error {
	var errs error
	if c.ClientConfig.Endpoint == "" {
		errs = errors.Join(errs, errors.New("endpoint must be set"))
	}
	// time.NewTicker panics on a non-positive duration.
	if c.PollInterval <= 0 {
		errs = errors.Join(errs, errors.New("poll_interval must be greater than 0"))
	}
	if c.ClientConfig.Timeout <= 0 || c.ClientConfig.Timeout >= c.PollInterval {
		errs = errors.Join(errs, errors.New("timeout must be greater than 0 and less than poll_interval"))
	}
	return errs
}
