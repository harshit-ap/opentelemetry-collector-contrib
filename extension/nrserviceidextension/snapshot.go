// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrserviceidextension // import "github.com/newrelic-forks/opentelemetry-collector-contrib/extension/nrserviceidextension"

import "strings"

// response and entity decode only the fields of the entity endpoint that the indexes use or return.
type response struct {
	HostName string   `json:"host_name"`
	Entities []entity `json:"entities"`
}

type entity struct {
	UPID        string       `json:"upid"`
	PID         uint32       `json:"pid"`
	StartTS     int64        `json:"start_ts"`
	NSPID       uint32       `json:"ns_pid"`
	ExePath     string       `json:"exe_path"`
	EntityName  string       `json:"entity_name"`
	ContainerID string       `json:"container_id"`
	OBIIdentity *obiIdentity `json:"obi_identity"`
}

type obiIdentity struct {
	Name     string `json:"name"`
	Instance string `json:"instance"`
}

type hostKey struct {
	pid     uint32
	startTS uint64
}

type snapshot struct {
	hostName    string
	byUPID      map[string]*entity
	byHost      map[hostKey]*entity
	byContainer map[string][]*entity
	byOBI       map[obiIdentity][]*entity
}

// containerKeyLen is the container-ID length the agent requires for a match (API §3).
const containerKeyLen = 12

func newSnapshot(r *response) *snapshot {
	s := &snapshot{
		hostName:    r.HostName,
		byUPID:      make(map[string]*entity, len(r.Entities)),
		byHost:      make(map[hostKey]*entity),
		byContainer: make(map[string][]*entity),
		byOBI:       make(map[obiIdentity][]*entity),
	}
	for i := range r.Entities {
		e := &r.Entities[i]
		s.byUPID[e.UPID] = e
		// A container process's pid differs from its ns_pid, and /proc/<pid>/stat is the host's view.
		if e.NSPID == e.PID {
			s.byHost[hostKey{e.PID, uint64(e.StartTS)}] = e
		}
		if len(e.ContainerID) >= containerKeyLen {
			k := e.ContainerID[:containerKeyLen]
			s.byContainer[k] = append(s.byContainer[k], e)
		}
		if e.OBIIdentity != nil {
			s.byOBI[*e.OBIIdentity] = append(s.byOBI[*e.OBIIdentity], e)
		}
	}
	return s
}

// named reports whether the agent resolved a real name, not "" or a generated placeholder (API §6.4).
func (e *entity) named() bool {
	return e.EntityName != "" && e.EntityName != "unknown" && e.EntityName != "k8s-case"
}

// inContainer returns the entities whose container ID and id are equal or one is a prefix of the other.
func (s *snapshot) inContainer(id string) []*entity {
	if _, after, ok := strings.Cut(id, "://"); ok {
		id = after
	}
	if len(id) < containerKeyLen {
		return nil
	}
	var out []*entity
	for _, e := range s.byContainer[id[:containerKeyLen]] {
		if strings.HasPrefix(e.ContainerID, id) || strings.HasPrefix(id, e.ContainerID) {
			out = append(out, e)
		}
	}
	return out
}

// agreedName returns the one name that every entity carries; any unnamed entity, or a second name, is a miss.
func agreedName(es []*entity) (string, bool) {
	if len(es) == 0 || !es[0].named() {
		return "", false
	}
	for _, e := range es[1:] {
		if e.EntityName != es[0].EntityName {
			return "", false
		}
	}
	return es[0].EntityName, true
}
