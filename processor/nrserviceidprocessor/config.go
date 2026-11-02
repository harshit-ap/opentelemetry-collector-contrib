// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidprocessor // import "github.com/newrelic-forks/opentelemetry-collector-contrib/processor/nrserviceidprocessor"

import (
	"errors"

	"go.opentelemetry.io/collector/component"
)

// Config defines the configuration of the nrserviceid processor.
type Config struct {
	// Extension is the ID of the nrserviceid extension the processor resolves names through.
	Extension component.ID `mapstructure:"extension"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// Validate checks that the extension is set.
func (cfg *Config) Validate() error {
	if cfg.Extension == (component.ID{}) {
		return errors.New(`"extension" is required`)
	}
	return nil
}
