// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:generate make mdatagen

// Package nrserviceidextension polls the New Relic eBPF agent's entity endpoint and resolves the
// agent's service name for the process a telemetry key identifies.
package nrserviceidextension // import "github.com/newrelic-forks/opentelemetry-collector-contrib/extension/nrserviceidextension"
