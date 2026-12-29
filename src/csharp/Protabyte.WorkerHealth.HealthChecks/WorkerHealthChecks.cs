using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Diagnostics.HealthChecks;

namespace Protabyte.WorkerHealth.HealthChecks;

// The three standard health checks of one monitor (WH-HC-01 to 03). A response holds the worker's
// name, closed states and reason codes, and nothing else (WH-SAFE-01).
public static class WorkerHealthChecks
{
    public const string LiveTag = "live";
    public const string ReadyTag = "ready";
    public const string ProgressTag = "progress";

    // The checks are named "<name>:live", ":ready" and ":progress". The name is the worker's unless
    // the host gives another, as parallel lanes of one worker must. It appears in responses, so it
    // must not identify a replica, a run or a customer.
    public static IHealthChecksBuilder AddWorkerHealth(this IHealthChecksBuilder builder, IWorkerMonitor monitor, string? name = null)
    {
        ArgumentNullException.ThrowIfNull(builder);
        ArgumentNullException.ThrowIfNull(monitor);
        name ??= monitor.Capture().Identity.Worker;
        ArgumentException.ThrowIfNullOrWhiteSpace(name);

        // "unread" is the answer when the monitor cannot be read: live passes, so that no restart
        // follows from it, and the other two fail (WH-HC-04).
        void Add(string tag, HealthStatus unread, Func<WorkerSnapshot, HealthCheckResult> answer) =>
            builder.Add(new HealthCheckRegistration($"{name}:{tag}", _ => new Check(monitor, unread, answer), null, [tag]));

        Add(LiveTag, HealthStatus.Healthy, s => Result(Live(s.Liveness), s, Word(s.Liveness), s.Liveness == Liveness.NotLive ? ["not_live"] : []));
        Add(ReadyTag, HealthStatus.Unhealthy, s => Result(Ready(s.Readiness), s, Word(s.Readiness), s.NotReadyReasons));
        Add(ProgressTag, HealthStatus.Unhealthy, s => Result(Progress(s.Overall), s, Word(s.Progress), s.Reasons, Word(s.Overall)));
        return builder;
    }

    // Liveness fails only when the loop stopped checking in: never for a stall, a dependency,
    // demand or standby, so that no restart follows from them (WH-HC-01).
    internal static HealthStatus Live(Liveness value) =>
        value is Liveness.NotLive ? HealthStatus.Unhealthy : HealthStatus.Healthy;

    internal static HealthStatus Ready(Readiness value) =>
        value is Readiness.Ready ? HealthStatus.Healthy : HealthStatus.Unhealthy;

    // Null is the unknown answer of a group.
    internal static HealthStatus Progress(Overall? value) => value switch
    {
        Overall.Healthy or Overall.NotApplicable => HealthStatus.Healthy,
        Overall.Starting or Overall.Degraded => HealthStatus.Degraded,
        _ => HealthStatus.Unhealthy,
    };

    static HealthCheckResult Result(HealthStatus status, WorkerSnapshot s, string state,
        IReadOnlyList<string> reasons, string? overall = null)
    {
        var data = new Dictionary<string, object> { ["worker"] = s.Identity.Worker, ["state"] = state, ["reasons"] = reasons.ToArray() };
        if (overall is not null) data["overall"] = overall;
        return new(status, reasons.Count == 0 ? state : $"{state}: {string.Join(", ", reasons)}", null, data);
    }

    // NotLive becomes not_live.
    static string Word<T>(T value) where T : struct, Enum =>
        string.Concat(value.ToString().Select((c, i) => i > 0 && char.IsUpper(c) ? $"_{char.ToLowerInvariant(c)}" : $"{char.ToLowerInvariant(c)}"));

    sealed class Check(IWorkerMonitor monitor, HealthStatus unread, Func<WorkerSnapshot, HealthCheckResult> answer) : IHealthCheck
    {
        public Task<HealthCheckResult> CheckHealthAsync(HealthCheckContext context, CancellationToken cancellationToken = default)
        {
            try
            {
                return Task.FromResult(answer(monitor.Capture()));
            }
            catch (Exception)
            {
                // No text, data or exception, so nothing of the failure reaches a response
                // (WH-SAFE-01). The failure is not logged either.
                return Task.FromResult(new HealthCheckResult(unread));
            }
        }
    }
}
