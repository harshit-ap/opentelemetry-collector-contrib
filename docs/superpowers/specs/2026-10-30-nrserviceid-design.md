# nrserviceid: service names from the eBPF agent's entity endpoint - Design

Tickets: NR-642957, and NR-654503 for dropping OBI data (7.4). Branch: `hsinghlodha/NR-642957/nr-service-id-extension`, cut from `pre-release`.

## 1. Intent

The eBPF agent names every process it attributes telemetry to, and serves that map read-only at
`GET /v1/entities`. The contract is the agent repo's `docs/api/entity-endpoint.md` and
`entity-endpoint.openapi.yaml`, cited below as "API §n"; it is the source of truth for every fact about
the endpoint, its fields and their semantics.

Telemetry reaching an OpenTelemetry Collector from OBI, from OTel SDKs and from the agent's own exports
carries whatever `service.name` its sender chose, so one process shows up in New Relic under several
names. An extension polls the endpoint, and a processor rewrites each resource's `service.name` to the
`entity_name` the agent gives the process that sent it. Every process the agent tracks then carries one
name across all of its telemetry.

## 2. Goals, non-goals, anti-goals

Goals:

- One name per process: the processor writes the agent's `entity_name`, as served, to OBI, OTel SDK,
  eBPF profiler and agent telemetry it can match to a process (section 7).
- One copy per process: OBI's telemetry for a process with a New Relic APM agent attached is dropped
  (7.4).
- Works in both deployments of section 4.
- The collector needs nothing beyond reaching the agent's port and reading `/proc/stat` and
  `/proc/<pid>/stat`; the second is world-readable unless `/proc` is mounted with `hidepid` or the
  collector's systemd unit sets `ProtectProc` (6.4).

Non-goals:

- Naming processes the agent has no entity for (API §6.1). Their telemetry passes through as received.
- Computing names. The ladder that produces `entity_name` is the agent's (API §6.4).
- Resources that carry pod identity but no `container.id`. The README directs those deployments to run
  `k8sattributesprocessor`, with `container.id` in its `metadata`, before this processor. It adds
  `container.id` only when the resource carries `k8s.container.name` or the pod has one container
  (`processor/k8sattributesprocessor/README.md:109-129`, `processor.go:378-412`), so a multi-container
  pod's resources without a container name stay unnamed.

Anti-goals, each a failure even when everything else works:

- Losing or holding back data outside the drop of 7.4. A lookup miss or an empty snapshot leaves
  telemetry as received, and the processor never fails or blocks a batch.
- Adding `service.name` to a trace, metric or log resource that has none. Infrastructure telemetry
  carries none so that New Relic attaches it to the host.
- Giving a process another process's name: through a PID read in the wrong PID namespace (API §6.2),
  through PID reuse (API §7.4) outside the profiler rule's accepted case (section 10), or through a
  key several processes share when their names disagree. Of the shared keys, only OBI's gives an
  unnamed process's data the name of the named processes sharing it (section 10).
- Privileged code in the collector: BPF, or `/proc` reads gated by `CAP_SYS_PTRACE` or
  `CAP_DAC_READ_SEARCH`.

## 3. Constraints

- Go `1.26.0` and the collector core the fork's `nr` components pin: `go.opentelemetry.io/collector/*`
  `v1.68.0` stable and `v0.162.0` beta (`receiver/nrmysqlreceiver/go.mod`), contrib module set
  `contrib-base` `v0.162.0` (`versions.yaml`).
- Module paths are `github.com/newrelic-forks/opentelemetry-collector-contrib/<class>/<name>`, and
  sibling modules are wired with `replace ... => ../../<path>`, as `receiver/nrmysqlreceiver/go.mod`
  does.
- `.checkapi.yaml` lets a component module export only `NewFactory`, and a `pkg`-class module export
  anything.
- Every file compiles on linux, darwin and windows, amd64 and arm64, with no build tags. Off Linux,
  `/proc/<pid>/stat` does not exist and rule 5 (7.2) misses.
- Source headers are `// Copyright The OpenTelemetry Authors` and
  `// SPDX-License-Identifier: Apache-2.0`, as in `receiver/nrmysqlreceiver/factory.go`.
- Every external API the code uses is checked against official docs or source at a tagged release.
- The fork's `AGENTS.md` governs commits and PRs.
- The processor mutates pdata in place and declares `MutatesData: true`, the collector's model for
  processors that rewrite attributes.

## 4. Deployments

The collector always runs beside the agent on the same host, and reaches the endpoint at its default
`http://127.0.0.1:9445` (API §2).

| Deployment | Agent | Collector |
|---|---|---|
| Kubernetes | DaemonSet with `hostNetwork: true` and `hostPID: true` (agent chart, `nr-ebpf-agent-daemonset.yaml:334-335`) | DaemonSet with `hostNetwork: true`, so the node's loopback is its own |
| On-host | Host process | Host process |

The READMEs state these requirements; the agent chart's changes are separate work in the agent repo.

- The agent serves the endpoint only with `ENTITY_ENDPOINT_ENABLED=true` (API §2), and the agent
  chart's collector DaemonSet, which sets `hostNetwork: false` (`otel-collector-daemonset.yaml:114`),
  needs `true`.
- Widening the agent's bind exposes unauthenticated entity data to whoever reaches the port (API §2).
  The endpoint is config for operators who accept that.
- The agent and OBI must export to the collector on their own host. Rules 1 and 2 (7.2) check no host,
  so a `upid` or an OBI key from another host would match whatever local process holds it.
- SDK telemetry may arrive from other hosts. An unknown container ID misses, and so does a `host.name`
  that is not this host's (6.4).
- Rule 5 trusts that a sender whose `host.name` is this host's, and which carries no `container.*` or
  `k8s.*` attribute, reads its PID in the host PID namespace. A container started with
  `--network host` or `--uts host` shares the host's name with its own PID namespace; the executable
  check (6.4) is the only guard against such a sender's PID matching a host process.
- The OpenTelemetry eBPF profiler runs beside them as a host process or a DaemonSet with `hostPID:
  true`, and exports to the collector on its own host. There its `process.pid` is a host PID, beside
  `container.id` too, under every `pid_namespace_translation_mode` (`tracer/tracer.go:62-74`,
  `support/ebpf/tracemgmt.h:156-213` at `v0.0.202640`). The profiler rule (7.2) checks no host.
- On Kubernetes the collector runs without `hostPID`, so its `/proc` shows its own PID namespace,
  whose start times match no host entity, and rule 5 does not resolve. The README requires that: a
  `hostNetwork` pod shares the node's name, and a `hostPID` collector would read that pod's
  container-local PID as a host PID.

## 5. Modules

| Module | `status.class` | Requires | Holds |
|---|---|---|---|
| `pkg/nrserviceid` | `pkg` | stdlib only | The `Resolver` interface (6.4) |
| `extension/nrserviceidextension` | `extension`, type `nrserviceid` | `pkg/nrserviceid` | Config, poller, snapshot and its indexes, the `/proc/<pid>/stat` read |
| `processor/nrserviceidprocessor` | `processor`, type `nrserviceid` | `pkg/nrserviceid`, not the extension | Config, rule selection, rewrite, OBI drop |

The processor finds the extension at run time and type-asserts it to `nrserviceid.Resolver`, so the
interface lives in a module both sides require, and `pkg` is the class `.checkapi.yaml` lets export it.
`tailsamplingprocessor` resolves its storage extension the same way (`processor.go:1226-1239`).

## 6. Extension

### 6.1 Config

```yaml
extensions:
  nrserviceid:
    endpoint: http://127.0.0.1:9445
    timeout: 2s
    poll_interval: 10s
```

`endpoint` and `timeout` come from an embedded `confighttp.ClientConfig`, which builds the one reused
`http.Client` (API §7.2); a trailing `/` on `endpoint` is dropped before `/v1/entities` is appended.
Validation: `endpoint` non-empty; `poll_interval` > 0, since
`time.NewTicker` panics on a non-positive duration (API §7.2); `timeout` > 0 and less than
`poll_interval`.

### 6.2 Polling

API §7.2 owns the polling rules: one unfiltered `GET /v1/entities` per interval, a successful 200
(including an empty `entities`) replaces the snapshot, a failed poll keeps the last good one, and
unknown keys are ignored. The extension follows them, retrying at a fixed interval where API §7.2
suggests backoff (section 10), and adds:

- `Start` launches the poller and returns. It fails only when the client cannot be built from config.
  The first poll runs at once, then one per `poll_interval`.
- A failure is logged once when polling goes from healthy to failing, and a recovery once at info. 400
  and 404 log at error, since they mean a wrong endpoint or another server on the port (API §7.2);
  other failures log at warn.
- The body is read through a 64 MiB cap; a longer body is a failed poll. API §6.6 sizes 2000 entities
  at about 2.4 MB.
- A 200 whose body has no `entities` array (`null`, `{}`, `"entities": null`) is a failed poll: the
  agent always sends it (API §4), so its absence means another server on the port.
- The decoder reads only the fields sections 6.3 and 6.4 use: `host_name`, and per entity `upid`, `pid`,
  `start_ts`, `ns_pid`, `exe_path`, `entity_name`, `container_id`, `obi_identity` (a pointer, API §4)
  and `apm_attached`.
- `Shutdown` stops the poller and waits for it. It is safe without `Start` and when called twice.

### 6.3 Snapshot and indexes

Each successful poll builds a new immutable snapshot, the response's `host_name`, the host's boot time
and the indexes below, and publishes it through an `atomic.Pointer` (API §7.1). The extension starts
with an empty snapshot, so every lookup misses until the first successful poll.

The boot time is `btime` from `/proc/stat`, read on every poll because a step of the wall clock moves
it. It converts `start_ts`, clock ticks since boot at USER_HZ=100 (API §4.1), to wall-clock time.
`btime` is truncated to whole seconds, so a converted start can be up to a second early, never late. A failed read leaves it unset, which `ByProfilerPID` misses on, and is logged
once at warn; the poll still succeeds.

| Index | Key | Entry | Entities indexed |
|---|---|---|---|
| UPID | `upid` | one entity | all |
| Host process | `(pid, start_ts)` | one entity | `ns_pid == pid`: the host PID namespace (API §6.2) |
| Host PID | `pid` | entities | all; several when a reused PID's exited holder is still retained (API §6.3) |
| Container | first 12 characters of `container_id` | entities | `container_id` of 12 or more characters |
| OBI | `(obi_identity.name, obi_identity.instance)` | entities | non-null `obi_identity` |

API §7.4's by-container-process lookup is the container index filtered by `ns_pid` at lookup.

### 6.4 Lookup interface

```go
package nrserviceid

// Resolver looks up what the agent knows about the process a telemetry key identifies.
// A name lookup's hit always returns a usable name.
type Resolver interface {
	ByUPID(upid string) (name string, ok bool)
	ByOBI(serviceName, instanceID string) (name string, ok bool)
	APMAttachedByOBI(serviceName, instanceID string) bool
	ByContainerPID(containerID string, nsPID uint32, exeName string) (name string, ok bool)
	ByContainer(containerID string) (name string, ok bool)
	ByHostPID(hostName string, pid uint32, exeName string) (name string, ok bool)
	ByProfilerPID(containerID string, pid uint32, exeName string, start, end time.Time) (name string, ok bool)
}
```

An entity is **named** when its `entity_name` is neither `""` nor one of the generated placeholders
`unknown` and `k8s-case` (API §6.4). `exeName` is `""` when the resource carries no executable name.

| Method | Hit when | API |
|---|---|---|
| `ByUPID` | The entity with that `upid` is named | §6.2 |
| `ByOBI` | At least one entity with that OBI identity is named, and all the named ones carry one `entity_name`; unnamed ones are skipped | §6.2 |
| `APMAttachedByOBI` | At least one entity with that OBI identity, named or not, has `apm_attached` true | §4.1, §6.2 |
| `ByContainerPID` | Exactly one entity in the container has `ns_pid == nsPID` (`ns_pid` 0 never matches), it is named, and, when `exeName` is set, the executable check passes | §6.2, §7.4 |
| `ByContainer` | At least one entity is in the container, and all of them are named with one `entity_name` | §7.4 |
| `ByHostPID` | `hostName` is this host's; `/proc/<pid>/stat` gives a start time; the host-process index holds `(pid, start time)`; that entity is named; `exeName` is set and the executable check passes | §4, §7.4, §7.5 |
| `ByProfilerPID` | The snapshot has a boot time; of the entities with host `pid` (within the container when `containerID` is set), those started by `end` hold it, and the latest of them is the match; with more than one holder, the match started no later than `start` minus the boot time's resolution; it is named; `exeName` is set and the executable check passes | §6.3, §7.4 |

- **Container ID.** Everything up to and including the first `://` is stripped, an ID shorter than 12
  characters is a miss, and two IDs match when either is a prefix of the other (API §3).
- **Executable check.** Both names are reduced to their base name; a trailing ` (deleted)` is removed
  from `exe_path` (API §4.1); then a trailing run of digits and dots is removed from each. The check
  passes when the results are equal and non-empty. `exe_path` is the target of `/proc/<pid>/exe` with
  symlinks resolved, while an SDK reports the name it was started as: a Python SDK started as `python`
  reports `python` for the `exe_path` `/usr/local/bin/python3.11` of API §4.2's example, and both
  reduce to `python`.
- **This host.** `hostName` matches when it equals the snapshot's `host_name` ignoring case, or begins
  with `host_name` followed by `.`, since an SDK or `resourcedetectionprocessor` may report the FQDN of
  the short name `gethostname(2)` gives the agent (API §4). An empty name on either side never
  matches, so a resource without `host.name` misses.
- **Start time.** Field 22 of `/proc/<pid>/stat`, counted after the last `)`: the kernel prints `comm`
  unescaped, so it can hold spaces and parentheses (proc_pid_stat(5); `fs/proc/array.c`). Any read or
  parse failure is a miss. A permission error, from `hidepid` or `ProtectProc`, is logged once at warn.
  The root is `/proc`, replaceable in tests through an unexported field. One read per call; a
  per-batch cache waits for a profile that shows the reads cost.

## 7. Processor

### 7.1 Config and lifecycle

```yaml
processors:
  nrserviceid:
    extension: nrserviceid
```

`extension` is a required `component.ID`. `Start` looks it up in `host.GetExtensions()` and fails,
naming the ID, when it is absent or does not implement `nrserviceid.Resolver`. The lookup belongs in
`Start` because a factory receives no `component.Host` (API §7.1). The processor handles traces,
metrics and logs through `processorhelper`, and profiles through `xprocessorhelper`, with `WithStart`
and `MutatesData: true`. A profile's own attributes sit in the batch's shared dictionary, which the
processor never reads; only profile resources are rewritten.

### 7.2 Rule selection

The first rule whose key the resource carries owns it. A miss under that rule leaves the resource as
received, and no later rule is tried: a later key is weaker, and a container-local PID retried as a
host PID names whatever host process holds that number (API §6.2).

| Rule | The resource carries | Lookup |
|---|---|---|
| 1 | A non-empty string `upid` (API §6.2) | `ByUPID(upid)` |
| 2 | `telemetry.distro.name` equal to `opentelemetry-ebpf-instrumentation`, plus string `service.name` and string `service.instance.id` (API §6.4) | `ByOBI(service.name, service.instance.id)` |
| 3 | String `container.id` and integer `process.pid` | `ByContainerPID(container.id, process.pid, exe)` |
| 4 | String `container.id` | `ByContainer(container.id)` |
| 5 | Integer `process.pid`, and no attribute whose key starts with `container.` or `k8s.` | `ByHostPID(host.name, process.pid, exe)` |

- `exe` is `process.executable.name`, else the base name of `process.executable.path`, else `""`
  (API §7.5).
- An attribute lookup reads the first key of that name, as `pcommon.Map.Get` does.
- A `process.pid` outside `1..4294967295` selects its rule and misses.
- A resource with pod attributes, `process.pid` and no `container.id` selects no rule (section 2).

A profile resource under a scope whose name's last path segment is `ebpf-profiler` comes from the
eBPF profiler: `go.opentelemetry.io/ebpf-profiler` as a collector receiver
(`collector/internal/metadata/generated_status.go:13`), its command path when standalone
(`main.go:119`). It takes only the profiler rule, since rule 3 would read its host PID as
container-local and can return a sibling's name. The rule calls `ByProfilerPID(container.id or "",
process.pid, exe, start, end)` when the resource carries an integer `process.pid` in range and at least
one profile, with `start` the earliest profile's `time_unix_nano` and `end` the latest profile's
`time_unix_nano` plus `duration_nano`. A miss leaves the resource as received.

### 7.3 Rewrite

A hit returns the name `N`.

- Every `service.name` key on the resource that holds a string becomes `N`. OBI appends the app's own
  `OTEL_RESOURCE_ATTRIBUTES`, so a resource can carry two (`obi_service_name_processor_test.cc`,
  `ReplacesEveryServiceNameKey`). A trace, metric or log resource without `service.name` is left
  without one; a profile resource without one gets `service.name` `N`, under any rule.
- Rule 1 also sets every existing `appName` key to `N`, since the agent writes `appName` beside
  `service.name` (`entity_attribute_processor.cc`, `InjectEntityAttributes`).
- Rule 2 also renames OBI's identity on the resource and on every metric data point under it, with the
  agent's mechanics (`obi_service_name_processor.cc`, `RenameIdentity`): with `O` the resource's
  `service.name` before the rewrite, a data-point `service.name` equal to `O` becomes `N`, and a `job`
  equal to `O` or ending in `/O` gets `N` in place of `O`, keeping any `<namespace>/` prefix.
- A metric data point whose own attributes carry the rule 2 key, as OBI's `target.info` does under a
  resource without one (API §6.4), gets its own `ByOBI` lookup, whatever rule the resource selected.
  A hit applies the rule 2 rename to that point's attributes, with `O` the point's own `service.name`.
- Rule 2 renames whatever source the agent's name came from (section 10), so during OBI's 30 s
  auto-name grace (API §6.3) OBI data carries the agent's Kubernetes Service or generated name until
  the agent adopts OBI's.

Every metric data point is checked for the rule 2 key, a cost proportional to point count; it can be
limited to resources that select no rule or rule 2 if a profile shows it matters.

### 7.4 Dropping OBI data

A New Relic APM agent's data goes straight to New Relic, and OBI's default
`exclude_otel_instrumented_services: true` (`pkg/obi/config.go:334`) skips only services already
instrumented with OpenTelemetry, so a process with an APM agent attached reaches New Relic twice. The
processor drops OBI's copy when `APMAttachedByOBI` reports true for its OBI key, before any name lookup
for that key:

- A trace, metric or log resource that selects rule 2 is dropped whole.
- A metric data point that carries the rule 2 key itself (7.3) is dropped on its own key. A metric,
  scope or resource that had entries and has none left after the drop is removed; one that arrived
  empty stays.
- Profiles are never dropped: a profile resource that selects rule 2 is renamed as in 7.3.

The agent sets `apm_attached` when the process connects to a New Relic APM collector or daemon (API
§4.1), and, for a server on a traced protocol, when it finds New Relic APM configuration on the process.
Which configuration counts differs by language, for example a located `newrelic.yml`, `newrelic.ini` or
`newrelic.js`, or a `NEW_RELIC_LICENSE_KEY` or `NEW_RELIC_LABELS` variable; `NEW_RELIC_APP_NAME` alone
never does (agent `source_connector.cc:402-421`; `ReadAPMConfig` in `apm_otel_config_reader.cc`). It is
false until then, so OBI data sent earlier is kept (API §6.3). A failed poll keeps the last good
snapshot (6.2), so during an agent outage drops follow that snapshot.

`processorhelper` counts the items of traces, metrics and logs in and out of the processor at the
default telemetry level (`otelcol_processor_incoming_items`, `otelcol_processor_outgoing_items`;
collector `service/internal/metricviews/views.go` at `v0.162.0` drops only
`otelcol_processor_internal_duration` below `detailed`). The processor removes nothing else, so the
difference counts the drops.

## 8. Testing

Every module runs `go test -race` locally on any platform; nothing needs Linux or root. Each lookup
rule and each rewrite has a positive and a negative case, and each module reaches 80% coverage.

Extension:

- An `httptest.Server` serving the two API §4.2 examples as `testdata/` files, plus API §7.7's cases:
  an empty `entities` that replaces a non-empty snapshot, a 503, a refused connection and an unknown
  extra key. Also a 404, a timeout, a body that does not parse and a body over the cap, each keeping
  the last good snapshot.
- Lookup tables per `Resolver` method: container IDs matching by prefix in either direction, with a
  `containerd://` prefix, and at 11 characters (a miss); two entities in one container with the same
  `ns_pid` (a miss); `ns_pid` 0; a host-mode container process whose `ns_pid` differs from `pid`, absent
  from the host-process index; a reused PID whose `stat` start time differs from the entity's (a miss);
  a `stat` whose `comm` contains `) (`; a `stat` read denied with `fs.ErrPermission`, logged once;
  `python` against `python3.11` (a pass) and `java` against `node` (a miss); an `exe_path` ending in
  ` (deleted)`; `ByHostPID` without an executable name (a miss); a foreign `host.name`, and this host's
  FQDN and upper-case name (both hits); `unknown` and `k8s-case` names (misses); set lookups whose names
  agree, disagree, or include an unnamed entity (`ByOBI` skips it, `ByContainer` misses); a `ByOBI`
  call leaving the snapshot unchanged.
- `ByProfilerPID`: a host and a container process; a container sibling whose `ns_pid` equals the
  profiled host PID (not returned); a reused PID whose newer holder started before the profile (the
  newer one), after it (the older one), during it or within the boot time's resolution of it (misses);
  each boundary, at `end` and at `start` minus the resolution, and one tick past it; no boot time; a
  poll whose `/proc/stat` is missing or has no parsable `btime`, warned once.
- `APMAttachedByOBI`: attached and not; one attached entity among several sharing the key, their names
  agreeing or not (hits); an unnamed attached entity (a hit); a null `obi_identity`; and the API §4.2
  example decoded with only `otel_attached` (a miss), with `apm_attached` under either
  `apm_data_reporting`, and with neither.
- Lifecycle: the mdatagen-generated tests, `goleak`, `Shutdown` without `Start` and twice, and config
  validation of each rule in 6.1.

Processor, against a recording fake `Resolver`:

- Each rule's selection and rewrite, and that a miss calls no later rule's method, for example rule 3
  never falling to `ByContainer` or `ByHostPID`.
- `ByHostPID` never called for a resource carrying any `container.*` or `k8s.*` attribute.
- Two `service.name` keys, both rewritten; a resource without `service.name`, left without one;
  `appName` under rule 1; both `job` forms under rule 2; a `target.info` point under a resource without
  the OBI key, renamed from its own `service.name`.
- `Start` failing for a missing extension and for one that is not a `Resolver`; traces, metrics, logs
  and profiles passing through unchanged when every lookup misses.
- The profiler rule for both scope-name forms and not for a name that only starts with
  `ebpf-profiler`; a miss calling no resource rule; the window spanning every profile; a profile
  resource gaining `service.name` under the profiler rule and under rule 3.
- The OBI drop (7.4): a rule 2 resource dropped whole from traces, metrics and logs with no name lookup;
  a rule 1 resource, and a resource or point without OBI's distro name, carrying the attached key, kept;
  for every point type, a `target.info` point dropped with the metric, scope and resource it empties,
  each of them kept when it holds another entry or arrived empty; a profile resource with an attached
  key renamed and kept.

End to end, by hand on a host running the agent with `ENTITY_ENDPOINT_ENABLED=true` (API §7.7).

## 9. Registration and release

Each module is registered as the fork's `nr` modules are:

- `versions.yaml` (`contrib-base`), `metadata.yaml` `status.codeowners`, a `.chloggen/` entry and an
  `NR_CHANGELOG.md` section.
- The files generated from `metadata.yaml`: `.github/CODEOWNERS`, `.github/component_labels.txt` and
  the issue templates (`make update-codeowners`); the `.chloggen/config.yaml` components list
  (`make generate-chloggen-components`; CI fails when it is out of date); `reports/distributions/`
  (`make gendistributions`).
- `make crosslink` for the `replace` directives, and `go mod tidy` in each module: `make gotidy` covers
  only the modules in `internal/tidylist/tidylist.txt`, which lists none of the `nr` modules.
- `make generate` for the mdatagen output.

`metadata.yaml`:

- Stability is `development`.
- `status.codeowners.active` holds a marked placeholder that the repo owner replaces before the PR.
- The processor sets `tests: skip_lifecycle: true`. The generated lifecycle test starts it under a host
  with no extensions, where `Start` fails by design (7.1), and the fake-`Resolver` tests of section 8
  cover its lifecycle instead.

The extension's and the processor's READMEs state the requirements of section 4 and the pipeline
placement of section 2. Done means `make lint`, `make test` and `make generate` with no diff pass in
each module, and `make checkapi` passes from the repository root. Tagging happens with the other `nr`
modules at release time.

## 10. Decisions

| Decision | By | Rejected alternative, and why |
|---|---|---|
| The agent's entity endpoint is the naming source | User, 2026-10-30 | Porting the agent's naming to Go (`/proc` scanning, APM and OTel config readers, a uprobe on OBI), which puts privileged BPF code in the collector |
| One name per process; never add a `service.name` | User, 2026-10-30 | - |
| OBI's traces, metrics and logs are dropped for a process with a New Relic APM agent attached (`apm_attached`), and nothing else is dropped | User, 2026-12-01 | Gating on `apm_data_reporting`, the agent's switch for its own APM output: it is false for every entity under `REPORT_APM_DATA=false`, so all OBI data would go; it ignores attach under `REPORT_APM_DATA=true`, so none would; and it is false for unnamed and filtered entities with no APM agent. Also gating on `otel_attached`, which the agent sets from a non-empty `OTEL_SERVICE_NAME` or `OTEL_EXPORTER_OTLP_*` variable, wherever the SDK exports (`apm_otel_config_reader.cc:948-957,985-988`), while OBI's default exclusion already skips OTel-instrumented services |
| One attached entity among those sharing an OBI key is enough, named or not | User, 2026-11-24 | - |
| A process with New Relic APM configuration but no running APM agent, which the agent also marks `apm_attached` (7.4), loses its OBI data | User, 2026-12-01 | - |
| Collector and agent are colocated, as Kubernetes DaemonSets or as host processes | User, 2026-10-30 | - |
| `container.id` is the only container scope | User, 2026-10-30 | Pod-UID and pod-name rules: the container ID is unique on the host, and the agent derives its `container_id` from the process's cgroup, matching it against the pod's container statuses only to find `container_name` (`kube_attribute_processor.cc:392-419`) |
| The bare host-PID rule (rule 5) is kept | User, 2026-10-30 | Dropping it, which leaves the on-host deployment's SDK telemetry unnamed |
| Every hit rewrites, whatever source the agent's name came from; `unknown` and `k8s-case` are no name | User, 2026-10-30 | Rewriting only with names that outrank OBI's (API §6.4), alone or with base names replacing `unknown_service*`: both keep a sender's own name on processes the agent names only by a Kubernetes Service or generated name, so such a process carries two names |
| Rules 1 and 2 rely on a README precondition that the agent and OBI export to their own host's collector | User, 2026-10-30 | Comparing `host.name` when the resource carries one |
| The agent chart's changes (section 4) are separate work in the agent repo | User, 2026-10-30 | - |
| Profiles are a fourth signal, rewritten at the resource like traces and logs | User, 2026-11-03 | Waiting for the collector's profiles API to leave development |
| eBPF profiler profiles take only a profiler rule, keyed by host PID | User, 2026-11-03 | Rules 1 to 5, under which rule 3 reads the profiler's host PID as container-local and can return a sibling's name |
| A profile hit adds `service.name` when the resource has none | User, 2026-11-03 | Never adding, which leaves the profiles of processes without an SDK or `OTEL_SERVICE_NAME` unnamed |
| A reused PID resolves by the profile's time window; an exited holder the agent still retains, whose PID a process with the same executable and no entity took, can lend that process its name | User, 2026-11-03 | Reading the holder's start time from a host `/proc` mounted into the collector pod, which is exact but adds a config key and a chart change |
| The profiler is recognized by its scope name's last path segment, `ebpf-profiler` | Design | A config list of scope names, for a binary nobody renames |
| `ByProfilerPID` requires an executable name | Design | Checking it only when sent, which leaves the accepted PID-reuse case with no guard |
| A plain extension, not an observer | Design | `observer.Observable`: `receivercreator` rules must begin with one of its eight built-in endpoint types (API §7.3), so a process endpoint has no consumer, and the processor needs point lookups |
| The interface sits in `pkg/nrserviceid` | Design | The processor requiring the extension module, whose component class may export only `NewFactory` |
| `entity_name` as served | Design | Re-deriving the name from `apm_config`, `otel_config` and `base_entity_name` |
| `ByContainer` hits only when every match is named and all agree | Design | Ignoring unnamed matches, which hands a neighbour's name to a process the agent left unnamed |
| `ByOBI` skips unnamed matches, so an unnamed process's OBI data takes its named neighbour's name | User, 2026-12-03 | Requiring every match named, which leaves a container's OBI data under OBI's own name: the processes of one container share OBI's key (API §6.2; in Docker, OBI v1.0.0 used the container name for both `service.name` and `service.instance.id`, seen in its OTLP export on 2026-12-03), its data carries no PID to tell them apart, and the agent can leave some of them unnamed (API §4.1 `entity_name`) |
| Rule 5 requires an executable name; rule 3 checks one when present | Design | No executable requirement on rule 5, whose only other guards cannot tell a host-named container's PID from a host PID (section 4) |
| The executable check ignores version suffixes | Design | Exact base names, under which Python never matches (6.4) |
| `host.name` matches the agent's name ignoring case, or as its FQDN | Design | A `host_name` override in config, which serves one spelling only |
| A `stat` read failure is a miss | Design | API §7.4's fallback to the bare-PID index, which on-host can match an exited process the PID's new holder replaced |
| Retry at the next tick | Design | Exponential backoff, which buys nothing against one loopback request per interval |
| The attach check is its own `Resolver` method, `APMAttachedByOBI` | Design | Returning the flag from `ByOBI`, whose hit depends on the entities' names, which the drop ignores |
| Only the metrics, scopes and resources the drop empties are removed | Design | Removing every empty one, as `filterprocessor` does (`metrics.go:199-239`), which also removes what other senders sent empty |
| Drops are counted by `processorhelper`'s item counters (7.4) | Design | A dedicated counter or a rate-limited log line, which repeats incoming minus outgoing |
| No self-telemetry and no conflict logging | Design | Counters per rule and a rate-limited conflict log, added once operating the processor shows the need |
| `poll_interval` 10 s, `timeout` 2 s | Design | API §7.2 suggests 5-30 s and a timeout well under the interval |

## 11. Left to the builder

File layout inside each module, error and log wording, fixture layout, the README text, and every
`metadata.yaml` field section 9 does not set.
