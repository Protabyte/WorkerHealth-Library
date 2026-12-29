using System.Text.Json.Nodes;
using System.Text.RegularExpressions;
using Cases;
using Protabyte.WorkerHealth;

// Runs fixtures/regression-cases.json against the library, then the checks that
// no case can express. Not part of the accepted qualification.

var root = AppContext.BaseDirectory;
while (!File.Exists(Path.Combine(root, "fixtures", "regression-cases.json")))
    root = Path.GetDirectoryName(root.TrimEnd(Path.DirectorySeparatorChar)) ?? throw new InvalidOperationException("no fixtures/regression-cases.json above the program");
var file = JsonNode.Parse(File.ReadAllText(Path.Combine(root, "fixtures", "regression-cases.json")))!.AsObject();

var failures = new List<string>();
void Require(bool holds, string what) { if (!holds) failures.Add(what); }

var cases = file["cases"]!.AsArray().Select(c => c!.AsObject()).ToList();
var checks = cases.Sum(c => c["checks"]!.AsArray().Count);
Require(cases.Count == 8 && checks == 18, $"the file holds {cases.Count} cases and {checks} checks, not 8 and 18");
foreach (var @case in cases)
{
    var outcome = Runner.Run(file, @case, (options, clock) => new LibrarySubject(options, clock));
    failures.AddRange(outcome.Failures.Select(f => $"{outcome.Id} {f}"));
}
var caseFailures = failures.Count;

Ordinary.LockHeld(Require);
Ordinary.Forgetting(Require);
Ordinary.ForgettingKeepsWhatWasHeard(Require);
Ordinary.LateDependency(Require);
Ordinary.SeedText(Require);

foreach (var failure in failures.Take(12)) Console.WriteLine($"FAIL {failure}");
Console.WriteLine($"Regression: {cases.Count} cases, {checks} checks, {caseFailures} differences; 5 ordinary checks, {failures.Count - caseFailures} failures.");
return failures.Count == 0 ? 0 : 1;

static class Ordinary
{
    static readonly WorkerIdentity Id = new("worker", "r1", "a");

    static WorkerHealthOptions Options() => new()
    {
        HeartbeatTimeout = TimeSpan.FromMinutes(1), StartupDeadline = TimeSpan.FromMinutes(1),
        NextCycleDeadline = TimeSpan.FromMinutes(1), CycleBudget = TimeSpan.FromMinutes(1),
        MaxCycleBudget = TimeSpan.FromHours(1), UsefulProgressDeadline = TimeSpan.FromMinutes(1),
        DemandMaxAge = TimeSpan.FromMinutes(1), DependencyMaxAge = TimeSpan.FromMinutes(1),
        DemandTracking = DemandTracking.Tracked,
    };

    // A clock that runs a probe while the library is reading it.
    sealed class ProbeClock : TimeProvider
    {
        public Action? Probe;
        public override long TimestampFrequency => TimeSpan.TicksPerSecond;
        public override long GetTimestamp()
        {
            var probe = Probe;
            Probe = null;
            probe?.Invoke();
            return 0;
        }
        public override DateTimeOffset GetUtcNow() => ControlledClock.Epoch;
    }

    // While one call is reading the clock, a second thread tries to read the
    // same object. It must not get through (WH-SAFE-03, WH-TIME-05).
    static void Held(Action<bool, string> require, ProbeClock clock, string name, Action call, Action read)
    {
        Thread? other = null;
        var through = false;
        var probed = false;
        clock.Probe = () =>
        {
            probed = true;
            other = new Thread(() => read());
            other.Start();
            through = other.Join(TimeSpan.FromMilliseconds(200));
        };
        call();
        other?.Join();
        require(probed, $"{name}: the clock was not read");
        require(!through, $"{name}: another thread got in while the clock was being read");
    }

    public static void LockHeld(Action<bool, string> require)
    {
        var clock = new ProbeClock();
        var monitor = WorkerMonitor.Start(Id, Options(), clock);
        IWorkCycle cycle = monitor.BeginCycle();
        void Read() => monitor.Capture();
        foreach (var (name, call) in new (string, Action)[]
        {
            ("heartbeat", monitor.Heartbeat), ("begin", () => cycle = monitor.BeginCycle()),
            ("ownership", () => monitor.Ownership(WorkOwnership.Active)), ("demand", () => monitor.Demand(1)),
            ("dependency", () => monitor.Dependency("db", DependencyState.Healthy, true)),
            ("admission", () => monitor.Admission(true)), ("useful work", () => cycle.UsefulWork(1)),
            ("complete", () => cycle.Complete()), ("no work", () => cycle.NoWorkClaimed()), ("skip", () => cycle.Skip()),
            ("fail", () => cycle.Fail("x")), ("cancel", () => cycle.Cancel()),
            ("startup failed", () => monitor.StartupFailed("x")), ("stopping", monitor.Stopping),
            ("completed", monitor.Completed), ("capture", () => monitor.Capture()),
        })
            Held(require, clock, name, call, Read);

        var groupClock = new ProbeClock();
        var group = new WorkerGroup(TimeSpan.FromMinutes(1), TimeSpan.FromMinutes(3), groupClock);
        var snapshot = WorkerMonitor.Start(Id, Options(), new ProbeClock()).Capture();
        void Assess() => group.Assess();
        Held(require, groupClock, "publish", () => group.Publish(snapshot), Assess);
        Held(require, groupClock, "assess", () => group.Assess(), Assess);
        // Forget reads no clock, so it is tried while Assess holds the lock.
        Held(require, groupClock, "forget", () => group.Assess(), () => group.Forget("r1"));
    }

    // The case form has no event for forgetting a replica (WH-GRP-04).
    public static void Forgetting(Action<bool, string> require)
    {
        var group = new WorkerGroup(TimeSpan.FromMinutes(1), TimeSpan.FromMinutes(3), new ControlledClock());
        foreach (var replica in (string[])["r1", "r2"])
            group.Publish(WorkerMonitor.Start(Id with { Replica = replica }, Options(), new ControlledClock()).Capture());
        group.Forget("r1");
        var left = group.Assess().Members.Select(m => m.Replica).ToList();
        require(left is ["r2"], $"after forgetting r1 the group holds [{string.Join(", ", left)}]");
    }

    // The group goes on counting from when it last heard an active member, also
    // after that replica is forgotten (WH-GRP-06).
    public static void ForgettingKeepsWhatWasHeard(Action<bool, string> require)
    {
        var clock = new ControlledClock();
        var active = WorkerMonitor.Start(Id, Options(), clock);
        var standby = WorkerMonitor.Start(Id with { Replica = "r2" }, Options(), clock);
        var group = new WorkerGroup(TimeSpan.FromMinutes(1), TimeSpan.FromMinutes(3), clock);
        clock.MoveTo(200);
        standby.Ownership(WorkOwnership.Standby);
        group.Publish(active.Capture());
        group.Publish(standby.Capture());
        group.Forget("r1");
        bool Ownerless() => group.Assess().Reasons.Contains("no_active_replica");
        require(!Ownerless(), "after forgetting the active replica, the standby's run start was counted instead");
        clock.MoveTo(381);
        require(Ownerless(), "no replica has been active for 181 s, and the group does not say so");
    }

    // A dependency report still takes effect after stopping and after
    // completing (WH-TIME-05, WH-DEM-01).
    public static void LateDependency(Action<bool, string> require)
    {
        foreach (var (name, end) in new (string, Action<WorkerMonitor>)[]
        {
            ("stopping", m => m.Stopping()), ("completed", m => m.Completed()),
        })
        {
            var monitor = WorkerMonitor.Start(Id, Options(), new ControlledClock());
            end(monitor);
            monitor.Dependency("db", DependencyState.Unavailable, true);
            var seen = monitor.Capture().Dependencies;
            require(seen.TryGetValue("db", out var state) && state == DependencyState.Unavailable,
                $"a dependency report after {name} was not taken");
        }
    }

    // Text that is not a code must not reach a snapshot (WH-SAFE-01). What is
    // written in its place is not settled, so only its shape is required.
    public static void SeedText(Action<bool, string> require)
    {
        const string Private = "Customer 7 timeout";
        var cause = WorkerMonitor.Start(Id, Options(), new ControlledClock(),
            new RecoverySeed(ControlledClock.Epoch, Private)).Capture().Recovery.Cause;
        require(cause is not null && Regex.IsMatch(cause, @"\A[a-z0-9_.]{1,64}\z"), $"a seed's text reached the snapshot: {cause}");
    }
}
