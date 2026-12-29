namespace Cases;

// The only clock a case sees. Monotonic time and the wall clock move apart, so that a rule that
// reads the wall clock gives a wrong answer. Nothing here sleeps.
public sealed class ControlledClock : TimeProvider
{
    public static readonly DateTimeOffset Epoch = new(2000, 1, 1, 0, 0, 0, TimeSpan.Zero);
    long ticks;
    TimeSpan jump;

    public override long TimestampFrequency => TimeSpan.TicksPerSecond;
    public override long GetTimestamp() => ticks;
    public override DateTimeOffset GetUtcNow() => Epoch + TimeSpan.FromTicks(ticks) + jump;

    public void MoveTo(decimal seconds) => ticks = (long)(seconds * TimeSpan.TicksPerSecond);
    public void JumpWallClock(TimeSpan by) => jump += by;
}
