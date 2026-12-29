using Cases;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Diagnostics.HealthChecks;
using Protabyte.WorkerHealth;
using Protabyte.WorkerHealth.HealthChecks;
using static Microsoft.Extensions.Diagnostics.HealthChecks.HealthStatus;

// The expected statuses are the table of docs/CONTRACT.md, "Health check adapter".
int checks = 0, failed = 0;
void Expect(string requirement, string what, bool ok)
{
    checks++;
    if (!ok) { failed++; Console.WriteLine($"FAIL {requirement}: {what}"); }
}

Expect("WH-HC-01", "live", WorkerHealthChecks.Live(Liveness.Live) == Healthy);
Expect("WH-HC-01", "not_live", WorkerHealthChecks.Live(Liveness.NotLive) == Unhealthy);
Expect("WH-HC-01", "not_applicable", WorkerHealthChecks.Live(Liveness.NotApplicable) == Healthy);
Expect("WH-HC-02", "ready", WorkerHealthChecks.Ready(Readiness.Ready) == Healthy);
Expect("WH-HC-02", "not_ready", WorkerHealthChecks.Ready(Readiness.NotReady) == Unhealthy);
(Overall?, HealthStatus)[] table =
[
    (Overall.Healthy, Healthy), (Overall.NotApplicable, Healthy), (Overall.Starting, Degraded),
    (Overall.Degraded, Degraded), (Overall.Unhealthy, Unhealthy), (null, Unhealthy),
];
foreach (var (value, status) in table)
    Expect("WH-HC-03", value?.ToString() ?? "unknown", WorkerHealthChecks.Progress(value) == status);
Expect("WH-HC-03", "every overall answer is in the table", Enum.GetValues<Overall>().All(v => table.Any(t => t.Item1 == v)));

static TimeSpan S(int seconds) => TimeSpan.FromSeconds(seconds);
var options = new WorkerHealthOptions
{
    HeartbeatTimeout = S(60), StartupDeadline = S(120), NextCycleDeadline = S(90), CycleBudget = S(300),
    MaxCycleBudget = S(1800), UsefulProgressDeadline = S(600), DemandMaxAge = S(120), DependencyMaxAge = S(120),
    DemandTracking = DemandTracking.Tracked,
};
// Planted words: none of them may appear in a response (WH-SAFE-01).
var identity = new WorkerIdentity("synthetic-worker", "planted-replica", "planted-run");

// One provider per monitor, so that a second read asks the same registered checks again.
ServiceProvider Register(Action<IHealthChecksBuilder> add)
{
    var services = new ServiceCollection();
    services.AddLogging();
    add(services.AddHealthChecks());
    return services.BuildServiceProvider();
}

async Task<IReadOnlyDictionary<string, HealthReportEntry>> Read(ServiceProvider provider) =>
    (await provider.GetRequiredService<HealthCheckService>().CheckHealthAsync()).Entries;

// The contract's words, written out here rather than taken from the adapter.
var liveWords = new Dictionary<Liveness, string>
    { [Liveness.Live] = "live", [Liveness.NotLive] = "not_live", [Liveness.NotApplicable] = "not_applicable" };
var readyWords = new Dictionary<Readiness, string> { [Readiness.Ready] = "ready", [Readiness.NotReady] = "not_ready" };
var progressWords = new Dictionary<Progress, string>
{
    [Progress.Disabled] = "disabled", [Progress.Completed] = "completed", [Progress.Stopping] = "stopping",
    [Progress.StartupFailed] = "startup_failed", [Progress.Starting] = "starting", [Progress.Standby] = "standby",
    [Progress.Stalled] = "stalled", [Progress.Active] = "active", [Progress.Idle] = "idle",
    [Progress.Waiting] = "waiting", [Progress.Unverified] = "unverified",
};
var overallWords = new Dictionary<Overall, string>
{
    [Overall.Unhealthy] = "unhealthy", [Overall.Degraded] = "degraded", [Overall.Starting] = "starting",
    [Overall.Healthy] = "healthy", [Overall.NotApplicable] = "not_applicable",
};

// Everything a response holds is compared, so nothing beyond the worker's name, closed states
// and reason codes can be in it (WH-SAFE-01).
bool Holds(HealthReportEntry entry, string tag, string state, IReadOnlyList<string> reasons, string? overall)
{
    var keys = overall is null ? new[] { "reasons", "state", "worker" } : ["overall", "reasons", "state", "worker"];
    return entry.Tags.SequenceEqual([tag])
        && entry.Exception is null
        && entry.Description == (reasons.Count == 0 ? state : $"{state}: {string.Join(", ", reasons)}")
        && entry.Data.Keys.Order(StringComparer.Ordinal).SequenceEqual(keys)
        && "synthetic-worker".Equals(entry.Data["worker"])
        && state.Equals(entry.Data["state"])
        && entry.Data["reasons"] is string[] given && given.SequenceEqual(reasons)
        && (overall is null || overall.Equals(entry.Data["overall"]));
}

// One real monitor driven into each state, read through the registered checks.
async Task State(string what, HealthStatus live, HealthStatus ready, HealthStatus progress,
    Action<WorkerMonitor, ControlledClock> drive, bool disabled = false)
{
    var clock = new ControlledClock();
    var monitor = disabled ? WorkerMonitor.Disabled(identity, clock) : WorkerMonitor.Start(identity, options, clock);
    drive(monitor, clock);
    using var provider = Register(b => b.AddWorkerHealth(monitor));
    var got = await Read(provider);
    var names = got.Keys.Order(StringComparer.Ordinal).ToArray();
    var named = names.SequenceEqual(["synthetic-worker:live", "synthetic-worker:progress", "synthetic-worker:ready"]);
    Expect("WH-HC-01 to 03", $"{what}: the three checks were {string.Join(", ", names)}", named);
    if (!named) return;
    var (l, r, p) = (got["synthetic-worker:live"], got["synthetic-worker:ready"], got["synthetic-worker:progress"]);
    var seen = (l.Status, r.Status, p.Status);
    Expect("WH-HC-01 to 03", $"{what}: live, ready, progress were {seen}", seen == (live, ready, progress));

    Says(what, l, r, p, monitor.Capture());
}

void Says(string what, HealthReportEntry l, HealthReportEntry r, HealthReportEntry p, WorkerSnapshot s)
{
    Expect("WH-SAFE-01", $"{what}: what the live check says",
        Holds(l, "live", liveWords[s.Liveness], s.Liveness == Liveness.NotLive ? ["not_live"] : [], null));
    Expect("WH-SAFE-01", $"{what}: what the ready check says",
        Holds(r, "ready", readyWords[s.Readiness], s.NotReadyReasons, null));
    Expect("WH-SAFE-01", $"{what}: what the progress check says",
        Holds(p, "progress", progressWords[s.Progress], s.Reasons, overallWords[s.Overall]));
    Expect("WH-SAFE-02", $"{what}: neither replica nor run is in an answer", new[] { l, r, p }.All(e =>
    {
        var said = string.Join(" ", e.Tags.Append(e.Description ?? "").Concat(e.Data.Select(d =>
            $"{d.Key} {(d.Value is string[] many ? string.Join(" ", many) : d.Value)}")));
        return !said.Contains("planted-replica") && !said.Contains("planted-run");
    }));
}

static void Pass(WorkerMonitor m) { m.Demand(0); m.BeginCycle().Complete(); }

await State("just started", Healthy, Unhealthy, Degraded, (_, _) => { });
await State("healthy", Healthy, Healthy, Healthy, (m, _) => Pass(m));
await State("required dependency unavailable", Healthy, Unhealthy, Degraded, (m, _) =>
{ Pass(m); m.Dependency("planted_dependency", DependencyState.Unavailable, required: true); });
await State("optional dependency unavailable", Healthy, Healthy, Degraded, (m, _) =>
{ Pass(m); m.Dependency("planted_dependency", DependencyState.Unavailable, required: false); });
await State("admission refused", Healthy, Unhealthy, Degraded, (m, _) => { Pass(m); m.Admission(false); });
await State("heartbeat missing", Unhealthy, Unhealthy, Unhealthy, (m, c) => { Pass(m); c.MoveTo(61); });
await State("stalled, heartbeat fresh", Healthy, Healthy, Unhealthy, (m, c) =>
{
    Pass(m);
    m.Demand(4);
    for (var t = 30; t <= 630; t += 30) { c.MoveTo(t); m.BeginCycle().NoWorkClaimed(); }
});
await State("standby", Healthy, Healthy, Healthy, (m, _) => m.Ownership(WorkOwnership.Standby));
// A stall alone leaves a replica ready (WH-RDY-03).
await State("standby not confirmed", Healthy, Healthy, Unhealthy, (m, c) =>
{ m.Ownership(WorkOwnership.Standby); c.MoveTo(50); m.Heartbeat(); c.MoveTo(91); });
await State("demand unknown", Healthy, Healthy, Degraded, (m, c) =>
{ Pass(m); c.MoveTo(50); m.Heartbeat(); c.MoveTo(100); m.BeginCycle().NoWorkClaimed(); c.MoveTo(121); });
await State("recovery open", Healthy, Healthy, Degraded, (m, _) => { Pass(m); m.BeginCycle().Fail("planted_code"); });
await State("startup failed", Healthy, Unhealthy, Unhealthy, (m, _) => m.StartupFailed("planted_code"));
await State("stopping", Healthy, Unhealthy, Degraded, (m, _) => { Pass(m); m.Stopping(); });
await State("completed", Healthy, Unhealthy, Healthy, (m, _) => { Pass(m); m.Completed(); });
await State("disabled", Healthy, Unhealthy, Healthy, (_, _) => { }, disabled: true);

// Each check answers from the monitor as it is when asked, not as it was when registered or
// first read: all three change between the two reads here.
{
    var clock = new ControlledClock();
    var monitor = WorkerMonitor.Start(identity, options, clock);
    Pass(monitor);
    using var provider = Register(b => b.AddWorkerHealth(monitor));
    foreach (var (moment, at, status) in new[] { ("first read", 0, Healthy), ("second read", 61, Unhealthy) })
    {
        clock.MoveTo(at);
        var got = await Read(provider);
        var (l, r, p) = (got["synthetic-worker:live"], got["synthetic-worker:ready"], got["synthetic-worker:progress"]);
        Expect("WH-HC-01 to 03", $"the same three checks, {moment}", (l.Status, r.Status, p.Status) == (status, status, status));
        Says($"the same three checks, {moment}", l, r, p, monitor.Capture());
    }
}

// Two lanes of one worker need two names.
{
    var clock = new ControlledClock();
    using var provider = Register(b => b
        .AddWorkerHealth(WorkerMonitor.Start(identity, options, clock), "synthetic-worker-a")
        .AddWorkerHealth(WorkerMonitor.Start(identity, options, clock), "synthetic-worker-b"));
    var names = (await Read(provider)).Keys.Order(StringComparer.Ordinal);
    Expect("WH-CYC-01", "two lanes register six checks under their own names", names.SequenceEqual([
        "synthetic-worker-a:live", "synthetic-worker-a:progress", "synthetic-worker-a:ready",
        "synthetic-worker-b:live", "synthetic-worker-b:progress", "synthetic-worker-b:ready"]));
}

// A monitor that cannot be read does not fail live, fails the other two (WH-HC-04), and puts
// nothing of its failure in the report.
{
    using var provider = Register(b => b.AddWorkerHealth(new Unreadable(), "synthetic-worker"));
    var got = await Read(provider);
    Expect("WH-HC-04", "a failed read passes live and fails ready and progress", got.Count == 3 &&
        (got["synthetic-worker:live"].Status, got["synthetic-worker:ready"].Status, got["synthetic-worker:progress"].Status)
            == (Healthy, Unhealthy, Unhealthy));
    Expect("WH-SAFE-01", "a failed read leaves no text, data or exception", got.Count == 3 && got.Values.All(e =>
        e.Exception is null && string.IsNullOrEmpty(e.Description) && e.Data.Count == 0));
}

// A read that fails and then works again: the same checks answer from the monitor once it can be
// read, and keep nothing from the failure.
{
    var clock = new ControlledClock();
    var real = WorkerMonitor.Start(identity, options, clock);
    Pass(real);
    var monitor = new Unreadable { Instead = real };
    using var provider = Register(b => b.AddWorkerHealth(monitor, "synthetic-worker"));
    foreach (var (moment, fails) in new[] { ("before the failure", false), ("during it", true), ("after it", false) })
    {
        monitor.Fails = fails;
        var got = await Read(provider);
        var (l, r, p) = (got["synthetic-worker:live"], got["synthetic-worker:ready"], got["synthetic-worker:progress"]);
        var seen = (l.Status, r.Status, p.Status);
        Expect("WH-HC-04", $"{moment}: live, ready, progress were {seen}",
            seen == (Healthy, fails ? Unhealthy : Healthy, fails ? Unhealthy : Healthy));
        if (!fails) Says(moment, l, r, p, real.Capture());
    }
}

foreach (var blank in new[] { "", "  " })
{
    var refused = false;
    try { Register(b => b.AddWorkerHealth(WorkerMonitor.Start(identity, options, new ControlledClock()), blank)).Dispose(); }
    catch (ArgumentException) { refused = true; }
    Expect("adapter", "a blank name is refused", refused);
}

Console.WriteLine($"Health check adapter: {checks} checked, {failed} failed.");
return failed == 0 ? 0 : 1;

// Cannot be read, unless it is given a monitor and told not to fail.
sealed class Unreadable : IWorkerMonitor
{
    public IWorkerMonitor? Instead;
    public bool Fails;
    static InvalidOperationException Failure() => new("planted-payload");
    public WorkerSnapshot Capture() => Instead is null || Fails ? throw Failure() : Instead.Capture();
    public void Heartbeat() => throw Failure();
    public IWorkCycle BeginCycle(TimeSpan? budget = null) => throw Failure();
    public void Ownership(WorkOwnership ownership) => throw Failure();
    public void Demand(long? eligible, TimeSpan? age = null) => throw Failure();
    public void Dependency(string name, DependencyState state, bool required) => throw Failure();
    public void Admission(bool admitted) => throw Failure();
    public void StartupFailed(string code) => throw Failure();
    public void Stopping() => throw Failure();
    public void Completed() => throw Failure();
}
