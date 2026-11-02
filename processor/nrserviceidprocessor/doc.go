// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:generate make mdatagen

// Package nrserviceidprocessor rewrites service.name to the name the New Relic eBPF agent gives the
// process that sent the telemetry, as resolved by the nrserviceid extension.
package nrserviceidprocessor // import "github.com/newrelic-forks/opentelemetry-collector-contrib/processor/nrserviceidprocessor"
