// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidprocessor // import "github.com/newrelic-forks/opentelemetry-collector-contrib/processor/nrserviceidprocessor"

import (
	"context"
	"fmt"
	"math"
	"path"
	"strings"

	"github.com/newrelic-forks/opentelemetry-collector-contrib/pkg/nrserviceid"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

const obiDistro = "opentelemetry-ebpf-instrumentation"

type nrServiceID struct {
	extension component.ID
	resolver  nrserviceid.Resolver
}

// start resolves the extension here because a factory receives no host.
func (p *nrServiceID) start(_ context.Context, host component.Host) error {
	ext, ok := host.GetExtensions()[p.extension]
	if !ok {
		return fmt.Errorf("extension %q not found", p.extension)
	}
	resolver, ok := ext.(nrserviceid.Resolver)
	if !ok {
		return fmt.Errorf("extension %q is not an nrserviceid.Resolver", p.extension)
	}
	p.resolver = resolver
	return nil
}

func (p *nrServiceID) processTraces(_ context.Context, td ptrace.Traces) (ptrace.Traces, error) {
	for _, rs := range td.ResourceSpans().All() {
		p.processResource(rs.Resource().Attributes())
	}
	return td, nil
}

func (p *nrServiceID) processMetrics(_ context.Context, md pmetric.Metrics) (pmetric.Metrics, error) {
	for _, rm := range md.ResourceMetrics().All() {
		old, name, obiHit := p.processResource(rm.Resource().Attributes())
		for _, sm := range rm.ScopeMetrics().All() {
			for _, m := range sm.Metrics().All() {
				forEachPoint(m, func(attrs pcommon.Map) {
					// OBI's target.info carries its identity on the point, whatever the resource holds.
					if obiName, instance, ok := obiKey(attrs); ok {
						if newName, hit := p.resolver.ByOBI(obiName, instance); hit {
							renameOBI(attrs, obiName, newName)
						}
					} else if obiHit {
						renameOBI(attrs, old, name)
					}
				})
			}
		}
	}
	return md, nil
}

func (p *nrServiceID) processLogs(_ context.Context, ld plog.Logs) (plog.Logs, error) {
	for _, rl := range ld.ResourceLogs().All() {
		p.processResource(rl.Resource().Attributes())
	}
	return ld, nil
}

// processResource applies the first rule whose key the resource carries, and nothing after it: a
// later key is weaker, and a container-local PID retried as a host PID names an unrelated process.
// It returns OBI's old and new service.name when rule 2 hit, for the metric points under the resource.
func (p *nrServiceID) processResource(attrs pcommon.Map) (old, name string, obiHit bool) {
	upid, _ := strAttr(attrs, "upid")
	obiName, obiInstance, isOBI := obiKey(attrs)
	containerID, _ := strAttr(attrs, "container.id")
	pid, hasPID := intAttr(attrs, "process.pid")
	pidOK := pid >= 1 && pid <= math.MaxUint32

	var hit bool
	switch {
	case upid != "":
		name, hit = p.resolver.ByUPID(upid)
	case isOBI:
		name, hit = p.resolver.ByOBI(obiName, obiInstance)
		obiHit = hit
	case containerID != "" && hasPID:
		if pidOK {
			name, hit = p.resolver.ByContainerPID(containerID, uint32(pid), executable(attrs))
		}
	case containerID != "":
		name, hit = p.resolver.ByContainer(containerID)
	case hasPID && !hasContainerOrK8sKey(attrs):
		if pidOK {
			host, _ := strAttr(attrs, "host.name")
			name, hit = p.resolver.ByHostPID(host, uint32(pid), executable(attrs))
		}
	}
	if !hit {
		return "", "", false
	}

	for k, v := range attrs.All() {
		if v.Type() == pcommon.ValueTypeStr && (k == "service.name" || (upid != "" && k == "appName")) {
			v.SetStr(name)
		}
	}
	if obiHit {
		renameOBI(attrs, obiName, name)
		return obiName, name, true
	}
	return "", "", false
}

func forEachPoint(m pmetric.Metric, f func(attrs pcommon.Map)) {
	switch m.Type() {
	case pmetric.MetricTypeGauge:
		for _, dp := range m.Gauge().DataPoints().All() {
			f(dp.Attributes())
		}
	case pmetric.MetricTypeSum:
		for _, dp := range m.Sum().DataPoints().All() {
			f(dp.Attributes())
		}
	case pmetric.MetricTypeHistogram:
		for _, dp := range m.Histogram().DataPoints().All() {
			f(dp.Attributes())
		}
	case pmetric.MetricTypeExponentialHistogram:
		for _, dp := range m.ExponentialHistogram().DataPoints().All() {
			f(dp.Attributes())
		}
	case pmetric.MetricTypeSummary:
		for _, dp := range m.Summary().DataPoints().All() {
			f(dp.Attributes())
		}
	}
}

// renameOBI is the agent's RenameIdentity: a service.name equal to old becomes name, and a job equal
// to old, or ending in "/"+old, gets name in place of old.
func renameOBI(attrs pcommon.Map, old, name string) {
	for k, v := range attrs.All() {
		if v.Type() != pcommon.ValueTypeStr {
			continue
		}
		switch s := v.Str(); k {
		case "service.name":
			if s == old {
				v.SetStr(name)
			}
		case "job":
			if prefix, ok := strings.CutSuffix(s, old); ok && (prefix == "" || strings.HasSuffix(prefix, "/")) {
				v.SetStr(prefix + name)
			}
		}
	}
}

// obiKey reports OBI's identity: its distro name plus a string service.name and service.instance.id.
func obiKey(attrs pcommon.Map) (name, instance string, ok bool) {
	if distro, _ := strAttr(attrs, "telemetry.distro.name"); distro != obiDistro {
		return "", "", false
	}
	name, ok = strAttr(attrs, "service.name")
	if !ok {
		return "", "", false
	}
	instance, ok = strAttr(attrs, "service.instance.id")
	return name, instance, ok
}

// executable is the confirmation the resolver checks a PID match against.
func executable(attrs pcommon.Map) string {
	if name, _ := strAttr(attrs, "process.executable.name"); name != "" {
		return name
	}
	if p, _ := strAttr(attrs, "process.executable.path"); p != "" {
		return path.Base(p)
	}
	return ""
}

func hasContainerOrK8sKey(attrs pcommon.Map) bool {
	for k := range attrs.All() {
		if strings.HasPrefix(k, "container.") || strings.HasPrefix(k, "k8s.") {
			return true
		}
	}
	return false
}

// strAttr reads the first entry of that key, as pcommon.Map.Get does; ok is false for a non-string.
func strAttr(attrs pcommon.Map, key string) (string, bool) {
	v, found := attrs.Get(key)
	if !found || v.Type() != pcommon.ValueTypeStr {
		return "", false
	}
	return v.Str(), true
}

func intAttr(attrs pcommon.Map, key string) (int64, bool) {
	v, found := attrs.Get(key)
	if !found || v.Type() != pcommon.ValueTypeInt {
		return 0, false
	}
	return v.Int(), true
}
