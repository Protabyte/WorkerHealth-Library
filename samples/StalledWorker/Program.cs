// A made-up worker: it starts, does work, then keeps its loop running while claiming nothing
// although items are waiting. Its heartbeat stays fresh and its progress check fails.
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Diagnostics.HealthChecks;
using Protabyte.WorkerHealth;
using Protabyte.WorkerHealth.HealthChecks;

var clock = new SampleClock(); // the sample waits for nothing
var monitor = WorkerMonitor.Start(
    new WorkerIdentity("synthetic-worker", "replica-1", "run-1"),
    new WorkerHealthOptions
    {
        HeartbeatTimeout = TimeSpan.FromSeconds(60),
        StartupDeadline = TimeSpan.FromMinutes(2),
        NextCycleDeadline = TimeSpan.FromSeconds(90),
        CycleBudget = TimeSpan.FromMinutes(5),
        MaxCycleBudget = TimeSpan.FromMinutes(30),
        UsefulProgressDeadline = TimeSpan.FromMinutes(10),
        DemandMaxAge = TimeSpan.FromMinutes(2),
        DependencyMaxAge = TimeSpan.FromMinutes(2),
        DemandTracking = DemandTracking.Tracked,
    },
    clock);

var services = new ServiceCollection();
services.AddLogging();
services.AddHealthChecks().AddWorkerHealth(monitor);
using var provider = services.BuildServiceProvider();
var health = provider.GetRequiredService<HealthCheckService>();

async Task Show(string moment)
{
    var report = await health.CheckHealthAsync();
    var progress = report.Entries["synthetic-worker:progress"];
    Console.WriteLine($"{moment,-28} live={report.Entries["synthetic-worker:live"].Status}" +
        $" ready={report.Entries["synthetic-worker:ready"].Status}" +
        $" progress={progress.Status} ({progress.Description})");
}

// One pass of the worker's loop: report the queue, then claim and finish one item, or find none.
void Pass(long waiting, bool claims)
{
    monitor.Heartbeat();
    monitor.Demand(waiting);
    var cycle = monitor.BeginCycle();
    if (claims) { cycle.UsefulWork(1); cycle.Complete(); }
    else cycle.NoWorkClaimed();
}

await Show("started");
Pass(3, claims: true);
await Show("first item done");
for (var i = 0; i < 22; i++) { clock.Advance(TimeSpan.FromSeconds(30)); Pass(2, claims: false); }
await Show("11 minutes of empty claims");
Pass(2, claims: true);
await Show("an item is done again");

sealed class SampleClock : TimeProvider
{
    long ticks;
    public override long TimestampFrequency => TimeSpan.TicksPerSecond;
    public override long GetTimestamp() => ticks;
    public override DateTimeOffset GetUtcNow() => new DateTimeOffset(2000, 1, 1, 0, 0, 0, TimeSpan.Zero).AddTicks(ticks);
    public void Advance(TimeSpan by) => ticks += by.Ticks;
}
