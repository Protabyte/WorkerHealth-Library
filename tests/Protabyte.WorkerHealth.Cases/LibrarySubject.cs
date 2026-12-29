using System.Text.Json.Nodes;
using Protabyte.WorkerHealth;

namespace Cases;

// Turns a case's events into library calls, and the library's answers into the fixture's words.
public sealed class LibrarySubject(JsonObject options, ControlledClock clock) : ISubject
{
    readonly Dictionary<string, WorkerMonitor> monitors = [];
    readonly Dictionary<(string, string), IWorkCycle> cycles = [];
    readonly Dictionary<string, WorkerSnapshot> kept = [];    // snapshots held back for a late publish
    readonly WorkerGroup group = new(Seconds(options, "snapshotMaxAge"), Seconds(options, "ownerlessDeadline"), clock);

    static TimeSpan Seconds(JsonObject o, string key) => Time.Span(o[key]!);

    public static WorkerHealthOptions Options(JsonObject o) => new()
    {
        HeartbeatTimeout = Seconds(o, "heartbeatTimeout"),
        StartupDeadline = Seconds(o, "startupDeadline"),
        NextCycleDeadline = Seconds(o, "nextCycleDeadline"),
        CycleBudget = Seconds(o, "cycleBudget"),
        MaxCycleBudget = Seconds(o, "maxCycleBudget"),
        UsefulProgressDeadline = Seconds(o, "usefulProgressDeadline"),
        DemandMaxAge = Seconds(o, "demandMaxAge"),
        DependencyMaxAge = Seconds(o, "dependencyMaxAge"),
        DemandTracking = (string)o["demandTracking"]! switch
        {
            "tracked" => DemandTracking.Tracked,
            "none" => DemandTracking.None,
            var other => throw new InvalidDataException($"demandTracking {other}"),
        },
    };

    static DateTimeOffset At(JsonNode seconds) => ControlledClock.Epoch + Time.Span(seconds);

    public void Apply(JsonObject e)
    {
        var op = (string)e["op"]!;
        var replica = (string)e["replica"]!;
        string Text(string key) => (string)e[key]!;
        switch (op)
        {
            case "start":
                var seed = e["seed"] is JsonObject s
                    ? new RecoverySeed(s["openedAt"] is { } o ? At(o) : null, (string?)s["cause"]) : null;
                monitors[replica] = WorkerMonitor.Start(new("worker", replica, Text("run")), Options(options), clock, seed);
                return;
            case "disabled": monitors[replica] = WorkerMonitor.Disabled(new("worker", replica, "disabled"), clock); return;
            case "wallClockJump": clock.JumpWallClock(Time.Span(e["seconds"]!)); return;
            case "capture": kept[Text("as")] = monitors[replica].Capture(); return;
            case "publish": group.Publish(e["snapshot"] is null ? monitors[replica].Capture() : kept[Text("snapshot")]); return;
        }

        var monitor = monitors[replica];
        switch (op)
        {
            case "heartbeat": monitor.Heartbeat(); break;
            case "beginCycle":
                cycles[(replica, Text("cycle"))] = monitor.BeginCycle(e["budget"] is null ? null : Seconds(e, "budget"));
                break;
            case "useful": cycles[(replica, Text("cycle"))].UsefulWork((long)e["units"]!); break;
            case "endCycle":
                var cycle = cycles[(replica, Text("cycle"))];
                switch (Text("result"))
                {
                    case "completed": cycle.Complete(); break;
                    case "noWorkClaimed": cycle.NoWorkClaimed(); break;
                    case "skipped": cycle.Skip(); break;
                    case "failed": cycle.Fail(Text("code")); break;
                    case "cancelled": cycle.Cancel(); break;
                    default: throw new InvalidDataException($"result {Text("result")}");
                }
                break;
            case "ownership": monitor.Ownership(Enum.Parse<WorkOwnership>(Text("state"), ignoreCase: true)); break;
            case "demand":
                monitor.Demand((long?)e["count"], e["age"] is null ? null : Seconds(e, "age"));
                break;
            case "dependency":
                monitor.Dependency(Text("name"), Enum.Parse<DependencyState>(Text("state"), ignoreCase: true), (bool)e["required"]!);
                break;
            case "admission": monitor.Admission((bool)e["admitted"]!); break;
            case "startupFailed": monitor.StartupFailed(Text("code")); break;
            case "stopping": monitor.Stopping(); break;
            case "completed": monitor.Completed(); break;
            default: throw new InvalidDataException($"unknown operation {op}");
        }
    }

    // not_live, startup_failed, not_tracked.
    static string Word<T>(T value) where T : struct, Enum =>
        string.Concat(value.ToString().Select((c, i) => i > 0 && char.IsUpper(c) ? "_" + char.ToLowerInvariant(c) : $"{char.ToLowerInvariant(c)}"));

    static JsonNode Since(DateTimeOffset t) => Time.Number(t - ControlledClock.Epoch);

    static JsonArray Words(IEnumerable<string> words) => new(words.Select(w => (JsonNode)JsonValue.Create(w)!).ToArray());

    public JsonObject Assess(string replica)
    {
        var a = monitors[replica].Capture();
        var recovery = new JsonObject { ["open"] = a.Recovery.Open, ["history"] = Word(a.Recovery.History) };
        if (a.Recovery.OpenedAt is { } opened) recovery["openedAt"] = Since(opened);
        if (a.Recovery.Cause is { } cause) recovery["cause"] = cause;
        if (a.Recovery.FailedCycles is { } failed) recovery["failedCycles"] = failed;
        if (a.Recovery.LastClosed is { } c)
            recovery["lastClosed"] = new JsonObject
            {
                ["openedAt"] = Since(c.OpenedAt), ["closedAt"] = Since(c.ClosedAt), ["seconds"] = Time.Number(c.Duration),
            };
        return new()
        {
            ["liveness"] = Word(a.Liveness),
            ["readiness"] = Word(a.Readiness),
            ["notReadyReasons"] = Words(a.NotReadyReasons),
            ["progress"] = Word(a.Progress),
            ["overall"] = Word(a.Overall),
            ["reasons"] = Words(a.Reasons),
            ["unresolved"] = a.CauseUnresolved,
            ["demand"] = Word(a.Demand.State),
            ["pendingCount"] = a.Demand.Count,
            ["dependencies"] = new JsonObject(a.Dependencies.Select(d => KeyValuePair.Create(d.Key, (JsonNode?)Word(d.Value)))),
            ["recovery"] = recovery,
            ["rejectedSignals"] = a.RejectedSignals,
        };
    }

    public JsonObject AssessGroup()
    {
        var g = group.Assess();
        static string State(Overall? o) => o is { } v ? Word(v) : "unknown";
        return new()
        {
            ["overall"] = State(g.Overall),
            ["replicas"] = new JsonObject(g.Members.Select(m => KeyValuePair.Create(m.Replica, (JsonNode?)State(m.State)))),
            ["runs"] = new JsonObject(g.Members.Select(m => KeyValuePair.Create(m.Replica, (JsonNode?)JsonValue.Create(m.Run)))),
            ["reasons"] = Words(g.Reasons),
        };
    }
}
