namespace Protabyte.WorkerHealth;

public enum DemandTracking { Tracked, None }
public enum WorkOwnership { Active, Standby }
public enum DependencyState { Healthy, Degraded, Unavailable, Unknown }
public enum Liveness { Live, NotLive, NotApplicable }
public enum Readiness { Ready, NotReady }
public enum Progress { Disabled, Completed, Stopping, StartupFailed, Starting, Standby, Stalled, Active, Idle, Waiting, Unverified }
public enum Overall { Unhealthy, Degraded, Starting, Healthy, NotApplicable }
public enum RecoveryHistory { Known, Unknown }
public enum DemandState { Empty, Pending, Unknown, NotTracked }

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

public sealed record DemandReading(DemandState State, long? Count);

// No OpenedAt: the host knows that nothing was open.
public sealed record RecoverySeed(DateTimeOffset? OpenedAt, string? Cause);
public sealed record ClosedRecovery(DateTimeOffset OpenedAt, DateTimeOffset ClosedAt, TimeSpan Duration);
public sealed record RecoveryRecord(RecoveryHistory History, bool Open, DateTimeOffset? OpenedAt,
    string? Cause, int? FailedCycles, ClosedRecovery? LastClosed);

public sealed record WorkerSnapshot(WorkerIdentity Identity, DateTimeOffset CapturedAt,
    TimeSpan Uptime, WorkOwnership Ownership,
    Liveness Liveness, Readiness Readiness, IReadOnlyList<string> NotReadyReasons,
    Progress Progress, Overall Overall, IReadOnlyList<string> Reasons,
    bool CauseUnresolved, DemandReading Demand, IReadOnlyDictionary<string, DependencyState> Dependencies,
    RecoveryRecord Recovery, long RejectedSignals);

// A null state or overall means unknown.
public sealed record GroupMember(string Replica, string Run, Overall? State);
public sealed record GroupAssessment(Overall? Overall, IReadOnlyList<GroupMember> Members, IReadOnlyList<string> Reasons);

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

internal static class ReasonCodes
{
    // Readiness only.
    public const string Disabled = "disabled";
    public const string Completed = "completed";
    public const string Starting = "starting";
    public const string StartupFailed = "startup_failed";

    public const string NotLive = "not_live";
    public const string StartupDeadlineExceeded = "startup_deadline_exceeded";
    public const string StartupReportedFailed = "startup_reported_failed";
    public const string CycleOverrun = "cycle_overrun";
    public const string NextCycleOverdue = "next_cycle_overdue";
    public const string NoUsefulProgress = "no_useful_progress";
    public const string StandbyNotConfirmed = "standby_not_confirmed";
    public const string RecoveryUnconfirmed = "recovery_unconfirmed";
    public const string LastCycleFailed = "last_cycle_failed";
    public const string AdmissionRefused = "admission_refused";
    public const string DependencyUnavailable = "dependency_unavailable";
    public const string DependencyDegraded = "dependency_degraded";
    public const string DependencyUnknown = "dependency_unknown";
    public const string DemandUnknown = "demand_unknown";
    public const string Stopping = "stopping";
    public const string ReplicaUnknown = "replica_unknown";
    public const string NoActiveReplica = "no_active_replica";
}
