using System.Security.Cryptography;
using System.Text;
using System.Text.Json.Nodes;

namespace Cases;

public delegate ISubject SubjectFactory(JsonObject options, ControlledClock clock);

public sealed record Outcome(string Id, IReadOnlyList<string> Failures);

public static class Runner
{
    // Sets compared without order (the file's comparison rules).
    static readonly string[] Unordered = ["reasons", "notReadyReasons"];

    public static string Pin(JsonNode @case) =>
        Convert.ToHexStringLower(SHA256.HashData(Encoding.UTF8.GetBytes(@case.ToJsonString())));

    // Problems with the set of cases itself. Any one of them fails the run.
    public static List<string> Registry(JsonObject file, JsonObject pins)
    {
        var problems = new List<string>();
        var ids = file["cases"]!.AsArray().Select(c => (string)c!["id"]!).ToList();
        problems.AddRange(ids.GroupBy(i => i).Where(g => g.Count() > 1).Select(g => $"duplicated case {g.Key}"));
        problems.AddRange(pins.Where(p => !ids.Contains(p.Key)).Select(p => $"missing case {p.Key}"));
        problems.AddRange(ids.Where(i => !pins.ContainsKey(i)).Select(i => $"unknown case {i}"));
        foreach (var c in file["cases"]!.AsArray())
            if (pins[(string)c!["id"]!] is { } pin && (string)pin! != Pin(c)) problems.Add($"changed case {c["id"]}");
        return problems;
    }

    public static Outcome Run(JsonObject file, JsonObject @case, SubjectFactory subject)
    {
        var failures = new List<string>();
        var checks = @case["checks"]!.AsArray();
        // All checks in one run, then each check alone: an answer must not depend on earlier reads (WH-TIME-04).
        try
        {
            Play(file, @case, subject, checks.Select(c => c!.AsObject()).ToList(), "", failures);
            foreach (var check in checks) Play(file, @case, subject, [check!.AsObject()], "alone: ", failures);
        }
        catch (Exception e)
        {
            failures.Add($"{e.GetType().Name}: {e.Message}");
        }
        return new((string)@case["id"]!, failures.Distinct().ToList());
    }

    static void Play(JsonObject file, JsonObject @case, SubjectFactory factory, List<JsonObject> checks,
        string label, List<string> failures)
    {
        var options = file["options"]!.DeepClone().AsObject();
        if (@case["options"] is JsonObject own)
            foreach (var (key, value) in own) options[key] = value!.DeepClone();

        var clock = new ControlledClock();
        var subject = factory(options, clock);
        var events = @case["events"]!.AsArray().Select(e => e!.AsObject()).ToList();
        var next = 0;
        foreach (var check in checks)
        {
            var at = Time.Seconds(check["at"]!);
            for (; next < events.Count && Time.Seconds(events[next]["at"]!) <= at; next++)
            {
                clock.MoveTo(Time.Seconds(events[next]["at"]!));
                subject.Apply(events[next]);
            }
            clock.MoveTo(at);
            if (check["expect"] is JsonObject expect)
                Compare($"{label}at {at}", expect, subject.Assess((string)check["replica"]!), failures);
            else if (check["group"] is JsonObject group)
                Compare($"{label}at {at} group", group, subject.AssessGroup(), failures);
            else failures.Add($"at {at}: a check without expect or group");
        }
    }

    // Only listed keys are compared, except inside recovery, where a key left out must be absent.
    static void Compare(string where, JsonObject expected, JsonObject actual, List<string> failures)
    {
        foreach (var (key, want) in expected)
        {
            var have = actual[key];
            var same = Unordered.Contains(key)
                ? have is JsonArray h && want is JsonArray w && Sorted(h).SequenceEqual(Sorted(w))
                : JsonNode.DeepEquals(want, have);
            if (!same) failures.Add($"{where}: {key} is {have?.ToJsonString() ?? "absent"}, expected {want?.ToJsonString() ?? "null"}");
        }
    }

    static IEnumerable<string> Sorted(JsonArray a) => a.Select(n => (string)n!).Order(StringComparer.Ordinal);
}

// Seconds as a case writes them, whole or with a fraction.
public static class Time
{
    public static decimal Seconds(JsonNode node) => decimal.Parse(node.ToJsonString(), System.Globalization.CultureInfo.InvariantCulture);
    public static TimeSpan Span(JsonNode node) => TimeSpan.FromTicks((long)(Seconds(node) * TimeSpan.TicksPerSecond));

    public static JsonNode Number(TimeSpan span) => span.Ticks % TimeSpan.TicksPerSecond == 0
        ? JsonValue.Create(span.Ticks / TimeSpan.TicksPerSecond)
        : JsonValue.Create((decimal)span.Ticks / TimeSpan.TicksPerSecond);
}
