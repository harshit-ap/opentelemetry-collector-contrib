// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package nrserviceid defines the lookup the nrserviceid extension serves to the nrserviceid
// processor: the eBPF agent's entity_name for the process a telemetry key identifies.
package nrserviceid // import "github.com/newrelic-forks/opentelemetry-collector-contrib/pkg/nrserviceid"

import "time"

// Resolver returns the agent's entity_name for the process a telemetry key identifies. A hit
// always returns a name the processor may write; ok is false on a miss.
type Resolver interface {
	// ByUPID looks up the agent's own "asid:pid:start_ts" process key.
	ByUPID(upid string) (name string, ok bool)
	// ByOBI looks up OBI's (service.name, service.instance.id) pair, which several processes can share.
	ByOBI(serviceName, instanceID string) (name string, ok bool)
	// ByContainerPID looks up a PID read inside the container's own PID namespace. An empty exeName
	// skips the executable check.
	ByContainerPID(containerID string, nsPID uint32, exeName string) (name string, ok bool)
	// ByContainer looks up the processes of one container.
	ByContainer(containerID string) (name string, ok bool)
	// ByHostPID looks up a PID read in the host PID namespace by a sender whose host.name is hostName.
	ByHostPID(hostName string, pid uint32, exeName string) (name string, ok bool)
	// ByProfilerPID looks up a host PID the eBPF profiler on this host sampled between start and end,
	// within containerID when it is set. exeName is required.
	ByProfilerPID(containerID string, pid uint32, exeName string, start, end time.Time) (name string, ok bool)
}
