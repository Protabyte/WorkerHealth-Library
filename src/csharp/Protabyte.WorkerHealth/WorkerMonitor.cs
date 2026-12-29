using System.Text.RegularExpressions;

namespace Protabyte.WorkerHealth;

// One replica, one run, one loop. It observes: it never schedules, retries or restarts anything.
//
// All deadlines are times since the run started, on the monotonic clock. The wall clock is read
// once, at the start (WH-TIME-01). State changes only when a signal arrives, so what began between
// two signals can be worked out afterwards, at the instant it began (WH-TIME-04, WH-REC-01).
public sealed partial class WorkerMonitor : IWorkerMonitor
{
    readonly object gate = new();
    readonly WorkerIdentity identity;
    readonly WorkerHealthOptions? options;
    readonly TimeProvider clock;
    readonly long startStamp;
    readonly DateTimeOffset startWall;

    TimeSpan lastSignal;
    TimeSpan lastLive;
    TimeSpan activeSince;
    TimeSpan lastStandby;
    TimeSpan? lastCycleEnd;
    TimeSpan? lastUseful;
    Cycle? current;
    TimeSpan? windowStart;     // the first cycle begun since one last ended (WH-CYC-06)
    Cycle? extension;          // the one cycle that may push the progress due time out (WH-PRG-04)
    bool anyCycleBegun;
    bool startupComplete;
    bool everStarted;
    string? startupFailureCode;
    bool stopping;
    bool completed;
    bool admitted = true;
    bool lastEndedFailed;
    WorkOwnership ownership = WorkOwnership.Active;
    long rejected;

    Reading? demand;
    static readonly TimeSpan OldestAge = TimeSpan.MaxValue / 2;
    bool presumed;             // eligible work remains until a zero is accepted (WH-DEM-03)
    TimeSpan presumedAt;

    readonly Dictionary<string, (DependencyState State, bool Required, TimeSpan At)> dependencies = new(StringComparer.Ordinal);

    bool open;
    DateTimeOffset openedAt;
    string cause = "";
    int failedCycles;
    ClosedRecovery? lastClosed;
    readonly RecoveryHistory history;

    sealed record Reading(long? Count, TimeSpan AsOf);

    WorkerMonitor(WorkerIdentity identity, WorkerHealthOptions? options, TimeProvider clock, RecoverySeed? seed)
    {
        this.identity = identity;
        this.options = options;
        this.clock = clock;
        startStamp = clock.GetTimestamp();
        startWall = clock.GetUtcNow();
        history = seed is null ? RecoveryHistory.Unknown : RecoveryHistory.Known;
        if (seed?.OpenedAt is { } opened)
        {
            open = true;
            openedAt = opened;
            cause = Code(seed.Cause);
        }
    }

    public static WorkerMonitor Start(WorkerIdentity identity, WorkerHealthOptions options,
        TimeProvider clock, RecoverySeed? seed = null)
    {
        ArgumentNullException.ThrowIfNull(identity);
        ArgumentNullException.ThrowIfNull(options);
        ArgumentNullException.ThrowIfNull(clock);
        Validate(options);
        return new(identity, options, clock, seed);
    }

    public static WorkerMonitor Disabled(WorkerIdentity identity, TimeProvider clock)
    {
        ArgumentNullException.ThrowIfNull(identity);
        ArgumentNullException.ThrowIfNull(clock);
        return new(identity, null, clock, null);
    }

    static void Validate(WorkerHealthOptions o)
    {
        foreach (var (value, name) in new[]
        {
            (o.HeartbeatTimeout, nameof(o.HeartbeatTimeout)), (o.StartupDeadline, nameof(o.StartupDeadline)),
            (o.NextCycleDeadline, nameof(o.NextCycleDeadline)), (o.CycleBudget, nameof(o.CycleBudget)),
            (o.MaxCycleBudget, nameof(o.MaxCycleBudget)), (o.UsefulProgressDeadline, nameof(o.UsefulProgressDeadline)),
            (o.DemandMaxAge, nameof(o.DemandMaxAge)), (o.DependencyMaxAge, nameof(o.DependencyMaxAge)),
        })
            if (value <= TimeSpan.Zero) throw new ArgumentOutOfRangeException(name, "every duration must be positive");
        if (o.CycleBudget > o.MaxCycleBudget)
            throw new ArgumentOutOfRangeException(nameof(o.CycleBudget), "cycleBudget must not exceed maxCycleBudget");
        if (!Enum.IsDefined(o.DemandTracking)) throw new ArgumentOutOfRangeException(nameof(o.DemandTracking));
    }

    // ----- signals -----

    public void Heartbeat() => Signal(now => lastLive = now);

    public IWorkCycle BeginCycle(TimeSpan? budget = null)
    {
        if (budget <= TimeSpan.Zero) budget = null;    // no time left is no declaration (WH-CYC-07, D-17)
        if (options is null) return new Cycle(this, default, budget, first: false);   // its signals are ignored
        Cycle cycle = null!;
        Signal(now =>
        {
            lastLive = now;
            windowStart ??= now;       // abandoning an unfinished cycle does not restart the overrun window
            var capped = budget > options.MaxCycleBudget ? options.MaxCycleBudget : budget;    // WH-CYC-07
            cycle = new Cycle(this, windowStart.Value, capped, first: !anyCycleBegun);
            anyCycleBegun = true;
            current = cycle;           // an unfinished cycle is abandoned, neither success nor failure
            extension ??= cycle;       // none was in flight at the anchor, so this is the first after it
        });
        return cycle;
    }

    public void Ownership(WorkOwnership value)
    {
        if (!Enum.IsDefined(value)) throw new ArgumentOutOfRangeException(nameof(value));
        Signal(now =>
        {
            lastLive = now;
            if (value == WorkOwnership.Standby)
            {
                lastStandby = now;
                startupComplete = everStarted = true;
                startupFailureCode = null;
                if (ownership != WorkOwnership.Standby)
                {
                    current = null;        // a change to standby abandons the cycle in flight (WH-PRG-07)
                    windowStart = null;    // and clears its window (WH-CYC-06)
                }
            }
            else if (ownership == WorkOwnership.Standby)
            {
                activeSince = now;
                extension = current;
            }
            ownership = value;
        });
    }

    public void Demand(long? eligible, TimeSpan? age = null)
    {
        if (eligible < 0) throw new ArgumentOutOfRangeException(nameof(eligible), "a count cannot be negative");
        var old = age ?? TimeSpan.Zero;
        if (old > OldestAge) old = OldestAge;    // so that later subtractions cannot overflow
        Signal(now =>
        {
            if (old < TimeSpan.Zero) { rejected++; return; }    // it cannot be right (WH-DEM-05)
            var asOf = now - old;      // the observation time, on the monotonic clock
            if (asOf < demand?.AsOf) { rejected++; return; }
            demand = new(eligible, asOf);
            if (eligible == 0) presumed = false;
            else if (eligible > 0 && !presumed)
            {
                presumed = true;
                presumedAt = now;
                extension = current;
            }
        });
    }

    public void Dependency(string name, DependencyState state, bool required)
    {
        ArgumentNullException.ThrowIfNull(name);
        if (!CodePattern().IsMatch(name)) throw new ArgumentException("a dependency name must match [a-z0-9_.]{1,64}", nameof(name));
        if (!Enum.IsDefined(state)) throw new ArgumentOutOfRangeException(nameof(state));
        Signal(now => dependencies[name] = (state, required, now));
    }

    public void Admission(bool value) => Signal(_ => admitted = value);

    public void StartupFailed(string code) => Signal(now =>
    {
        startupComplete = false;
        startupFailureCode = Code(code);
        Open(now, startupFailureCode);
    });

    public void Stopping() => Signal(_ => stopping = true);

    public void Completed() => Signal(_ => completed = true);

    void UsefulWork(Cycle cycle, long units)
    {
        if (units < 0) throw new ArgumentOutOfRangeException(nameof(units), "a count cannot be negative");
        OnCurrent(cycle, now =>
        {
            if (units == 0) return;
            cycle.LastUseful = now;
            lastUseful = now;
            extension = cycle;         // useful work moves the anchor, and this cycle is in flight at it
        });
    }

    enum CycleResult { Completed, NoWorkClaimed, Skipped, Failed, Cancelled }

    void End(Cycle cycle, CycleResult result, string? code = null) => OnCurrent(cycle, now =>
    {
        current = null;
        windowStart = null;
        lastCycleEnd = now;
        lastEndedFailed = result == CycleResult.Failed;
        if (result is CycleResult.Completed or CycleResult.NoWorkClaimed)
        {
            startupComplete = everStarted = true;
            startupFailureCode = null;
        }
        if (result == CycleResult.Failed)
        {
            Open(now, Code(code));
            failedCycles++;
        }
        else if (result == CycleResult.Completed && open && cycle.LastUseful is not null)
        {
            var closedAt = startWall + now;
            var duration = closedAt > openedAt ? closedAt - openedAt : TimeSpan.Zero;    // a seed may be in the future
            lastClosed = new(openedAt, closedAt, duration);
            open = false;
        }
    });

    void OnCurrent(Cycle cycle, Action<TimeSpan> apply) => Signal(now =>
    {
        if (cycle != current) { rejected++; return; }
        lastLive = now;
        apply(now);
    });

    // What began before the signal is recorded first, then the signal takes effect, then what the
    // signal itself made true.
    void Signal(Action<TimeSpan> apply)
    {
        lock (gate)
        {
            var now = Now();
            if (options is null) return;    // a disabled replica ignores everything
            Observe(now);
            apply(now);
            lastSignal = now;
            Observe(now);
        }
    }

    TimeSpan Now() => clock.GetElapsedTime(startStamp);

    void Open(TimeSpan at, string why) => Open(startWall + at, why);

    void Open(DateTimeOffset at, string why)
    {
        if (open) return;
        open = true;
        openedAt = at;
        cause = why;
        failedCycles = 0;
    }

    // Opens recovery for a startup failure or a stall, at the instant it began.
    void Observe(TimeSpan now)
    {
        if (open || options is null) return;
        var began = Conditions(now)
            .Select(c => (c.Code, At: c.Limit > lastSignal ? c.Limit : lastSignal))
            .ToList();
        if (began.Count == 0) return;
        var first = began.Min(c => c.At);
        Open(startWall + first, began.First(c => c.At == first).Code);    // ties: the order of WH-PRG-01 to 03
    }

    // The time-limited conditions that hold now, each with the limit it passed.
    List<(string Code, TimeSpan Limit)> Conditions(TimeSpan now)
    {
        var held = new List<(string, TimeSpan)>();
        var o = options!;
        if (completed || stopping) return held;
        void Test(string code, TimeSpan from, TimeSpan limit)
        {
            if (now - from > limit) held.Add((code, from + limit));
        }

        if (!startupComplete)
        {
            if (startupFailureCode is null && StartupDue(now) is { } due) held.Add((ReasonCodes.StartupDeadlineExceeded, due));
            return held;
        }
        if (ownership == WorkOwnership.Standby)
        {
            Test(ReasonCodes.StandbyNotConfirmed, lastStandby, o.NextCycleDeadline);
            return held;
        }
        if (current is { } cycle)
            // Useful work of a cycle this one abandoned counts too (WH-PRG-01, D-16).
            Test(ReasonCodes.CycleOverrun, lastUseful > cycle.Start ? lastUseful.Value : cycle.Start, cycle.Budget ?? o.CycleBudget);
        else
            Test(ReasonCodes.NextCycleOverdue, lastCycleEnd > activeSince ? lastCycleEnd.Value : activeSince, o.NextCycleDeadline);

        if (o.DemandTracking == DemandTracking.Tracked && presumed)
        {
            var anchor = presumedAt > activeSince ? presumedAt : activeSince;
            if (lastUseful > anchor) anchor = lastUseful.Value;
            var due = Add(anchor, o.UsefulProgressDeadline);
            if (current is { Budget: { } budget } && current == extension)
            {
                var extended = Add(current.Start, budget);
                if (extended > due) due = extended;
            }
            if (now > due) held.Add((ReasonCodes.NoUsefulProgress, due));
        }
        return held;
    }

    // The instant the start deadline was passed, or null. A first cycle inside its declared budget
    // holds the deadline off (WH-STA-04).
    TimeSpan? StartupDue(TimeSpan now)
    {
        var o = options!;
        var due = o.StartupDeadline;
        if (current is { First: true, Budget: { } budget })
        {
            var end = Add(current.LastUseful ?? current.Start, budget);
            if (end > due) due = end;
        }
        return !everStarted && now > due ? due : null;
    }

    static TimeSpan Add(TimeSpan a, TimeSpan b) => a > TimeSpan.MaxValue - b ? TimeSpan.MaxValue : a + b;

    static string Code(string? code) => code is not null && CodePattern().IsMatch(code) ? code : "unclassified";

    [GeneratedRegex(@"\A[a-z0-9_.]{1,64}\z")]
    private static partial Regex CodePattern();

    // ----- the answer -----

    public WorkerSnapshot Capture()
    {
        lock (gate)
        {
            var now = Now();
            if (options is null) return NotRunning(now, Progress.Disabled, ReasonCodes.Disabled);
            Observe(now);
            var o = options;

            var reading = Read(now, o);
            var deps = dependencies.ToDictionary(d => d.Key,
                d => now - d.Value.At > o.DependencyMaxAge ? DependencyState.Unknown : d.Value.State, StringComparer.Ordinal);
            var recovery = new RecoveryRecord(history, open, open ? openedAt : null, open ? cause : null,
                open ? failedCycles : null, lastClosed);
            if (completed)
                return NotRunning(now, Progress.Completed, ReasonCodes.Completed) with { Demand = reading, Dependencies = deps, Recovery = recovery };

            var liveness = now - lastLive > o.HeartbeatTimeout ? Liveness.NotLive : Liveness.Live;
            var stalls = Conditions(now).Select(c => c.Code).ToList();
            var (progress, progressReasons) = Assess(now, o, reading, stalls);

            var notReady = new List<string>();
            if (stopping) notReady.Add(ReasonCodes.Stopping);
            if (liveness == Liveness.NotLive) notReady.Add(ReasonCodes.NotLive);
            if (progress == Progress.StartupFailed) notReady.Add(ReasonCodes.StartupFailed);
            if (progress == Progress.Starting) notReady.Add(ReasonCodes.Starting);
            if (!admitted) notReady.Add(ReasonCodes.AdmissionRefused);
            if (deps.Any(d => dependencies[d.Key].Required && d.Value == DependencyState.Unavailable))
                notReady.Add(ReasonCodes.DependencyUnavailable);
            if (deps.Any(d => dependencies[d.Key].Required && d.Value == DependencyState.Unknown))
                notReady.Add(ReasonCodes.DependencyUnknown);

            var demandUnknown = reading.State == DemandState.Unknown && progress == Progress.Unverified;
            var reasons = new List<string>();
            if (liveness == Liveness.NotLive) reasons.Add(ReasonCodes.NotLive);
            reasons.AddRange(progressReasons);
            if (open) reasons.Add(ReasonCodes.RecoveryUnconfirmed);
            if (lastEndedFailed) reasons.Add(ReasonCodes.LastCycleFailed);
            if (!admitted) reasons.Add(ReasonCodes.AdmissionRefused);
            if (deps.ContainsValue(DependencyState.Unavailable)) reasons.Add(ReasonCodes.DependencyUnavailable);
            if (deps.ContainsValue(DependencyState.Degraded)) reasons.Add(ReasonCodes.DependencyDegraded);
            if (deps.ContainsValue(DependencyState.Unknown)) reasons.Add(ReasonCodes.DependencyUnknown);
            if (demandUnknown) reasons.Add(ReasonCodes.DemandUnknown);
            if (stopping) reasons.Add(ReasonCodes.Stopping);

            var overall =
                liveness == Liveness.NotLive || progress is Progress.StartupFailed or Progress.Stalled ? Overall.Unhealthy
                : open || lastEndedFailed || !admitted || deps.Values.Any(d => d != DependencyState.Healthy) || demandUnknown || stopping ? Overall.Degraded
                : progress == Progress.Starting ? Overall.Starting
                : Overall.Healthy;

            return new(identity, startWall + now, now, ownership, liveness,
                notReady.Count == 0 ? Readiness.Ready : Readiness.NotReady, notReady,
                progress, overall, reasons, progressReasons.Contains(ReasonCodes.CycleOverrun),
                reading, deps, recovery, rejected);
        }
    }

    // The table of section 8, first row that applies. The reasons are those of a failed start or a stall.
    (Progress, List<string>) Assess(TimeSpan now, WorkerHealthOptions o, DemandReading reading, List<string> stalls)
    {
        if (stopping) return (Progress.Stopping, []);
        if (!startupComplete)
        {
            var why = new List<string>();
            if (startupFailureCode is not null) why.Add(ReasonCodes.StartupReportedFailed);
            if (StartupDue(now) is not null) why.Add(ReasonCodes.StartupDeadlineExceeded);
            return why.Count > 0 ? (Progress.StartupFailed, why) : (Progress.Starting, []);
        }
        if (stalls.Count > 0) return (Progress.Stalled, stalls);
        if (ownership == WorkOwnership.Standby) return (Progress.Standby, []);
        if (current is not null) return (Progress.Active, []);
        if (reading.State == DemandState.Empty) return (Progress.Idle, []);
        if (lastUseful is { } useful && now - useful <= o.UsefulProgressDeadline) return (Progress.Active, []);
        return (reading.State == DemandState.Pending ? Progress.Waiting : Progress.Unverified, []);
    }

    DemandReading Read(TimeSpan now, WorkerHealthOptions o)
    {
        if (o.DemandTracking == DemandTracking.None) return new(DemandState.NotTracked, null);
        if (demand is not { Count: { } count } r || now - r.AsOf > o.DemandMaxAge) return new(DemandState.Unknown, null);
        return count == 0 ? new(DemandState.Empty, null) : new(DemandState.Pending, count);
    }

    // Disabled and completed replicas: nothing applies to them but that.
    WorkerSnapshot NotRunning(TimeSpan now, Progress progress, string reason) =>
        new(identity, startWall + now, now, ownership, Liveness.NotApplicable, Readiness.NotReady, [reason],
            progress, Overall.NotApplicable, [], false, new(DemandState.Unknown, null),
            new Dictionary<string, DependencyState>(),
            new(history, false, null, null, null, null), rejected);

    sealed class Cycle(WorkerMonitor owner, TimeSpan start, TimeSpan? budget, bool first) : IWorkCycle
    {
        public TimeSpan Start { get; } = start;
        public TimeSpan? Budget { get; } = budget;
        public bool First { get; } = first;
        public TimeSpan? LastUseful;

        public void UsefulWork(long units) => owner.UsefulWork(this, units);
        public void Complete() => owner.End(this, CycleResult.Completed);
        public void NoWorkClaimed() => owner.End(this, CycleResult.NoWorkClaimed);
        public void Skip() => owner.End(this, CycleResult.Skipped);
        public void Fail(string code) => owner.End(this, CycleResult.Failed, code);
        public void Cancel() => owner.End(this, CycleResult.Cancelled);
    }
}
