# Behavior contract: worker health

Contract version **0.2-draft**. This document describes intended behavior. The examples cover a subset of these rules.

This contract stands alone. It depends on no application, database, queue, scheduler or cloud service.

"MUST", "MUST NOT" and "MAY" identify requirements. Rules without those words are mandatory unless qualified.

## 1. Model

A **worker** is a named logical job runner. A **replica** is one instance of it. A **run** is one process lifetime of a replica, and every start of a process needs a new run name: a group takes a repeated name for the same run. A **cycle** is one pass of the replica's work loop.

The library observes. It never schedules, retries, restarts, repairs or takes work.

Five questions are answered separately, and none is derived from another unless a rule says so:

| Question | Answers |
|---|---|
| Liveness: is the loop still checking in? | `live`, `not_live`, `not_applicable` |
| Readiness: could this replica accept work now? | `ready`, `not_ready` with reasons |
| Progress: is it doing what it should? | `disabled`, `completed`, `stopping`, `startup_failed`, `starting`, `standby`, `stalled`, `active`, `idle`, `waiting`, `unverified` |
| Dependency health, per named dependency | `healthy`, `degraded`, `unavailable`, `unknown` |
| Recovery: is a past failure still unproven as fixed? | open or closed, with times |

An **overall** summary is `unhealthy`, `degraded`, `starting`, `healthy` or `not_applicable`.

## 2. Inputs

| Signal | Meaning | Counts as a liveness signal |
|---|---|---|
| heartbeat | The loop is running | yes |
| begin cycle, optional budget | A pass started. The budget is the longest it expects to go without useful work | yes |
| useful work(units) | Units of real work were committed | yes |
| end cycle(result) | `completed`, `noWorkClaimed`, `skipped`, `failed(code)` or `cancelled` | yes |
| ownership(active or standby) | Whether this replica currently holds the work | yes |
| demand(count or unknown, optional age) | Eligible work waiting | no |
| dependency(name, state, required) | A dependency observation | no |
| admission(admitted or refused) | Whether the host lets this replica accept work. Admitted until told otherwise | no |
| startup failed(code) | The host knows initialization failed | no |
| stopping, completed | Orderly shutdown; a one-shot worker finished | no |

A replica may also be created `disabled`: not scheduled in this deployment.

Signals on the current cycle are liveness signals even when they carry zero units. A rejected signal is not.

A run may be given a **recovery seed**: what the host knows about an earlier run's open failure, including "none open".

## 3. Time

| ID | Requirement |
|---|---|
| WH-TIME-01 | Deadlines and durations MUST use a monotonic clock. A change to the wall clock MUST NOT change any answer, with one exception: it can change which of two runs of a replica counts as later (WH-GRP-04), because two processes share no monotonic clock. A recorded time is the wall time at run start plus monotonic elapsed time |
| WH-TIME-02 | The clock MUST be replaceable, so that every rule can be tested without waiting |
| WH-TIME-03 | A limit is overdue only when the elapsed time is **greater than** the limit. At exactly the limit it is not overdue |
| WH-TIME-04 | An answer at time t MUST NOT depend on how often, or whether, health was read before t |
| WH-TIME-05 | Signals take effect when received, in the order received |

Options, all required: `heartbeatTimeout`, `startupDeadline`, `nextCycleDeadline`, `cycleBudget`, `maxCycleBudget`, `usefulProgressDeadline`, `demandMaxAge`, `dependencyMaxAge`, and `demandTracking` (`tracked` or `none`). For groups: `snapshotMaxAge`, `ownerlessDeadline`.

| ID | Requirement |
|---|---|
| WH-OPT-01 | Every duration MUST be positive, and `cycleBudget` MUST NOT exceed `maxCycleBudget`. There are no hidden minimums or defaults |

## 4. Liveness

| ID | Requirement |
|---|---|
| WH-LIV-01 | A replica is `not_live` when the time since its last liveness signal (or since the run started, if none) is overdue against `heartbeatTimeout` |
| WH-LIV-02 | Liveness MUST NOT depend on demand, dependencies, admission, progress or recovery |
| WH-LIV-03 | A heartbeat proves only liveness. It MUST NOT count as useful work, complete startup, close recovery or extend any progress limit |
| WH-LIV-04 | For a disabled or completed replica, liveness is `not_applicable` |

## 5. Startup

| ID | Requirement |
|---|---|
| WH-STA-01 | Startup completes at the first cycle that ends `completed` or `noWorkClaimed`, or the first `standby` ownership signal |
| WH-STA-02 | Until startup completes, progress is `starting` unless startup has failed |
| WH-STA-03 | Startup has failed when the host reported it, or the time since the run started is overdue against `startupDeadline`. Progress is then `startup_failed` even if the replica is live. When the host reported a failure and the deadline has also passed, both codes are reported. The deadline code is not reported once startup has ever completed. |
| WH-STA-04 | While the **first** cycle of the run is in flight with a declared budget that is not overdue, the startup deadline does not apply. Useful work restarts that budget as in WH-PRG-01. Abandoning the first cycle ends the exception |
| WH-STA-05 | Startup failure is not permanent. Anything that satisfies WH-STA-01 completes startup, including after a reported failure; the recovery record remains as section 10 says |

A host process having started is not evidence that the worker initialized.

## 6. Readiness

| ID | Requirement |
|---|---|
| WH-RDY-01 | A replica is `ready` only when none of these reasons applies: `disabled`, `completed`, `stopping`, `not_live`, `startup_failed`, `starting`, `admission_refused`, `dependency_unavailable`, `dependency_unknown`. All that apply are reported. `startup_failed` and `starting` are reported only while progress has that value. A disabled or completed replica reports only that reason |
| WH-RDY-02 | Only a **required** dependency affects readiness. An optional dependency still gives its reason code and can make the overall `degraded`. |
| WH-RDY-03 | A stall does not by itself make a replica `not_ready` |
| WH-RDY-04 | A standby replica whose startup is complete can be `ready` |

## 7. Demand and dependencies

| ID | Requirement |
|---|---|
| WH-DEM-01 | The newest accepted observation replaces the one before it, including a failed or unknown one. Demand is `empty` when that observation is zero and no older than `demandMaxAge`, `pending` with a count when it is positive and no older than that, otherwise `unknown`. With `demandTracking` none it is `not_tracked`. A standby replica still reports it. A disabled replica has no options, so it reports demand `unknown`, never `not_tracked`; it reports no dependencies, and recovery closed with history `unknown`. A completed replica still reports its demand, dependencies and recovery record. |
| WH-DEM-02 | A missing, failed or stale reading MUST be `unknown`, never `empty` |
| WH-DEM-03 | Once positive demand is observed, eligible work is **presumed** to remain until a zero observation is accepted. `unknown`, staleness, heartbeats and cycle results do not clear the presumption. An accepted zero ends it even when it is already older than `demandMaxAge`. An observation received in standby counts too: the presumption can begin or end there. The anchor of WH-PRG-03 is never earlier than the moment the replica became active. |
| WH-DEM-04 | A cycle that ends `noWorkClaimed` says nothing about demand |
| WH-DEM-05 | An observation MAY state its **age**, how old the reading already is when the host passes it on. Without one the age is zero. An observation with a negative age MUST be ignored and counted as a rejected signal; it is not a caller error. The observation time is the time of receipt less the age; later ageing uses the monotonic clock. An observation whose time is earlier than that of the newest accepted one MUST be ignored and counted as a rejected signal. A failed or unknown observation has an observation time too, and takes part in this order. A host measures the age on one clock, and leaves it out only for a reading it has just taken. A negative count is a caller error |
| WH-DEP-01 | A dependency observation older than `dependencyMaxAge` is `unknown`. A dependency never observed does not appear and blocks nothing; a host that needs it at start reports it `unknown` |
| WH-DEP-02 | Dependency health MUST NOT change liveness |

## 8. Progress

A **stall** is the progress answer `stalled`. The conditions below are not evaluated while an earlier row applies, so during startup there is no stall reason and no recovery from one.

Progress is the first of these that applies:

| Order | Answer | When |
|---|---|---|
| 1 | `disabled` | Created disabled |
| 2 | `completed` | Completed was signalled |
| 3 | `stopping` | Stopping was signalled |
| 4 | `startup_failed` | WH-STA-03 |
| 5 | `starting` | WH-STA-02 |
| 6 | `stalled` or `standby` | Ownership is standby: `stalled` (`standby_not_confirmed`) if the last standby signal is overdue against `nextCycleDeadline`, otherwise `standby` |
| 7 | `stalled` | Any condition in WH-PRG-01 to 03 holds. All that hold are reported |
| 8 | `active` | A cycle is in flight |
| 9 | `idle` | Demand is `empty` |
| 10 | `active` | Useful work was recorded, and the time since the last is not overdue against `usefulProgressDeadline` |
| 11 | `waiting` | Demand is `pending` |
| 12 | `unverified` | Anything else |

| ID | Requirement |
|---|---|
| WH-PRG-01 | `cycle_overrun`: a cycle is in flight and the time since the later of its start (see WH-CYC-06) and the last useful work recorded since then, by this cycle or any cycle abandoned since then, is overdue against its declared budget, or `cycleBudget` if none was declared. So a replacing cycle that declares a budget shorter than the time already elapsed from that point is overdue as soon as it begins |
| WH-PRG-02 | `next_cycle_overdue`: no cycle is in flight and the time since the later of the last cycle end and the moment the replica became active is overdue against `nextCycleDeadline`. A replica is active from run start, or from the latest change from standby to active. A cycle end of any result counts, `skipped`, `failed` and `cancelled` included. Abandoning a cycle is not an end. |
| WH-PRG-03 | `no_useful_progress` (only with `demandTracking` tracked): eligible work is presumed, and now is past the **progress due time**. The anchor is the latest of: when the zero-to-positive observation that began the presumption was received, the last useful work, and when the replica became active. The due time is the anchor plus `usefulProgressDeadline`. Useful work counts here even if its cycle later fails |
| WH-PRG-04 | One cycle may extend the progress due time: the cycle in flight at the anchor, or, if there is none, the first one begun after it. While that cycle is in flight and declared a budget, the due time is at least its start plus that budget. Later cycles cannot extend it. "Its start" is the start as WH-CYC-06 counts it, which for a replacing cycle is earlier than its own. |
| WH-PRG-05 | A cycle that ends without useful work MUST NOT move the anchor, whatever its result |
| WH-PRG-06 | `idle` requires `empty` demand. Without it, silence or empty polls give `unverified` or `waiting`, never `idle` |
| WH-PRG-07 | Standby suspends WH-PRG-01 to 03, and the progress answer ignores demand while in standby. A change to standby abandons any cycle in flight |
| WH-PRG-08 | The library reports a cause only when its observations establish it. `cycle_overrun` cannot tell slow from blocked, and the answer is marked unresolved while it is a current reason |

## 9. Cycles

| ID | Requirement |
|---|---|
| WH-CYC-01 | One cycle per monitor is in flight at a time. Parallel lanes use separate monitors. Beginning a cycle abandons the previous one, which is then neither a success nor a failure |
| WH-CYC-02 | A signal for a cycle that is no longer current MUST be ignored and counted as a rejected signal |
| WH-CYC-03 | Zero units record nothing. A negative count is a caller error |
| WH-CYC-04 | `skipped` and `cancelled` end a cycle without completing startup or opening recovery. A deadline the host enforces is reported as `failed`, not `cancelled` |
| WH-CYC-05 | A failure code, from a cycle or from startup, MUST match `[a-z0-9_.]{1,64}`. Anything else is recorded as `unclassified` |
| WH-CYC-06 | Abandoning a cycle MUST NOT restart the overrun window. A cycle that replaces an unfinished one counts its start from the first cycle begun since one last ended. A change to standby clears the window |
| WH-CYC-07 | A declared budget longer than `maxCycleBudget` counts as `maxCycleBudget`, wherever a declared budget is used. A declared budget of zero or less counts as not declared, and is not a caller error. |

## 10. Recovery

| ID | Requirement |
|---|---|
| WH-REC-01 | Recovery opens when a cycle ends `failed`, when startup fails, or when a stall begins. It opens at the first instant the condition holds, not when someone noticed. For a limit, that instant is recorded as the limit itself (start plus limit; where a first-cycle budget held off the startup deadline, the end of that budget). When a signal makes the condition hold, such as the end of a cycle that had extended the due time, it is the time of that signal. A condition that still holds when recovery closes opens a new recovery at that moment. |
| WH-REC-02 | While open, the first opening time and cause are kept. `failedCycles` counts the cycles of this run that ended `failed` while it was open, including one that opened it |
| WH-REC-03 | Recovery closes only when a cycle that recorded useful work ends `completed`. It records the closing time and the duration from opening |
| WH-REC-04 | A heartbeat, `noWorkClaimed`, `skipped`, a zero demand observation, or useful work in a cycle that then fails MUST NOT close recovery |
| WH-REC-05 | A run with no seed reports history `unknown`. It MUST NOT claim there was no earlier failure. History is `known` only when a seed was supplied, and describes earlier runs. A seeded open failure keeps its original opening time, and a duration that spans runs uses the times the host supplied. A duration is never negative: a seeded opening time later than the closing time gives zero |
| WH-REC-06 | The **cause** is the failure code for a failure reported with one (a failed cycle, a reported startup failure), and otherwise the reason code of the condition that held first. If several began at the same instant, the first in the order of WH-PRG-01 to 03 |
| WH-REC-07 | The record holds `history` and `open`; while open, `openedAt`, `cause` and `failedCycles`; after a closure, `lastClosed` with `openedAt`, `closedAt` and duration. A closed record has no `cause` or `failedCycles`. `lastClosed` stays when recovery opens again, until the next closure replaces it |

## 11. Overall

| ID | Requirement |
|---|---|
| WH-OVR-01 | `not_applicable` when disabled or completed |
| WH-OVR-02 | Otherwise `unhealthy` when `not_live`, or progress is `startup_failed` or `stalled` |
| WH-OVR-03 | Otherwise `degraded` when any of: recovery open; the last ended cycle failed; admission refused; a dependency is `degraded`, `unavailable` or `unknown`; demand is `unknown` and progress is `unverified`; stopping. "Demand is `unknown` and progress is `unverified`" is one condition with two parts. |
| WH-OVR-04 | Otherwise `starting` when progress is `starting`, else `healthy` |
| WH-OVR-05 | Every applicable reason code is reported, whatever the level. The order of codes in `reasons` and `notReadyReasons` has no meaning. |

Reason codes: `not_live`, `startup_deadline_exceeded`, `startup_reported_failed`, `cycle_overrun`, `next_cycle_overdue`, `no_useful_progress`, `standby_not_confirmed`, `recovery_unconfirmed`, `last_cycle_failed`, `admission_refused`, `dependency_unavailable`, `dependency_degraded`, `dependency_unknown`, `demand_unknown`, `stopping`. `demand_unknown` is reported whenever demand is `unknown` and progress is `unverified`, also when the level is `unhealthy`. Startup and stall codes are reported only while progress is `startup_failed` or `stalled`; `recovery_unconfirmed` while recovery is open; `last_cycle_failed` while the last cycle that ended did so `failed`, including while the next is in flight. A disabled or completed replica has no reason codes.

## 12. Replicas

| ID | Requirement |
|---|---|
| WH-GRP-01 | Every replica is assessed separately, and each member of a group stays visible by replica and run |
| WH-GRP-02 | A group takes the worst member, in the order `unhealthy`, `unknown`, `degraded`, `starting`, `healthy`. A healthy replica MUST NOT hide another |
| WH-GRP-03 | A snapshot the group received more than `snapshotMaxAge` ago, on the group's monotonic clock, makes that replica `unknown` |
| WH-GRP-04 | Runs of a replica are ordered by their **recorded start**, a snapshot's capture time less its uptime, never by when a snapshot arrives. A snapshot of another run replaces the one held only if its recorded start is later, or the run held is `completed` or `disabled`. Within one run, a snapshot replaces the one held only if its uptime is longer. Any other snapshot MUST be ignored. An ignored snapshot has no effect, then or later: it is not kept, does not refresh the one held, and does not count for WH-GRP-06. A removed replica is forgotten only when the host says so. Of two runs with the same recorded start, the one already held stays, unless it is `completed` or `disabled`. If a machine's clock is set back between two runs by the time between their starts or more, and the run held is neither `completed` nor `disabled`, the new run is ignored: the replica reads `unknown` once that snapshot is too old, until it is forgotten or a run with a later start reports. Because a finished or disabled run gives way to any run, a late report from an older run can bring its replica back: the group shows what that report said until it is too old, then `unknown`, until the replica is forgotten or a run with a later start reports. While such a report is of an active run, `no_active_replica` is not reported. In the same way, a finished run's report that arrives again after a new run whose clock is behind takes the new run's place, and the replica is missing from the group until the new run reports again. |
| WH-GRP-05 | `disabled` and `completed` replicas are not members, whatever the age of their snapshot. A group with no members is `unknown`. A group with no members has no reason codes: there is no replica to call unknown. |
| WH-GRP-06 | When every member is in standby, and the time since the group received a snapshot from an active member (or since the earliest run start, if it never did) is overdue against `ownerlessDeadline`, the group is `unhealthy` with `no_active_replica`. For this rule a run's start is placed on the group's clock: the receipt time less the snapshot's uptime. A member is in standby when the snapshot held for it says so, however old. A member whose last snapshot says active stays active for this rule, even when it is `unknown`. The earliest run start is among the members' held snapshots. |
| WH-GRP-07 | A group reports its own reason codes only: `replica_unknown` and `no_active_replica`. Replica reasons stay with the replica |
| WH-GRP-08 | The library cannot notice a replica that never published. A group with nothing published is `unknown`; a group with other members says nothing about the missing one, so the host MUST detect an absent process by other means |

## 13. Safety and reporting

| ID | Requirement |
|---|---|
| WH-SAFE-01 | Metric labels and unauthenticated health responses contain only worker name, closed states and reason codes. No work item ids, payloads, customer identifiers or exception text appear anywhere. The in-process snapshot also holds identity, times, dependency names and failure codes; dependency names follow the WH-CYC-05 pattern |
| WH-SAFE-02 | Replica and run are resource identity, not metric labels |
| WH-SAFE-03 | The monitor MUST be safe to use from several threads, and each assessment MUST describe one consistent moment |
| WH-SAFE-04 | A failure inside the library or its reporting MUST NOT stop the worker's work. If the host's clock throws, the exception reaches the caller unchanged and the signal has no effect. |

## 14. Public interface (proposed)

Names may still change before a release.

```csharp
namespace Protabyte.WorkerHealth;

public sealed record WorkerIdentity(string Worker, string Replica, string Run);

public sealed record WorkerHealthOptions
{
    public required TimeSpan HeartbeatTimeout { get; init; }
    public required TimeSpan StartupDeadline { get; init; }
    public required TimeSpan NextCycleDeadline { get; init; }
    public required TimeSpan CycleBudget { get; init; }
    public required TimeSpan MaxCycleBudget { get; init; }
    public required TimeSpan UsefulProgressDeadline { get; init; }
    public required TimeSpan DemandMaxAge { get; init; }
    public required TimeSpan DependencyMaxAge { get; init; }
    public required DemandTracking DemandTracking { get; init; }
}

public interface IWorkerMonitor
{
    void Heartbeat();
    IWorkCycle BeginCycle(TimeSpan? budget = null);
    void Ownership(WorkOwnership ownership);
    void Demand(long? eligible, TimeSpan? age = null);
    void Dependency(string name, DependencyState state, bool required);
    void Admission(bool admitted);
    void StartupFailed(string code);
    void Stopping();
    void Completed();
    WorkerSnapshot Capture();
}

public interface IWorkCycle
{
    void UsefulWork(long units);
    void Complete();
    void NoWorkClaimed();
    void Skip();
    void Fail(string code);
    void Cancel();
}

public sealed class WorkerMonitor : IWorkerMonitor
{
    public static WorkerMonitor Start(WorkerIdentity identity, WorkerHealthOptions options,
        TimeProvider clock, RecoverySeed? seed = null);
    public static WorkerMonitor Disabled(WorkerIdentity identity, TimeProvider clock);
}

public sealed class WorkerGroup
{
    public WorkerGroup(TimeSpan snapshotMaxAge, TimeSpan ownerlessDeadline, TimeProvider clock);
    public void Publish(WorkerSnapshot snapshot);
    public void Forget(string replica);
    public GroupAssessment Assess();
}

public sealed record RecoverySeed(DateTimeOffset? OpenedAt, string? Cause);   // no OpenedAt: none open
public sealed record ClosedRecovery(DateTimeOffset OpenedAt, DateTimeOffset ClosedAt, TimeSpan Duration);
public sealed record RecoveryRecord(RecoveryHistory History, bool Open, DateTimeOffset? OpenedAt,
    string? Cause, int? FailedCycles, ClosedRecovery? LastClosed);
public sealed record GroupMember(string Replica, string Run, Overall? State);   // null: unknown
public sealed record GroupAssessment(Overall? Overall, IReadOnlyList<GroupMember> Members,
    IReadOnlyList<string> Reasons);                                             // null: unknown

public sealed record WorkerSnapshot(WorkerIdentity Identity, DateTimeOffset CapturedAt,
    TimeSpan Uptime, WorkOwnership Ownership,
    Liveness Liveness, Readiness Readiness, IReadOnlyList<string> NotReadyReasons,
    Progress Progress, Overall Overall, IReadOnlyList<string> Reasons,
    bool CauseUnresolved, DemandReading Demand, IReadOnlyDictionary<string, DependencyState> Dependencies,
    RecoveryRecord Recovery, long RejectedSignals);
```

### Health check adapter

An optional adapter for ASP.NET Core health checks registers three checks:

| ID | Requirement |
|---|---|
| WH-HC-01 | Tag `live`: `Unhealthy` only when `not_live`. It MUST NOT fail for a stall, a dependency, demand or standby |
| WH-HC-02 | Tag `ready`: `Healthy` when `ready`, else `Unhealthy` |
| WH-HC-03 | Tag `progress`: `healthy` and `not_applicable` to `Healthy`; `starting` and `degraded` to `Degraded`; `unhealthy` and `unknown` to `Unhealthy` |
| WH-HC-04 | When the monitor cannot be read, tag `live` MUST be `Healthy`, and tags `ready` and `progress` `Unhealthy`. Nothing of the failure is in an answer (WH-SAFE-01) |
