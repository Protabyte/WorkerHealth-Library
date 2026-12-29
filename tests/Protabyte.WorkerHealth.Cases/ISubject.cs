using System.Text.Json.Nodes;

namespace Cases;

// What a case drives. The library is one subject; the runner's self-test uses others.
public interface ISubject
{
    void Apply(JsonObject @event);
    JsonObject Assess(string replica);
    JsonObject AssessGroup();
}

// Returns nothing. Every case has to fail against it.
public sealed class EmptySubject : ISubject
{
    public void Apply(JsonObject @event) { }
    public JsonObject Assess(string replica) => [];
    public JsonObject AssessGroup() => [];
}
