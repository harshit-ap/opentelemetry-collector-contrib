// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidextension // import "github.com/newrelic-forks/opentelemetry-collector-contrib/extension/nrserviceidextension"

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
)

const (
	deletedSuffix = " (deleted)"
	// statStartTimeIndex is field 22 (starttime) of /proc/<pid>/stat counted from field 3, the first one after comm.
	statStartTimeIndex = 22 - 3
	// clockTick is start_ts's unit, a clock tick at USER_HZ=100 (API §4.1).
	clockTick = 10 * time.Millisecond
	// bootTimeResolution is btime's, which /proc/stat gives in whole seconds.
	bootTimeResolution = time.Second
)

// exeMatches compares the executable an SDK reports with the agent's exe_path, ignoring version suffixes.
func exeMatches(exeName, exePath string) bool {
	trim := func(s string) string { return strings.TrimRight(path.Base(s), "0123456789.") }
	n := trim(exeName)
	return n != "" && n == trim(strings.TrimSuffix(exePath, deletedSuffix))
}

func (x *serviceIDExtension) ByUPID(upid string) (string, bool) {
	if e := x.snap.Load().byUPID[upid]; e != nil && e.named() {
		return e.EntityName, true
	}
	return "", false
}

// ByOBI skips unnamed entities: the processes of one container share OBI's identity (API §6.2, design section 10).
func (x *serviceIDExtension) ByOBI(serviceName, instanceID string) (string, bool) {
	// DeleteFunc reorders its slice in place, and the snapshot's is shared.
	es := slices.Clone(x.snap.Load().byOBI[obiIdentity{Name: serviceName, Instance: instanceID}])
	return agreedName(slices.DeleteFunc(es, func(e *entity) bool { return !e.named() }))
}

// APMAttachedByOBI ignores whether the entities are named: an attached agent reports the process either way.
func (x *serviceIDExtension) APMAttachedByOBI(serviceName, instanceID string) bool {
	return slices.ContainsFunc(x.snap.Load().byOBI[obiIdentity{Name: serviceName, Instance: instanceID}], func(e *entity) bool {
		return e.APMAttached
	})
}

func (x *serviceIDExtension) ByContainerPID(containerID string, nsPID uint32, exeName string) (string, bool) {
	if nsPID == 0 {
		return "", false
	}
	var match *entity
	for _, e := range x.snap.Load().inContainer(containerID) {
		if e.NSPID != nsPID {
			continue
		}
		if match != nil {
			return "", false
		}
		match = e
	}
	if match == nil || !match.named() || (exeName != "" && !exeMatches(exeName, match.ExePath)) {
		return "", false
	}
	return match.EntityName, true
}

func (x *serviceIDExtension) ByContainer(containerID string) (string, bool) {
	return agreedName(x.snap.Load().inContainer(containerID))
}

func (x *serviceIDExtension) ByHostPID(hostName string, pid uint32, exeName string) (string, bool) {
	s := x.snap.Load()
	// exeMatches rejects an empty name anyway; checking here skips the /proc read.
	if exeName == "" || !s.isThisHost(hostName) {
		return "", false
	}
	start, ok := x.startTime(pid)
	if !ok {
		return "", false
	}
	e := s.byHost[hostKey{pid, start}]
	if e == nil || !e.named() || !exeMatches(exeName, e.ExePath) {
		return "", false
	}
	return e.EntityName, true
}

// ByProfilerPID returns the PID's holder during the profile. The agent retains an exited holder for
// about 120 s (API §6.3), so a reused PID can have several entities: the newest one started by the
// profile's end wins, unless it may have started after the profile's start.
func (x *serviceIDExtension) ByProfilerPID(containerID string, pid uint32, exeName string, start, end time.Time) (string, bool) {
	s := x.snap.Load()
	if exeName == "" || s.bootTime.IsZero() {
		return "", false
	}
	holders := s.byPID[pid]
	if containerID != "" {
		holders = withPID(s.inContainer(containerID), pid)
	}
	var match *entity
	var matchStart time.Time
	started := 0
	for _, e := range holders {
		// btime truncates, so t can be up to bootTimeResolution early but never late.
		t := s.bootTime.Add(time.Duration(e.StartTS) * clockTick)
		if t.After(end) {
			continue
		}
		started++
		if match == nil || t.After(matchStart) {
			match, matchStart = e, t
		}
	}
	if match == nil || (started > 1 && matchStart.After(start.Add(-bootTimeResolution))) {
		return "", false
	}
	if !match.named() || !exeMatches(exeName, match.ExePath) {
		return "", false
	}
	return match.EntityName, true
}

func withPID(es []*entity, pid uint32) []*entity {
	var out []*entity
	for _, e := range es {
		if e.PID == pid {
			out = append(out, e)
		}
	}
	return out
}

// isThisHost accepts the agent's host name or an FQDN built on it, which an SDK may report instead.
func (s *snapshot) isThisHost(name string) bool {
	if name == "" || s.hostName == "" {
		return false
	}
	n, h := strings.ToLower(name), strings.ToLower(s.hostName)
	return n == h || strings.HasPrefix(n, h+".")
}

// startTime reads field 22 of /proc/<pid>/stat. comm is printed unescaped and may hold ")", so count after the last one.
func (x *serviceIDExtension) startTime(pid uint32) (uint64, bool) {
	b, err := os.ReadFile(filepath.Join(x.procRoot, strconv.FormatUint(uint64(pid), 10), "stat"))
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			x.permWarn.Do(func() {
				x.settings.Logger.Warn("cannot read /proc/<pid>/stat; check the hidepid mount option or the systemd ProtectProc setting", zap.Error(err))
			})
		}
		return 0, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	fields := strings.Fields(s[i+1:])
	if len(fields) <= statStartTimeIndex {
		return 0, false
	}
	start, err := strconv.ParseUint(fields[statStartTimeIndex], 10, 64)
	return start, err == nil
}

// bootTime reads btime from /proc/stat each poll: a step of the wall clock moves it, and the
// profiler's sample times move with it.
func (x *serviceIDExtension) bootTime() time.Time {
	b, err := os.ReadFile(filepath.Join(x.procRoot, "stat"))
	if err == nil {
		for line := range strings.Lines(string(b)) {
			if v, ok := strings.CutPrefix(line, "btime "); ok {
				if sec, perr := strconv.ParseInt(strings.TrimSpace(v), 10, 64); perr == nil {
					return time.Unix(sec, 0)
				}
				break
			}
		}
	}
	x.bootWarn.Do(func() {
		x.settings.Logger.Warn("cannot read btime from /proc/stat; profiles from the eBPF profiler stay unnamed", zap.Error(err))
	})
	return time.Time{}
}
