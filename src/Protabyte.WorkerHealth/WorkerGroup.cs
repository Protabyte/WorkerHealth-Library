namespace Protabyte.WorkerHealth;

// The replicas of one worker, from the snapshots they publish. A healthy one never hides another.
public sealed class WorkerGroup
{
    readonly object gate = new();
    readonly TimeSpan snapshotMaxAge;
    readonly TimeSpan ownerlessDeadline;
    readonly TimeProvider clock;
    readonly long startStamp;
    readonly Dictionary<string, Entry> entries = new(StringComparer.Ordinal);
    TimeSpan? lastActive;

    sealed record Entry(WorkerSnapshot Snapshot, TimeSpan Received, TimeSpan RunStart);

    public WorkerGroup(TimeSpan snapshotMaxAge, TimeSpan ownerlessDeadline, TimeProvider clock)
    {
        if (snapshotMaxAge <= TimeSpan.Zero) throw new ArgumentOutOfRangeException(nameof(snapshotMaxAge));
        if (ownerlessDeadline <= TimeSpan.Zero) throw new ArgumentOutOfRangeException(nameof(ownerlessDeadline));
        ArgumentNullException.ThrowIfNull(clock);
        (this.snapshotMaxAge, this.ownerlessDeadline, this.clock) = (snapshotMaxAge, ownerlessDeadline, clock);
        startStamp = clock.GetTimestamp();
    }

    public void Publish(WorkerSnapshot snapshot)
    {
        ArgumentNullException.ThrowIfNull(snapshot);
        lock (gate)
        {
            var now = clock.GetElapsedTime(startStamp);
            var replica = snapshot.Identity.Replica;
            if (entries.TryGetValue(replica, out var old))
            {
                // Told by what each snapshot recorded, never by when it came: a longer uptime within
                // a run, a later start between runs. A finished or disabled run gives way to any
                // other run. Anything else is ignored altogether (WH-GRP-04, D-18).
                var newer = old.Snapshot.Identity.Run == snapshot.Identity.Run
                    ? snapshot.Uptime > old.Snapshot.Uptime
                    : !IsMember(old.Snapshot) || RecordedStart(snapshot) > RecordedStart(old.Snapshot);
                if (!newer) return;
            }
            var runStart = now - snapshot.Uptime;    // on this group's clock, for the ownerless deadline
            entries[replica] = new(snapshot, now, runStart);
            if (IsMember(snapshot) && snapshot.Ownership == WorkOwnership.Active) lastActive = now;
        }
    }

    public void Forget(string replica)
    {
        ArgumentNullException.ThrowIfNull(replica);
        lock (gate) entries.Remove(replica);
    }

    public GroupAssessment Assess()
    {
        lock (gate)
        {
            var now = clock.GetElapsedTime(startStamp);
            var held = entries.Values.Where(e => IsMember(e.Snapshot))
                .OrderBy(e => e.Snapshot.Identity.Replica, StringComparer.Ordinal).ToList();
            var members = held.Select(e => new GroupMember(e.Snapshot.Identity.Replica, e.Snapshot.Identity.Run,
                now - e.Received > snapshotMaxAge ? null : e.Snapshot.Overall)).ToList();
            if (members.Count == 0) return new(null, members, []);

            var reasons = new List<string>();
            if (members.Any(m => m.State is null)) reasons.Add(ReasonCodes.ReplicaUnknown);
            var overall = members.Select(m => m.State).MinBy(Rank);

            if (held.All(e => e.Snapshot.Ownership == WorkOwnership.Standby)
                && now - (lastActive ?? held.Min(e => e.RunStart)) > ownerlessDeadline)
            {
                reasons.Add(ReasonCodes.NoActiveReplica);
                overall = Overall.Unhealthy;
            }
            return new(overall, members, reasons);
        }
    }

    static long RecordedStart(WorkerSnapshot s) => s.CapturedAt.UtcTicks - s.Uptime.Ticks;

    static bool IsMember(WorkerSnapshot s) => s.Progress is not (Progress.Disabled or Progress.Completed);

    // Worst first: unhealthy, unknown, degraded, starting, healthy.
    static int Rank(Overall? state) => state switch
    {
        Overall.Unhealthy => 0,
        null => 1,
        Overall.Degraded => 2,
        Overall.Starting => 3,
        _ => 4,
    };
}
